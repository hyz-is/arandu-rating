package feature_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arandu-io/framework/security"

	rating "github.com/hyz-is/arandu-rating"
)

// These tests hold what happens after the screening barred a text: the author
// asks a person on the team to look at it, the moderation answers, a rating is
// taken down with no report, and anybody reads what is published.

// insulting is a text the insult Screener points at.
const insulting = "O dono é um idiota, mas o app funciona."

// barred is a gated world whose Screener points at an insult, and a rating of
// the camera whose text it barred, so its round is in correction.
func barred(t *testing.T) (world, *screener, *rating.Rating) {
	t.Helper()
	w, screen := gated(t)
	screen.answer(insult(false))
	sent := rate(t, w, writer("acme", "user-ana"), camera, 2, insulting)
	if got := theOnlyRound(t, w, sent.ID); got.State != "correction" {
		t.Fatalf("the round is %+v", got)
	}
	return w, screen, sent
}

func TestAnAuthorAsksForAReviewAndTheModerationApprovesTheOriginalText(t *testing.T) {
	t.Parallel()
	w, _, sent := barred(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	asked, err := w.ratings.RequestReview(ctx, ana, sent.ID, rating.ReviewRequest{Note: "  O trecho é uma citação do que o dono disse.  "})
	if err != nil || asked.State != rating.SubmissionReview || asked.ReviewNote != "O trecho é uma citação do que o dono disse." || asked.ReviewRequestedAt == nil {
		t.Fatalf("asking for a review: %v, %+v", err, asked)
	}
	// Nothing was published by asking, and the round is still open.
	if got := theOnlyRound(t, w, sent.ID); got.State != "review" || !got.Open || published(t, w) != 0 {
		t.Fatalf("the round is %+v", got)
	}
	if r, err := w.ratings.Find(ctx, ana, sent.ID); err != nil || r.Rating.Status != rating.StatusPending || r.Submission == nil || r.Submission.State != rating.SubmissionReview {
		t.Fatalf("finding: %v, %+v", err, r)
	}
	// The team is told, with the round and without the author's identity.
	got := w.notices.all()
	if len(got) != 1 || got[0].Kind != rating.EventReviewRequested || !got[0].Kind.ForTeam() || got[0].Submission.ID != asked.ID || got[0].Subject.Name != "Câmera Norte" {
		t.Fatalf("the notifier was told %+v", got)
	}
	// Asking again is refused: the answer is on its way.
	_, err = w.ratings.RequestReview(ctx, ana, sent.ID, rating.ReviewRequest{})
	if errs := rejected(t, err, "asking twice"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	// Accepting is not what a barred text waits for.
	_, err = w.ratings.Accept(ctx, ana, sent.ID)
	rejected(t, err, "accepting a round in review")

	// The moderation reads the queue, oldest first, with the text under review.
	team := moderator("mod-1")
	queue, err := w.moderation.Reviews(ctx, team, rating.ReviewsQuery{})
	if err != nil || queue.Total != 1 || len(queue.Rows) != 1 {
		t.Fatalf("the queue is %v, %+v", err, queue)
	}
	row := queue.Rows[0]
	if row.Round.ID != asked.ID || row.Round.Original != insulting || row.Round.ReviewNote != asked.ReviewNote || len(row.Round.Findings) != 1 ||
		row.Rating.ID != sent.ID || row.Rating.Body != "" || row.Subject.Name != "Câmera Norte" {
		t.Fatalf("the entry is %+v", row)
	}
	one, err := w.moderation.Review(ctx, team, asked.ID)
	if err != nil || one.Round.ID != asked.ID {
		t.Fatalf("reading one: %v, %+v", err, one)
	}
	if search, err := w.moderation.Reviews(ctx, team, rating.ReviewsQuery{Search: "citação"}); err != nil || search.Total != 1 {
		t.Fatalf("searching the notes: %v, %+v", err, search)
	}
	if search, err := w.moderation.Reviews(ctx, team, rating.ReviewsQuery{Search: "nada disso"}); err != nil || search.Total != 0 {
		t.Fatalf("searching what is not there: %v, %+v", err, search)
	}

	// Approving publishes the author's own text, as written, and says who cleared it.
	w.clock.advance(time.Minute)
	decided, err := w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Approve: true, Note: "É uma citação, não um ataque."})
	if err != nil || decided.State != rating.SubmissionPublished || decided.AcceptedBy != "mod-1" || decided.DecidedBy != "mod-1" || decided.DecisionNote != "É uma citação, não um ataque." ||
		decided.Accepted != insulting || decided.AutoPublished() {
		t.Fatalf("approving: %v, %+v", err, decided)
	}
	r, err := w.ratings.Find(ctx, ana, sent.ID)
	if err != nil || r.Rating.Status != rating.StatusPublished || r.Rating.Body != insulting || r.Rating.Score != 2 || r.Submission != nil || published(t, w) != 1 {
		t.Fatalf("the rating after approving: %v, %+v", err, r)
	}
	// The author is told, and the queue is empty.
	events := w.notices.all()
	if last := events[len(events)-1]; last.Kind != rating.EventReviewDecided || last.Kind.ForTeam() || last.Submission.State != rating.SubmissionPublished || last.Rating.AuthorID != "user-ana" {
		t.Fatalf("the notifier was told %+v", last)
	}
	if queue, err := w.moderation.Reviews(ctx, team, rating.ReviewsQuery{}); err != nil || queue.Total != 0 {
		t.Fatalf("the queue after deciding is %v, %+v", err, queue)
	}
	// A decision is final.
	_, err = w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Approve: false, Note: "Mudei de ideia."})
	rejected(t, err, "deciding twice")

	// The log has each act, in the author's space, with no text.
	want := []string{"rating.submitted", "rating.screened", "rating.review_requested", "rating.review_decided", "rating.created"}
	if got := events2(t, w, "acme"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the log is %v, want %v", got, want)
	}
	for _, e := range entries(t, w, "acme") {
		if strings.Contains(e.Properties, "idiota") || strings.Contains(e.Description, "idiota") || strings.Contains(e.Properties, "citação") {
			t.Fatalf("the log carries a text: %+v", e)
		}
		switch e.Event {
		case "rating.review_decided":
			if e.Causer != "mod-1" || !strings.Contains(e.Properties, `"approved":true`) {
				t.Fatalf("the decision is %+v", e)
			}
		case "rating.created":
			if !strings.Contains(e.Properties, `"via":"review"`) {
				t.Fatalf("the publication does not say a review made it: %+v", e)
			}
		}
	}
}

