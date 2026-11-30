package feature_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/arandu-io/framework/security"

	rating "github.com/hyz-is/arandu-rating"
)

// These tests hold the gate before publication: a rating whose application
// configured a Screener is published only after the Screener answered and its
// author accepted the text. Without a Screener nothing here applies, and the
// rest of the suite -- which never configures one -- is what holds that.

// screener is the application's Screener: it answers what decide says, and
// remembers what it was asked.
type screener struct {
	mu     sync.Mutex
	decide func(text string) (rating.Screening, error)
	asked  []rating.ScreenRequest
}

func (s *screener) Screen(_ context.Context, in rating.ScreenRequest) (rating.Screening, error) {
	s.mu.Lock()
	s.asked = append(s.asked, in)
	decide := s.decide
	s.mu.Unlock()
	if decide == nil {
		return rating.Clean(), nil
	}
	return decide(in.Text)
}

func (s *screener) texts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, in := range s.asked {
		out = append(out, in.Text)
	}
	return out
}

func (s *screener) answer(decide func(string) (rating.Screening, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decide = decide
}

// gated is a world whose application configured a Screener.
func gated(t *testing.T) (world, *screener) {
	t.Helper()
	s := &screener{}
	return installWith(t, func(c *rating.Config) { c.Screener = s }), s
}

// offer is the answer of a Screener that always offers a rewrite, so the text
// of the test waits for its author instead of being published at once.
func offer(text string) (rating.Screening, error) {
	return rating.Rewrite(text+" (revisado)", "Ajustado."), nil
}

// offering is a world whose Screener offers a rewrite of every text.
func offering(t *testing.T) (world, *screener) {
	t.Helper()
	w, s := gated(t)
	s.answer(offer)
	return w, s
}

// writer is a member who rates, keeps their own ratings and accepts the text of
// their own: the author of a gated space.
func writer(tenant, id string) security.Subject {
	s := author(tenant, id)
	s.Actions = append(s.Actions, rating.RatingAccept, rating.RatingRequestReview)
	return s
}

// passage is the finding of a word in a text, in runes.
func passage(text, word, reason string) rating.Finding {
	at := strings.Index(text, word)
	start := utf8.RuneCountInString(text[:at])
	return rating.Finding{Start: start, End: start + utf8.RuneCountInString(word), Reason: reason}
}

// insult is a Screener that points at an insult, offers a rewrite when it is
// told to, and finds nothing otherwise.
func insult(rewrite bool) func(string) (rating.Screening, error) {
	return func(text string) (rating.Screening, error) {
		if !strings.Contains(text, "idiota") {
			return rating.Clean(), nil
		}
		if rewrite {
			return rating.Rewrite(strings.TrimSpace(strings.ReplaceAll(text, "idiota", "")), "Retirado o ataque pessoal ao dono."), nil
		}
		return rating.Problem(passage(text, "idiota", "Ataque pessoal ao dono.")), nil
	}
}

// round is a row of rating_submissions, as it is.
type round struct {
	ID, Previous, State, Original, Proposal, Accepted, AcceptedBy, Reason, Findings string
	Score                                                                           int
	Open, Accepting, Screened                                                       bool
}

func rounds(t *testing.T, w world, ratingID string) []round {
	t.Helper()
	rows, err := w.sql.Query(`SELECT id, previous_id, state, original_body, proposal_body, accepted_body, accepted_by, reason, findings, score,
		open_for IS NOT NULL, accepted_at IS NOT NULL, screened_at IS NOT NULL
		FROM rating_submissions WHERE rating_id = ? ORDER BY created_at, id`, ratingID)
	if err != nil {
		t.Fatalf("reading the rounds: %v", err)
	}
	defer rows.Close()
	var out []round
	for rows.Next() {
		var r round
		if err := rows.Scan(&r.ID, &r.Previous, &r.State, &r.Original, &r.Proposal, &r.Accepted, &r.AcceptedBy, &r.Reason, &r.Findings, &r.Score,
			&r.Open, &r.Accepting, &r.Screened); err != nil {
			t.Fatalf("reading a round: %v", err)
		}
		out = append(out, r)
	}
	return out
}

// theOnlyRound is the one round a rating has, and fails the test when it has
// another count.
func theOnlyRound(t *testing.T, w world, ratingID string) round {
	t.Helper()
	got := rounds(t, w, ratingID)
	if len(got) != 1 {
		t.Fatalf("the rating has %d rounds, want one: %+v", len(got), got)
	}
	return got[0]
}

// published is how many published ratings of the camera the owner reads.
func published(t *testing.T, w world) int {
	t.Helper()
	got, err := w.owner.Received(context.Background(), owner("globex", "user-gil"), camera, rating.SubjectQuery{})
	if err != nil {
		t.Fatalf("the owner reading: %v", err)
	}
	return got.Page.Total
}

func TestWithoutAScreenerTheGateIsNotThere(t *testing.T) {
	t.Parallel()
	w := install(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	// Published at once, with the text as written, and no round was ever opened.
	r := rate(t, w, ana, camera, 4, "Bom, mas trava.")
	if r.Status != rating.StatusPublished || r.Body != "Bom, mas trava." || published(t, w) != 1 {
		t.Fatalf("the rating is %+v", r)
	}
	if n := count(t, w, `SELECT COUNT(*) FROM rating_submissions`); n != 0 {
		t.Fatalf("%d rounds without a Screener", n)
	}
	// There is nothing to accept, and the log tells of no gate.
	_, err := w.ratings.Accept(ctx, ana, r.ID)
	requireErr(t, err, rating.ErrNotFound, "accepting with no Screener")
	if got := events(t, w, "acme"); len(got) != 1 || got[0] != "rating.created" {
		t.Fatalf("the log of a rating with no gate is %v", got)
	}
	// The module registers the routes it always did.
	if got := len(serve(t, w).router.Routes()); got != 14 {
		t.Fatalf("%d routes without a Screener, want the 14 it always had", got)
	}
}

func TestACleanTextIsPublishedAtOnceWithNoAcceptance(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	sent := rate(t, w, ana, camera, 4, "  Funciona bem, só trava às vezes.  ")
	// The answer already is the published rating: the text as written, counted
	// and read by the owner, with nobody's acceptance asked for.
	if sent.Status != rating.StatusPublished || sent.Body != "Funciona bem, só trava às vezes." || sent.Score != 4 || sent.AuthorID != "user-ana" || sent.TenantID != "acme" {
		t.Fatalf("the rating is %+v", sent)
	}
	if published(t, w) != 1 {
		t.Fatal("the owner does not read a clean rating")
	}
	summaries, err := w.ratings.Summaries(ctx, ana, []rating.Ref{camera})
	if err != nil || summaries[camera].Count != 1 {
		t.Fatalf("a clean rating does not count in the average: %v, %+v", err, summaries)
	}
	// The Screener was asked once, with the text and the subject, and nothing
	// that says whose it is.
	if got := screen.texts(); len(got) != 1 || got[0] != "Funciona bem, só trava às vezes." {
		t.Fatalf("the Screener was asked %q", got)
	}
	if asked := screen.asked[0]; asked.Subject.Name != "Câmera Norte" || asked.Locale != "pt-BR" {
		t.Fatalf("the Screener was handed %+v", asked)
	}
	// The round closed as published by the screening, with the text unchanged.
	closed := theOnlyRound(t, w, sent.ID)
	if closed.State != "published" || closed.Original != "Funciona bem, só trava às vezes." || closed.Accepted != closed.Original || closed.AcceptedBy != rating.AcceptedByScreening ||
		closed.Open || !closed.Screened || !closed.Accepting || closed.Proposal != "" || closed.Score != 4 {
		t.Fatalf("the round is %+v", closed)
	}
	history, err := w.ratings.History(ctx, ana, sent.ID)
	if err != nil || len(history) != 1 || !history[0].AutoPublished() || history[0].AcceptedBy != "screening" {
		t.Fatalf("the history is %v, %+v", err, history)
	}
	// Nothing waits for her word, and there is nothing to accept.
	if detail, err := w.ratings.Find(ctx, ana, sent.ID); err != nil || detail.Submission != nil || !detail.CanEdit {
		t.Fatalf("finding: %v, %+v", err, detail)
	}
	_, err = w.ratings.Accept(ctx, ana, sent.ID)
	requireErr(t, err, rating.ErrNotFound, "accepting what was published already")
	// Each act is in the log with no text, and the publication reads as the
	// creation of the rating, by the screening.
	want := []string{"rating.submitted", "rating.screened", "rating.created"}
	if got := events(t, w, "acme"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the log is %v, want %v", got, want)
	}
	for _, e := range entries(t, w, "acme") {
		if strings.Contains(e.Properties, "trava") || strings.Contains(e.Description, "trava") {
			t.Fatalf("the log carries the text: %+v", e)
		}
		if e.Causer != "user-ana" || e.Subject != sent.ID {
			t.Fatalf("the entry is %+v", e)
		}
		if e.Event == "rating.created" && !strings.Contains(e.Properties, `"via":"screening"`) {
			t.Fatalf("the publication does not say the screening made it: %+v", e)
		}
	}
}

func TestACleanTextTheRatingRefusesWaitsForTheAuthor(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	sent := rate(t, w, ana, camera, 4, "Funciona bem.")
	// While the Screener thinks about the next text, the owner reports the
	// rating: it cannot take a text now, and nothing fails.
	screen.answer(func(string) (rating.Screening, error) {
		report(t, w, owner("globex", "user-gil"), sent.ID, "A conta nunca usou o aplicativo.")
		return rating.Clean(), nil
	})
	// An edit of a published rating goes through Update, which is refused while
	// a report is open, so the report is filed in the middle of the call.
	w.clock.advance(time.Minute)
	got, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 4, Body: "Funciona muito bem."})
	if err != nil || got.Body != "Funciona bem." {
		t.Fatalf("editing: %v, %+v", err, got)
	}
	rs := rounds(t, w, sent.ID)
	if last := rs[len(rs)-1]; last.State != "ready" || !last.Open || last.AcceptedBy != "" || last.Accepted != "" {
		t.Fatalf("the round is %+v", last)
	}
	// A cleared text is accepted, not reviewed.
	_, err = w.ratings.RequestReview(ctx, ana, sent.ID, rating.ReviewRequest{})
	if errs := rejected(t, err, "asking for a review of a cleared text"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	// The report is still open: accepting is refused for it, and once it is
	// decided the author's acceptance publishes the text.
	_, err = w.ratings.Accept(ctx, ana, sent.ID)
	if errs := rejected(t, err, "accepting while a report is open"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	open, err := w.moderation.List(ctx, moderator("mod-1"), rating.ReportsQuery{})
	if err != nil || len(open.Rows) != 1 {
		t.Fatalf("the queue is %v, %+v", err, open)
	}
	w.clock.advance(time.Minute)
	if _, err := w.moderation.Decide(ctx, moderator("mod-1"), open.Rows[0].Report.ID, rating.DecisionRequest{Verdict: rating.VerdictDismiss, Note: "Sem motivo."}); err != nil {
		t.Fatal(err)
	}
	accepted, err := w.ratings.Accept(ctx, ana, sent.ID)
	if err != nil || accepted.Body != "Funciona muito bem." {
		t.Fatalf("accepting: %v, %+v", err, accepted)
	}
	if last := rounds(t, w, sent.ID); last[len(last)-1].AcceptedBy != "user-ana" {
		t.Fatalf("the round is %+v", last)
	}
}

func TestAProblemIsNotPublishedUntilItIsCorrected(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	screen.answer(insult(false))
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	text := "O dono é um idiota, mas o app funciona."
	sent := rate(t, w, ana, camera, 2, text)
	first := theOnlyRound(t, w, sent.ID)
	if first.State != "correction" || first.Proposal != "" || !strings.Contains(first.Findings, `"reason":"Ataque pessoal ao dono."`) {
		t.Fatalf("the round is %+v", first)
	}
	detail, err := w.ratings.Find(ctx, ana, sent.ID)
	if err != nil || detail.Submission == nil || len(detail.Submission.Findings) != 1 || detail.Submission.Findings[0].Quote(text) != "idiota" ||
		detail.Submission.Acceptable() {
		t.Fatalf("the passages are %v, %+v", err, detail.Submission)
	}

	// There is nothing to accept: not the text, and not at the author's word.
	_, err = w.ratings.Accept(ctx, ana, sent.ID)
	if errs := rejected(t, err, "accepting a text with passages to correct"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	if published(t, w) != 0 {
		t.Fatal("a text with an insult was published")
	}

	// She corrects it by hand and sends it again: a new round, screened again.
	fixed := "O app funciona, mas trava às vezes."
	if _, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 3, Body: fixed}); err != nil {
		t.Fatalf("sending the corrected text: %v", err)
	}
	got := rounds(t, w, sent.ID)
	if len(got) != 2 || got[0].State != "revised" || got[0].Open || got[0].Original != text || got[1].Previous != got[0].ID || got[1].State != "published" ||
		got[1].Original != fixed || got[1].Score != 3 || got[1].AcceptedBy != rating.AcceptedByScreening {
		t.Fatalf("the rounds are %+v", got)
	}
	// The corrected text was clean, so it is published at once.
	if now, err := w.ratings.Find(ctx, ana, sent.ID); err != nil || now.Rating.Body != fixed || now.Rating.Score != 3 || now.Rating.Status != rating.StatusPublished {
		t.Fatalf("the corrected text is not published: %v, %+v", err, now.Rating)
	}
	history, err := w.ratings.History(ctx, ana, sent.ID)
	if err != nil || len(history) != 2 || history[0].State != rating.SubmissionPublished || history[1].State != rating.SubmissionRevised || history[1].Original != text {
		t.Fatalf("the history is %v, %+v", err, history)
	}
}

func TestAnAcceptedProposalPublishesTheAcceptedVersionAndKeepsAllThree(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	screen.answer(insult(true))
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	text := "O dono é um idiota mas o app funciona."
	sent := rate(t, w, ana, camera, 2, text)
	offered := theOnlyRound(t, w, sent.ID)
	if offered.State != "proposed" || offered.Original != text || offered.Proposal == "" || offered.Proposal == text || offered.Reason != "Retirado o ataque pessoal ao dono." ||
		offered.Accepted != "" {
		t.Fatalf("the round is %+v", offered)
	}
	// The module wrote nothing on its own: the rating still holds no text.
	if r, err := w.ratings.Find(ctx, ana, sent.ID); err != nil || r.Rating.Body != "" || r.Rating.Status != rating.StatusPending || published(t, w) != 0 {
		t.Fatalf("a proposal changed the rating: %v, %+v", err, r.Rating)
	}

	accepted, err := w.ratings.Accept(ctx, ana, sent.ID)
	if err != nil || accepted.Body != offered.Proposal || accepted.Status != rating.StatusPublished {
		t.Fatalf("accepting: %v, %+v", err, accepted)
	}
	// The original, the proposal and the accepted version are all kept, with
	// who accepted and when.
	kept := theOnlyRound(t, w, sent.ID)
	if kept.Original != text || kept.Proposal != offered.Proposal || kept.Accepted != offered.Proposal || kept.AcceptedBy != "user-ana" || !kept.Accepting || kept.State != "published" {
		t.Fatalf("the round is %+v", kept)
	}
	// The owner reads the accepted text and never the original.
	read, err := w.owner.Received(ctx, owner("globex", "user-gil"), camera, rating.SubjectQuery{})
	if err != nil || read.Page.Total != 1 || read.Page.Rows[0].Rating.Body != offered.Proposal || strings.Contains(read.Page.Rows[0].Rating.Body, "idiota") {
		t.Fatalf("the owner reads %v, %+v", err, read.Page)
	}
}

func TestTheAuthorRefusesTheProposalAndCorrectsByHand(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	screen.answer(insult(true))
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	text := "O dono é um idiota mas o app funciona."
	sent := rate(t, w, ana, camera, 2, text)
	offered := theOnlyRound(t, w, sent.ID)
	if offered.State != "proposed" {
		t.Fatalf("the round is %+v", offered)
	}

	// She does not take the offer: she writes her own text. It is screened like
	// any other, and it is what is published.
	hers := "O app funciona, mas o suporte demorou a responder."
	if _, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 3, Body: hers}); err != nil {
		t.Fatalf("correcting by hand: %v", err)
	}
	got := rounds(t, w, sent.ID)
	if len(got) != 2 || got[0].State != "revised" || got[0].Proposal != offered.Proposal || got[0].Accepted != "" || got[0].Accepting ||
		got[1].State != "published" || got[1].AcceptedBy != rating.AcceptedByScreening || got[1].Original != hers || got[1].Proposal != "" {
		t.Fatalf("the rounds are %+v", got)
	}
	accepted, err := w.ratings.Find(ctx, ana, sent.ID)
	if err != nil || accepted.Rating.Body != hers || accepted.Rating.Body == offered.Proposal || accepted.Rating.Score != 3 {
		t.Fatalf("her text is not the one published: %v, %+v", err, accepted.Rating)
	}
	// The proposal she refused stays on record, and was never published.
	history, err := w.ratings.History(ctx, ana, sent.ID)
	if err != nil || len(history) != 2 || history[1].Proposal != offered.Proposal || history[1].Accepted != "" || history[0].Accepted != hers {
		t.Fatalf("the history is %v, %+v", err, history)
	}
	if want := []string{"rating.submitted", "rating.screened", "rating.submitted", "rating.screened", "rating.created"}; strings.Join(events(t, w, "acme"), ",") != strings.Join(want, ",") {
		t.Fatalf("the log is %v", events(t, w, "acme"))
	}
}