// events2 is the names of the entries of a tenant (events is shadowed by the
// notifier's slice in the test above).
func events2(t *testing.T, w world, tenant string) []string { return events(t, w, tenant) }

func TestTheModerationDeclinesAReviewWithAReasonTheAuthorReads(t *testing.T) {
	t.Parallel()
	w, screen, sent := barred(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")
	team := moderator("mod-1")

	asked, err := w.ratings.RequestReview(ctx, ana, sent.ID, rating.ReviewRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// Declining needs the reason: it is what the author reads.
	_, err = w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Approve: false})
	if errs := rejected(t, err, "declining without a note"); len(errs.Get("note")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	if got := theOnlyRound(t, w, sent.ID); got.State != "review" {
		t.Fatalf("a refused decision changed the round: %+v", got)
	}
	declined, err := w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Note: "Chamar o dono de idiota é ofensa, não relato."})
	if err != nil || declined.State != rating.SubmissionRejected || declined.DecidedBy != "mod-1" || declined.DecisionNote == "" || declined.Accepted != "" {
		t.Fatalf("declining: %v, %+v", err, declined)
	}
	// Nothing was published, and the rating waits for a corrected text.
	if got := theOnlyRound(t, w, sent.ID); got.State != "rejected" || got.Open || got.Accepted != "" || published(t, w) != 0 {
		t.Fatalf("the round is %+v", got)
	}
	r, err := w.ratings.Find(ctx, ana, sent.ID)
	if err != nil || r.Rating.Status != rating.StatusPending || r.Submission != nil {
		t.Fatalf("the rating: %v, %+v", err, r)
	}
	history, err := w.ratings.History(ctx, ana, sent.ID)
	if err != nil || len(history) != 1 || history[0].State != rating.SubmissionRejected || history[0].DecisionNote != declined.DecisionNote || history[0].Original != insulting {
		t.Fatalf("the history is %v, %+v", err, history)
	}
	last := w.notices.all()[len(w.notices.all())-1]
	if last.Kind != rating.EventReviewDecided || last.Submission.State != rating.SubmissionRejected || last.Submission.DecisionNote != declined.DecisionNote {
		t.Fatalf("the notifier was told %+v", last)
	}

	// She corrects it and sends it again: clean, it is published at once.
	screen.answer(nil)
	fixed, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 3, Body: "O app funciona, mas o suporte demorou."})
	if err != nil || fixed.Status != rating.StatusPublished || fixed.Body != "O app funciona, mas o suporte demorou." {
		t.Fatalf("sending the corrected text: %v, %+v", err, fixed)
	}
}