func TestNobodyButTheAuthorAccepts(t *testing.T) {
	t.Parallel()
	w, _ := offering(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")
	sent := rate(t, w, ana, camera, 4, "Bom.")

	// A manager of the space who may change everybody's ratings, and holds the
	// action, still does not accept in the author's place: the rating is not
	// theirs to publish.
	boss := manager("acme", "user-boss")
	boss.Actions = append(boss.Actions, rating.RatingAccept)
	for name, who := range map[string]security.Subject{
		"a manager of the space":      boss,
		"a colleague":                 writer("acme", "user-bia"),
		"a member of another account": writer("hooli", "user-hu"),
		"the owner of the subject":    owner("globex", "user-gil"),
	} {
		_, err := w.ratings.Accept(ctx, who, sent.ID)
		if who.Tenant == "globex" {
			requireErr(t, err, security.ErrForbidden, name)
			continue
		}
		requireErr(t, err, rating.ErrNotFound, name)
	}
	// Holding every other action opens nothing either.
	_, err := w.ratings.Accept(ctx, author("acme", "user-ana"), sent.ID)
	requireErr(t, err, security.ErrForbidden, "the author, not granted the acceptance")

	if r, err := w.ratings.Find(ctx, ana, sent.ID); err != nil || r.Rating.Status != rating.StatusPending || theOnlyRound(t, w, sent.ID).State != "proposed" {
		t.Fatalf("a refused acceptance changed the rating: %v, %+v", err, r.Rating)
	}
	if _, err := w.ratings.Accept(ctx, ana, sent.ID); err != nil {
		t.Fatalf("the author accepting: %v", err)
	}
}

func TestAScreenerThatFailsPublishesNothing(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	accounts := 0

	for name, answer := range map[string]func(string) (rating.Screening, error){
		"an error": func(string) (rating.Screening, error) { return rating.Screening{}, errors.New("provider down") },
		"a passage outside the text": func(string) (rating.Screening, error) {
			return rating.Problem(rating.Finding{Start: 0, End: 900, Reason: "x"}), nil
		},
		"a problem that points nowhere": func(string) (rating.Screening, error) {
			return rating.Problem(), nil
		},
		"a rewrite that is the same text": func(text string) (rating.Screening, error) { return rating.Rewrite(text, "igual"), nil },
		"a rewrite with no reason":        func(string) (rating.Screening, error) { return rating.Rewrite("outro texto", ""), nil },
		"something that is no answer":     func(string) (rating.Screening, error) { return rating.Screening{Kind: "maybe"}, nil },
	} {
		screen.answer(answer)
		w.logs.buf.Reset()
		// One account for each answer, so each rates the camera for the first time.
		accounts++
		who := writer("account-"+strconv.Itoa(accounts), "user-ana")
		sent, err := w.ratings.Create(ctx, who, camera, rating.RateRequest{Score: 4, Body: "Texto que ninguém julgou."})
		if err != nil {
			t.Fatalf("%s: the author was answered with an error: %v", name, err)
		}
		// Nothing was published, the round waits where it was written, the author
		// can send the text again, and the log says why without the text.
		got := theOnlyRound(t, w, sent.ID)
		if sent.Status != rating.StatusPending || got.State != "screening" || got.Screened || !got.Open {
			t.Fatalf("%s: the rating is %+v, the round %+v", name, sent, got)
		}
		if !strings.Contains(w.logs.String(), "the text stays unpublished") || strings.Contains(w.logs.String(), "ninguém julgou") {
			t.Fatalf("%s: the log is %q", name, w.logs.String())
		}
		_, err = w.ratings.Accept(ctx, who, sent.ID)
		if errs := rejected(t, err, name); len(errs.Get("body")) == 0 {
			t.Fatalf("%s: the refusal is %v", name, errs)
		}
		// Only the texts of the earlier answers, sent again and clean, are out.
		if published(t, w) != accounts-1 {
			t.Fatalf("%s: something was published", name)
		}

		// The Screener comes back, and the same text sent again is screened.
		screen.answer(nil)
		if _, err := w.ratings.Update(ctx, who, sent.ID, rating.RateRequest{Score: 4, Body: "Texto que ninguém julgou."}); err != nil {
			t.Fatalf("%s: sending it again: %v", name, err)
		}
		rs := rounds(t, w, sent.ID)
		if len(rs) != 2 || rs[0].State != "revised" || rs[1].State != "published" || rs[1].AcceptedBy != rating.AcceptedByScreening {
			t.Fatalf("%s: the rounds are %+v", name, rs)
		}
	}
}

func TestAnEditOfAPublishedRatingIsScreenedAndTheOldTextStands(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	sent := rate(t, w, ana, camera, 4, "Funciona bem.")
	if sent.Status != rating.StatusPublished {
		t.Fatalf("a clean text was not published: %+v", sent)
	}

	// A new text waits as a round; the published one is still the one read.
	screen.answer(insult(true))
	w.clock.advance(time.Minute)
	again, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 1, Body: "Agora acho o dono um idiota."})
	if err != nil || again.Body != "Funciona bem." || again.Score != 4 || again.Status != rating.StatusPublished || again.EditedAt != nil {
		t.Fatalf("editing: %v, %+v", err, again)
	}
	if read, err := w.owner.Received(ctx, owner("globex", "user-gil"), camera, rating.SubjectQuery{}); err != nil || read.Page.Rows[0].Rating.Body != "Funciona bem." || read.Page.Rows[0].Rating.Score != 4 {
		t.Fatalf("the owner reads %v, %+v", err, read.Page)
	}
	detail, err := w.ratings.Find(ctx, ana, sent.ID)
	if err != nil || detail.Submission == nil || detail.Submission.State != rating.SubmissionProposed || detail.Submission.Score != 1 || detail.Rating.Body != "Funciona bem." {
		t.Fatalf("the open round is %v, %+v", err, detail.Submission)
	}

	// Accepting the offer replaces the text and the stars, as an edit.
	edited, err := w.ratings.Accept(ctx, ana, sent.ID)
	if err != nil || edited.Body != "Agora acho o dono um ." || edited.Score != 1 || edited.EditedAt == nil || edited.Status != rating.StatusPublished {
		t.Fatalf("accepting the edit: %v, %+v", err, edited)
	}
	if edited.CreatedAt.After(*edited.EditedAt) {
		t.Fatalf("the edit is %+v", edited)
	}
	if got := events(t, w, "acme"); got[len(got)-2] != "rating.accepted" || got[len(got)-1] != "rating.updated" {
		t.Fatalf("the log ends %v", got)
	}

	// The stars alone, and a text taken out, publish nothing that needs the
	// author's word and are made at once; a round that was open is replaced.
	screen.answer(insult(false))
	if _, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 2, Body: "O dono é um idiota."}); err != nil {
		t.Fatal(err)
	}
	same := edited.Body
	direct, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 5, Body: same})
	if err != nil || direct.Score != 5 || direct.Body != same {
		t.Fatalf("changing the stars alone: %v, %+v", err, direct)
	}
	rs := rounds(t, w, sent.ID)
	if last := rs[len(rs)-1]; last.State != "revised" || last.Open {
		t.Fatalf("the round the author gave up on is %+v", last)
	}
	cleared, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 5})
	if err != nil || cleared.Body != "" || cleared.Status != rating.StatusPublished {
		t.Fatalf("taking the text out: %v, %+v", err, cleared)
	}
}