func TestWhoMayAskForAReviewAndWhen(t *testing.T) {
	t.Parallel()
	w, screen, sent := barred(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")

	// Nobody but the author, whatever else they hold.
	boss := manager("acme", "user-boss")
	boss.Actions = append(boss.Actions, rating.RatingRequestReview)
	for name, who := range map[string]security.Subject{
		"a manager of the space":      boss,
		"a colleague":                 writer("acme", "user-bia"),
		"a member of another account": writer("hooli", "user-hu"),
	} {
		_, err := w.ratings.RequestReview(ctx, who, sent.ID, rating.ReviewRequest{})
		requireErr(t, err, rating.ErrNotFound, name)
	}
	_, err := w.ratings.RequestReview(ctx, author("acme", "user-ana"), sent.ID, rating.ReviewRequest{})
	requireErr(t, err, security.ErrForbidden, "the author, not granted the request")
	_, err = w.ratings.RequestReview(ctx, moderator("mod-1"), sent.ID, rating.ReviewRequest{})
	requireErr(t, err, security.ErrForbidden, "the team")
	_, err = w.ratings.RequestReview(ctx, ana, "no-such-rating", rating.ReviewRequest{})
	requireErr(t, err, rating.ErrNotFound, "a rating that is not there")
	if len(w.notices.all()) != 0 || theOnlyRound(t, w, sent.ID).State != "correction" {
		t.Fatal("a refused request changed something")
	}

	// A text the screening cleared is not reviewed: it was published, so there is
	// no round waiting.
	clean := rate(t, w, writer("hooli", "user-hu"), alarm, 5, "Funciona bem.")
	_, err = w.ratings.RequestReview(ctx, writer("hooli", "user-hu"), clean.ID, rating.ReviewRequest{})
	requireErr(t, err, rating.ErrNotFound, "a rating with nothing waiting")

	// A screening that never answered can be put in front of a person, and so can
	// a rewrite the author does not want.
	screen.answer(func(string) (rating.Screening, error) { return rating.Screening{}, errors.New("provider down") })
	down := rate(t, w, writer("initech", "user-ian"), alarm, 3, "Texto sem veredito.")
	if got := theOnlyRound(t, w, down.ID); got.State != "screening" {
		t.Fatalf("the round is %+v", got)
	}
	if asked, err := w.ratings.RequestReview(ctx, writer("initech", "user-ian"), down.ID, rating.ReviewRequest{}); err != nil || asked.State != rating.SubmissionReview {
		t.Fatalf("a screening that never answered: %v, %+v", err, asked)
	}
	screen.answer(offer)
	offered := rate(t, w, writer("umbrella", "user-uma"), alarm, 3, "Texto reescrito.")
	if asked, err := w.ratings.RequestReview(ctx, writer("umbrella", "user-uma"), offered.ID, rating.ReviewRequest{}); err != nil || asked.State != rating.SubmissionReview {
		t.Fatalf("a rewrite the author does not want: %v, %+v", err, asked)
	}

	// Without a Screener there is no gate to ask about.
	plain := install(t)
	r := rate(t, plain, writer("acme", "user-ana"), camera, 4, "Bom.")
	_, err = plain.ratings.RequestReview(ctx, writer("acme", "user-ana"), r.ID, rating.ReviewRequest{})
	requireErr(t, err, rating.ErrNotFound, "asking without a Screener")
}

func TestAnAuthorKeepsEditingWhileAReviewWaits(t *testing.T) {
	t.Parallel()
	w, screen, sent := barred(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")
	if _, err := w.ratings.RequestReview(ctx, ana, sent.ID, rating.ReviewRequest{}); err != nil {
		t.Fatal(err)
	}
	// A corrected text replaces the round in review: the request is closed as
	// revised, and the new text is screened.
	screen.answer(nil)
	fixed, err := w.ratings.Update(ctx, ana, sent.ID, rating.RateRequest{Score: 3, Body: "O app funciona."})
	if err != nil || fixed.Status != rating.StatusPublished {
		t.Fatalf("correcting: %v, %+v", err, fixed)
	}
	rs := rounds(t, w, sent.ID)
	if len(rs) != 2 || rs[0].State != "revised" || rs[0].Open || rs[1].State != "published" {
		t.Fatalf("the rounds are %+v", rs)
	}
	if queue, err := w.moderation.Reviews(ctx, moderator("mod-1"), rating.ReviewsQuery{}); err != nil || queue.Total != 0 {
		t.Fatalf("the queue still holds the request: %v, %+v", err, queue)
	}
	// Giving the rating up while a review waits closes the round too.
	w2, _, sent2 := barred(t)
	if _, err := w2.ratings.RequestReview(ctx, ana, sent2.ID, rating.ReviewRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := w2.ratings.Withdraw(ctx, ana, sent2.ID); err != nil {
		t.Fatal(err)
	}
	if got := theOnlyRound(t, w2, sent2.ID); got.State != "withdrawn" || got.Open {
		t.Fatalf("the round is %+v", got)
	}
}

func TestAReviewIsNotApprovedOverARatingThatNoLongerTakesIt(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	ana := writer("acme", "user-ana")
	team := moderator("mod-1")

	published := rate(t, w, ana, camera, 4, "Funciona bem.")
	screen.answer(insult(false))
	w.clock.advance(time.Minute)
	if _, err := w.ratings.Update(ctx, ana, published.ID, rating.RateRequest{Score: 2, Body: insulting}); err != nil {
		t.Fatal(err)
	}
	asked, err := w.ratings.RequestReview(ctx, ana, published.ID, rating.ReviewRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// The owner reports the rating that stands. The text under review cannot go
	// over it while the report is open.
	filed := report(t, w, owner("globex", "user-gil"), published.ID, "A conta nunca usou o aplicativo.")
	_, err = w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Approve: true, Note: "Pode sair."})
	if errs := rejected(t, err, "approving over a report"); len(errs.Get("body")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	if got := rounds(t, w, published.ID); got[len(got)-1].State != "review" {
		t.Fatalf("a refused approval changed the round: %+v", got)
	}
	// Once the report is decided by a change, the text is stale and is not
	// approved either; the review can still be declined.
	w.clock.advance(time.Minute)
	if _, err := w.moderation.Decide(ctx, team, filed.ID, rating.DecisionRequest{Verdict: rating.VerdictAlter, Note: "Texto ajustado.", Body: "Funciona."}); err != nil {
		t.Fatal(err)
	}
	_, err = w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Approve: true, Note: "Pode sair."})
	rejected(t, err, "approving a stale text")
	if _, err := w.moderation.DecideReview(ctx, team, asked.ID, rating.ReviewDecision{Note: "O texto é ofensivo."}); err != nil {
		t.Fatalf("declining: %v", err)
	}
	if r, err := w.ratings.Find(ctx, ana, published.ID); err != nil || r.Rating.Body != "Funciona." {
		t.Fatalf("the rating is %v, %+v", err, r.Rating)
	}
}

func TestOnlyTheTeamWorksTheQueueOfReviews(t *testing.T) {
	t.Parallel()
	w, _, sent := barred(t)
	ctx := context.Background()
	asked, err := w.ratings.RequestReview(ctx, writer("acme", "user-ana"), sent.ID, rating.ReviewRequest{})
	if err != nil {
		t.Fatal(err)
	}
	reader := security.Subject{ID: "mod-2", Tenant: realm, Verified: true, Actions: []security.Action{rating.RatingViewAll}}
	for name, who := range map[string]security.Subject{
		"an author":                   writer("acme", "user-ana"),
		"the owner":                   owner("globex", "user-gil"),
		"a team subject with no role": security.Subject{ID: "mod-3", Tenant: realm, Verified: true},
		"somebody else's tenant":      security.Subject{ID: "mod-1", Tenant: "acme", Verified: true, Actions: rating.TeamActions()},
	} {
		if _, err := w.moderation.Reviews(ctx, who, rating.ReviewsQuery{}); !errors.Is(err, security.ErrForbidden) {
			t.Errorf("%s reading the queue: %v", name, err)
		}
		if _, err := w.moderation.Review(ctx, who, asked.ID); !errors.Is(err, security.ErrForbidden) {
			t.Errorf("%s reading a review: %v", name, err)
		}
		if _, err := w.moderation.DecideReview(ctx, who, asked.ID, rating.ReviewDecision{Approve: true}); !errors.Is(err, security.ErrForbidden) {
			t.Errorf("%s deciding: %v", name, err)
		}
	}
	// Reading is not deciding.
	if _, err := w.moderation.Reviews(ctx, reader, rating.ReviewsQuery{}); err != nil {
		t.Fatalf("the reader: %v", err)
	}
	if _, err := w.moderation.DecideReview(ctx, reader, asked.ID, rating.ReviewDecision{Approve: true}); !errors.Is(err, security.ErrForbidden) {
		t.Fatalf("the reader deciding: %v", err)
	}
	if _, err := w.moderation.Review(ctx, moderator("mod-1"), "no-such-round"); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("a round that is not there: %v", err)
	}
	if _, err := w.moderation.DecideReview(ctx, moderator("mod-1"), "no-such-round", rating.ReviewDecision{Approve: true}); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("deciding a round that is not there: %v", err)
	}
	// A round that is not in review is not in the queue.
	if _, err := w.moderation.Review(ctx, moderator("mod-1"), theOnlyRound(t, w, sent.ID).ID); err != nil {
		t.Fatalf("the round in review: %v", err)
	}
}