func TestGivingUpOnAPendingRatingClosesItsRound(t *testing.T) {
	t.Parallel()
	w, _ := offering(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	sent := rate(t, w, ana, camera, 4, "Vou desistir.")
	if err := w.ratings.Withdraw(ctx, ana, sent.ID); err != nil {
		t.Fatalf("giving up: %v", err)
	}
	got := theOnlyRound(t, w, sent.ID)
	if got.State != "withdrawn" || got.Open || got.Original != "Vou desistir." {
		t.Fatalf("the round is %+v", got)
	}
	if _, err := w.ratings.Find(ctx, ana, sent.ID); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("a rating given up on is read: %v", err)
	}
	// She may rate again, over the same row, and gets a new round.
	again, err := w.ratings.Create(ctx, ana, camera, rating.RateRequest{Score: 5, Body: "Mudei de ideia."})
	if err != nil || again.ID != sent.ID || again.Status != rating.StatusPending || again.Body != "" {
		t.Fatalf("rating again: %v, %+v", err, again)
	}
	if rs := rounds(t, w, sent.ID); len(rs) != 2 || rs[1].State != "proposed" || !rs[1].Open {
		t.Fatalf("the rounds are %+v", rs)
	}
	// A pending rating cannot be rated a second time over.
	_, err = w.ratings.Create(ctx, writer("acme", "user-bia"), camera, rating.RateRequest{Score: 1, Body: "Eu também."})
	rejected(t, err, "a second rating of the account while the first waits")
}

func TestAStarsOnlyRatingNeedsNoScreening(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	// There is no text to judge, so there is nothing to ask the Screener and
	// nothing the author has to accept: the stars are published at once.
	stars := rate(t, w, ana, camera, 5, "")
	if stars.Status != rating.StatusPublished || stars.Score != 5 || len(screen.texts()) != 0 || published(t, w) != 1 {
		t.Fatalf("the rating is %+v, the Screener was asked %q", stars, screen.texts())
	}
	if n := count(t, w, `SELECT COUNT(*) FROM rating_submissions`); n != 0 {
		t.Fatalf("%d rounds for a rating with no text", n)
	}
	// A pending rating whose text is taken out becomes the same.
	screen.answer(offer)
	hu := writer("hooli", "user-hu")
	sent := rate(t, w, hu, camera, 3, "Um texto.")
	got, err := w.ratings.Update(ctx, hu, sent.ID, rating.RateRequest{Score: 3})
	if err != nil || got.Status != rating.StatusPublished || got.Body != "" || rounds(t, w, sent.ID)[0].State != "revised" {
		t.Fatalf("taking the text out of a pending rating: %v, %+v", err, got)
	}
}

func TestARoundIsStaleOnceTheModerationChangedTheRating(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	sent := rate(t, w, ana, camera, 4, "Funciona bem.")
	// The new text is offered a rewrite, so it waits for its author.
	screen.answer(offer)
	if _, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 4, Body: "Funciona muito bem."}); err != nil {
		t.Fatal(err)
	}

	// The owner reports the published rating. While the report is open the text
	// waiting cannot be accepted, and once the moderation corrected the rating it
	// is stale: the author sends it again.
	filed := report(t, w, owner("globex", "user-gil"), sent.ID, "A conta nunca usou o aplicativo.")
	_, err := w.ratings.Accept(ctx, ana, sent.ID)
	if errs := rejected(t, err, "accepting while a report is open"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	if _, err := w.moderation.Decide(ctx, moderator("mod-1"), filed.ID, rating.DecisionRequest{Verdict: rating.VerdictAlter, Note: "Texto ajustado.", Body: "Funciona."}); err != nil {
		t.Fatal(err)
	}
	_, err = w.ratings.Accept(ctx, ana, sent.ID)
	if errs := rejected(t, err, "accepting over a correction of the moderation"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	if r, err := w.ratings.Find(ctx, ana, sent.ID); err != nil || r.Rating.Body != "Funciona." {
		t.Fatalf("the moderation's correction was overwritten: %v, %+v", err, r.Rating)
	}
	// Sent again, the text goes through the gate and, clean, replaces the
	// correction at once.
	screen.answer(nil)
	w.clock.advance(time.Minute)
	if r, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 4, Body: "Funciona muito bem."}); err != nil || r.Body != "Funciona muito bem." {
		t.Fatalf("sending the text again: %v, %+v", err, r)
	}
}