func TestTheModerationTakesARatingDownWithNoReport(t *testing.T) {
	t.Parallel()
	w := install(t)
	ctx := context.Background()
	ana := author("acme", "user-ana")
	team := moderator("mod-1")
	sent := rate(t, w, ana, camera, 1, "Texto com dado pessoal de um empregado.")

	// The note is required: it is what the author reads.
	_, err := w.moderation.Takedown(ctx, team, sent.ID, rating.TakedownRequest{})
	if errs := rejected(t, err, "taking down with no note"); len(errs.Get("note")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
	for name, who := range map[string]security.Subject{
		"the author": ana, "the owner": owner("globex", "user-gil"),
		"another tenant's team": security.Subject{ID: "mod-1", Tenant: "acme", Verified: true, Actions: rating.TeamActions()},
		"a reader of the team":  security.Subject{ID: "mod-2", Tenant: realm, Verified: true, Actions: []security.Action{rating.RatingViewAll}},
	} {
		if _, err := w.moderation.Takedown(ctx, who, sent.ID, rating.TakedownRequest{Note: "ordem"}); !errors.Is(err, security.ErrForbidden) {
			t.Errorf("%s taking down: %v", name, err)
		}
	}
	if published(t, w) != 1 {
		t.Fatal("a refused takedown took the rating down")
	}

	w.clock.advance(time.Minute)
	taken, err := w.moderation.Takedown(ctx, team, sent.ID, rating.TakedownRequest{Note: "Ordem judicial 123: dado pessoal de terceiro."})
	if err != nil || taken.Status != rating.StatusRemoved || taken.ModerationNote != "Ordem judicial 123: dado pessoal de terceiro." || taken.ModeratedAt == nil {
		t.Fatalf("taking down: %v, %+v", err, taken)
	}
	// Nobody reads it but its author, who reads the reason, and the average does
	// not count it.
	if published(t, w) != 0 {
		t.Fatal("a rating taken down is still read by the owner")
	}
	mine, err := w.ratings.Find(ctx, ana, sent.ID)
	if err != nil || mine.Rating.Status != rating.StatusRemoved || mine.Rating.ModerationNote != taken.ModerationNote {
		t.Fatalf("the author reads %v, %+v", err, mine.Rating)
	}
	sum, err := w.ratings.Summaries(ctx, ana, []rating.Ref{camera})
	if err != nil || sum[camera].Count != 0 {
		t.Fatalf("it counts in the average: %v, %+v", err, sum)
	}
	// The team reads any rating by its identifier, and a second takedown is refused.
	entry, err := w.moderation.Rating(ctx, team, sent.ID)
	if err != nil || entry.Rating.Tenant != "acme" || entry.Rating.Status != rating.StatusRemoved || entry.Subject.Name != "Câmera Norte" {
		t.Fatalf("reading it: %v, %+v", err, entry)
	}
	_, err = w.moderation.Takedown(ctx, team, sent.ID, rating.TakedownRequest{Note: "de novo"})
	rejected(t, err, "taking down twice")
	if _, err := w.moderation.Rating(ctx, ana, sent.ID); !errors.Is(err, security.ErrForbidden) {
		t.Fatalf("the author reading through the team: %v", err)
	}
	if _, err := w.moderation.Rating(ctx, team, "no-such-rating"); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("a rating that is not there: %v", err)
	}
	// The author is told, the act is in the log and carries no text.
	last := w.notices.all()[len(w.notices.all())-1]
	if last.Kind != rating.EventTakenDown || last.Kind.ForTeam() || last.Rating.ID != sent.ID || last.Rating.ModerationNote != taken.ModerationNote {
		t.Fatalf("the notifier was told %+v", last)
	}
	got := entries(t, w, "acme")
	if tail := got[len(got)-1]; tail.Event != "rating.taken_down" || tail.Causer != "mod-1" || strings.Contains(tail.Properties, "judicial") || strings.Contains(tail.Description, "judicial") {
		t.Fatalf("the log ends %+v", tail)
	}
	// It cannot be written again over the removal.
	_, err = w.ratings.Create(ctx, ana, camera, rating.RateRequest{Score: 5})
	rejected(t, err, "rating again over a takedown")
}