func TestARatingHasOneOpenRoundAtATime(t *testing.T) {
	t.Parallel()
	w, _ := offering(t)
	sent := rate(t, w, writer("acme", "user-ana"), camera, 4, "Um texto.")
	// The database holds it when two requests race: a second open round for the
	// same rating is refused, a closed one is not.
	insert := `INSERT INTO rating_submissions (id, tenant_id, rating_id, previous_id, author_id, state, score, original_body, proposal_body, accepted_body,
		reason, findings, accepted_by, open_for, created_at, updated_at) VALUES (?, 'acme', ?, '', 'user-ana', ?, 3, '', '', '', '', '', '', ?, ?, ?)`
	if _, err := w.sql.Exec(insert, "dup", sent.ID, "ready", sent.ID, sent.CreatedAt, sent.CreatedAt); err == nil {
		t.Fatal("the database took a second open round of the same rating")
	}
	for _, id := range []string{"closed-1", "closed-2"} {
		if _, err := w.sql.Exec(insert, id, sent.ID, "revised", nil, sent.CreatedAt, sent.CreatedAt); err != nil {
			t.Fatalf("the database refused a closed round: %v", err)
		}
	}
}

func TestOnlyTheAuthorReadsTheRoundsOfARating(t *testing.T) {
	t.Parallel()
	w, _ := offering(t)
	ctx := context.Background()
	sent := rate(t, w, writer("acme", "user-ana"), camera, 4, "Um texto.")

	for _, stranger := range []security.Subject{author("hooli", "user-hu"), manager("hooli", "user-boss"), author("acme", "user-bia")} {
		if _, err := w.ratings.History(ctx, stranger, sent.ID); !errors.Is(err, rating.ErrNotFound) {
			t.Errorf("history by %s/%s: %v", stranger.Tenant, stranger.ID, err)
		}
		if d, err := w.ratings.Find(ctx, stranger, sent.ID); !errors.Is(err, rating.ErrNotFound) || d.Submission != nil {
			t.Errorf("find by %s/%s: %v, %+v", stranger.Tenant, stranger.ID, err, d.Submission)
		}
	}
	// The owner's and the moderation's reads carry no round and no pending text.
	if page, err := w.owner.Received(ctx, owner("globex", "user-gil"), camera, rating.SubjectQuery{}); err != nil || page.Page.Total != 0 {
		t.Fatalf("the owner reads %v, %+v", err, page.Page)
	}
}