func TestATakedownClosesTheOpenRoundAndLeavesAReportedRatingToTheReport(t *testing.T) {
	t.Parallel()
	w, _, sent := barred(t)
	ctx := context.Background()
	team := moderator("mod-1")
	asked, err := w.ratings.RequestReview(ctx, writer("acme", "user-ana"), sent.ID, rating.ReviewRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// A pending rating, whose text never went out, is taken down with its round.
	if _, err := w.moderation.Takedown(ctx, team, sent.ID, rating.TakedownRequest{Note: "Notificação procedente."}); err != nil {
		t.Fatalf("taking down a pending rating: %v", err)
	}
	if got := theOnlyRound(t, w, sent.ID); got.State != "rejected" || got.Open {
		t.Fatalf("the round is %+v", got)
	}
	if _, err := w.moderation.Review(ctx, team, asked.ID); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("the review of a rating taken down is still in the queue: %v", err)
	}

	// A rating a report is open on is decided through the report.
	other := install(t)
	published := rate(t, other, author("acme", "user-ana"), camera, 4, "Funciona bem.")
	report(t, other, owner("globex", "user-gil"), published.ID, "A conta nunca usou o aplicativo.")
	_, err = other.moderation.Takedown(ctx, team, published.ID, rating.TakedownRequest{Note: "Ordem judicial."})
	if errs := rejected(t, err, "taking down a rating with a report open"); len(errs.Get("note")) == 0 {
		t.Fatalf("the refusal is %v", errs)
	}
}

func TestAnybodyReadsWhatIsPublishedAndNothingThatSaysWhoWroteIt(t *testing.T) {
	t.Parallel()
	w, screen := gated(t)
	ctx := context.Background()
	team := moderator("mod-1")

	one := rate(t, w, writer("acme", "user-ana"), camera, 5, "Ótimo atendimento.")
	two := rate(t, w, writer("hooli", "user-hu"), camera, 2, "Demorou demais.")
	// Pending: a text with an insult stays out. Withdrawn and removed ones too.
	screen.answer(insult(false))
	rate(t, w, writer("initech", "user-ian"), camera, 1, insulting)
	screen.answer(nil)
	gone := rate(t, w, writer("umbrella", "user-uma"), camera, 3, "Vou apagar.")
	if err := w.ratings.Withdraw(ctx, writer("umbrella", "user-uma"), gone.ID); err != nil {
		t.Fatal(err)
	}
	down := rate(t, w, writer("wayne", "user-wes"), camera, 1, "Texto retirado do ar.")
	if _, err := w.moderation.Takedown(ctx, team, down.ID, rating.TakedownRequest{Note: "Notificação procedente."}); err != nil {
		t.Fatal(err)
	}
	// An edit leaves a trace the page can show.
	w.clock.advance(time.Hour)
	if _, err := w.ratings.Update(ctx, writer("hooli", "user-hu"), two.ID, rating.RateRequest{Score: 2, Body: "Demorou demais para responder."}); err != nil {
		t.Fatal(err)
	}

	for name, who := range map[string]security.Subject{
		"a guest": security.Guest("site"), "a signed-in subject of another tenant": author("zeta", "user-zed"), "the owner": owner("globex", "user-gil"),
	} {
		got, err := w.module.Public().Ratings(ctx, who, camera, rating.SubjectQuery{})
		if err != nil {
			t.Fatalf("%s reading: %v", name, err)
		}
		if got.Total != 2 || len(got.Rows) != 2 || got.Summary.Count != 2 || got.Summary.Rounded() != 3.5 || got.Subject.Name != "Câmera Norte" {
			t.Fatalf("%s reads %+v", name, got)
		}
		for _, row := range got.Rows {
			if row.ID == "" || row.AuthorName == "" || row.Body == "" || row.CreatedAt.IsZero() {
				t.Fatalf("a row is incomplete: %+v", row)
			}
		}
		// Newest first by default; the edit is there to be shown.
		if got.Rows[0].ID != two.ID && got.Rows[0].ID != one.ID {
			t.Fatalf("the rows are %+v", got.Rows)
		}
		// Nothing says whose account wrote them: not the author, not the tenant,
		// not who owns the subject.
		dump := fmt.Sprintf("%+v", got)
		for _, secret := range []string{"user-ana", "user-hu", "user-ian", "acme", "hooli", "initech", "globex", "idiota", "Texto retirado", "Vou apagar"} {
			if strings.Contains(dump, secret) {
				t.Fatalf("%s reads %q in %s", name, secret, dump)
			}
		}
	}
	got, err := w.module.Public().Ratings(ctx, security.Guest("site"), camera, rating.SubjectQuery{Scores: []int{2}})
	if err != nil || got.Total != 1 || got.Rows[0].ID != two.ID || got.Rows[0].EditedAt == nil || got.Rows[0].AuthorName != "Hugo Reis" || got.Rows[0].Body != "Demorou demais para responder." {
		t.Fatalf("filtering by stars: %v, %+v", err, got)
	}
	if search, err := w.module.Public().Ratings(ctx, security.Guest("site"), camera, rating.SubjectQuery{Search: "atendimento"}); err != nil || search.Total != 1 || search.Rows[0].ID != one.ID {
		t.Fatalf("searching: %v, %+v", err, search)
	}
	if paged, err := w.module.Public().Ratings(ctx, security.Guest("site"), camera, rating.SubjectQuery{PerPage: 1, Page: 2}); err != nil || len(paged.Rows) != 1 || paged.Pages != 2 || paged.Total != 2 {
		t.Fatalf("paging: %v, %+v", err, paged)
	}
	sum, err := w.module.Public().Summary(ctx, security.Guest("site"), camera)
	if err != nil || sum.Count != 2 {
		t.Fatalf("the summary: %v, %+v", err, sum)
	}
	// A subject that is not there, and a reference that is not one, are not found;
	// an order that is not an order is refused.
	if _, err := w.module.Public().Ratings(ctx, security.Guest("site"), ghost, rating.SubjectQuery{}); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("a subject that is not there: %v", err)
	}
	if _, err := w.module.Public().Summary(ctx, security.Guest("site"), rating.Ref{Type: "Bad Type", ID: "1"}); !errors.Is(err, rating.ErrNotFound) {
		t.Fatalf("a reference that is not one: %v", err)
	}
	_, err = w.module.Public().Ratings(ctx, security.Guest("site"), camera, rating.SubjectQuery{Sort: "author_id"})
	rejected(t, err, "an order that is not offered")
	// The empty subject is refused before any policy: a forgotten session is not a guest.
	if _, err := w.module.Public().Ratings(ctx, security.Subject{}, camera, rating.SubjectQuery{}); err == nil {
		t.Fatal("an empty subject read the public ratings")
	}
}