// The sessions of these tests are remembered by account and user across the
// whole suite, so the people of this one are its own.
func TestTheGateHasItsOwnRoutesOverHTTP(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	screen.answer(insult(true))
	s := serve(t, w)
	ana := s.signIn(t, writer("gated", "user-gwen"))
	subjectPath := "/ratings/subject/application/42"

	if got := len(s.router.Routes()); got != 15 {
		t.Fatalf("%d routes with a Screener, want the 14 and the acceptance", got)
	}
	// Sending a text answers the round it is in, so a client learns at once what
	// the screening said.
	rec := s.answer(t, request{method: http.MethodPost, target: subjectPath, cookies: ana, json: true,
		form: url.Values{"score": {"2"}, "body": {"O dono é um idiota mas o app funciona."}}})
	sent := decode(t, rec)
	submission, _ := sent["submission"].(map[string]any)
	if rec.Code != http.StatusCreated || sent["status"] != "pending" || sent["body"] != "" || submission["state"] != "proposed" ||
		submission["proposal"] == "" || submission["original"] != "O dono é um idiota mas o app funciona." || submission["accepted"] != "" {
		t.Fatalf("sending answered %d: %s", rec.Code, rec.Body)
	}
	mine := "/ratings/" + sent["id"].(string)
	for _, internal := range []string{"tenant", "tenant_id", "author_id"} {
		if _, ok := submission[internal]; ok {
			t.Errorf("the round carries %q", internal)
		}
	}

	// The rating is read with its round, and the acceptance publishes what the
	// round proposed: it takes no text of its own, whatever the request carries.
	rec = s.answer(t, request{method: http.MethodGet, target: mine, cookies: ana, json: true})
	if shown := decode(t, rec); rec.Code != http.StatusOK || shown["submission"] == nil || shown["status"] != "pending" {
		t.Fatalf("reading answered %d: %s", rec.Code, rec.Body)
	}
	rec = s.answer(t, request{method: http.MethodPost, target: mine + "/acceptance", cookies: ana, json: true, form: url.Values{"body": {"Outro texto que ninguém julgou."}}})
	accepted := decode(t, rec)
	if rec.Code != http.StatusOK || accepted["status"] != "published" || accepted["body"] != submission["proposal"] || strings.Contains(rec.Body.String(), "ninguém julgou") {
		t.Fatalf("accepting answered %d: %s", rec.Code, rec.Body)
	}
	if rec := s.answer(t, request{method: http.MethodPost, target: mine + "/acceptance", cookies: ana, json: true}); rec.Code != http.StatusNotFound {
		t.Fatalf("accepting twice answered %d", rec.Code)
	}

	// A browser is sent back to the rating, and a visitor to the sign-in.
	rec = s.answer(t, request{method: http.MethodPost, target: mine + "/acceptance"})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/login" {
		t.Fatalf("a visitor accepting answered %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	// Another member of the space, and a member of another one, find nothing.
	for _, who := range []security.Subject{writer("gated", "user-gus"), writer("gated-other", "user-hal")} {
		cookies := s.signIn(t, who)
		if rec := s.answer(t, request{method: http.MethodPost, target: mine + "/acceptance", cookies: cookies, json: true}); rec.Code != http.StatusNotFound {
			t.Errorf("%s/%s accepting answered %d, want 404", who.Tenant, who.ID, rec.Code)
		}
	}
	// The owner and the team have no such route to reach.
	for _, cookies := range [][]*http.Cookie{s.signIn(t, owner("globex", "user-gil")), s.signIn(t, moderator("mod-1"))} {
		if rec := s.answer(t, request{method: http.MethodPost, target: mine + "/acceptance", cookies: cookies, json: true}); rec.Code != http.StatusForbidden {
			t.Errorf("the other sides accepting answered %d, want 403", rec.Code)
		}
	}
}
