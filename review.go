package rating

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/arandu-io/framework/data"
	"github.com/arandu-io/framework/security"
	"github.com/arandu-io/hesape/database"
)

// This file is the gate before publication: what happens to a text between the
// moment its author sends it and the moment it is published, when the
// application configured a Screener.
//
// A text goes through rounds. Sending one writes a Submission and asks the
// Screener; the answer decides what happens next:
//
//   - nothing was found: the text is published at once, in the same request, and
//     the round closes as published by the screening, with no word from the
//     author. If the rating cannot take it at that moment (a report is open on
//     it, or the moderation changed it since the text was sent) the round stays
//     ready and the author accepts it later;
//   - passages were pointed at: the round is in correction and the rating stays
//     pending with the reasons. The author sends a corrected text, or asks a
//     person on the team to look at it (RequestReview, LGPD art. 20);
//   - a rewrite was offered: the round is proposed, and the rewrite is published
//     only if its author accepts it.
//
// A text sent again closes the open round as revised and opens another, so what
// the Screener proposed and what the author did about it stay on record. The
// package never changes a text by itself, and the automatic publication is only
// for a text the Screener left exactly as the author wrote it.
//
// Nothing here authorizes anything: every helper is reached after the exported
// method that called it asked the policy and holds the Grant.

// maxFindings is how many passages one answer of the Screener may point at. An
// answer with more is not a list a person can act on, and is refused.
const maxFindings = 20

// gates says whether a text goes through the gate: there is a Screener, and the
// text is not empty. Stars alone carry no text to judge, and a rating whose text
// was taken out has nothing left to publish that needs the author's word.
func (c *core) gates(text string) bool { return c.cfg.Screener != nil && text != "" }

// openedRound is the round of a rating that still waits, or nil.
func (c *core) openedRound(ctx context.Context, g security.Grant, ratingID string) (*Submission, error) {
	return Submissions(c.db).Where("open_for", "=", ratingID).First(ctx, g)
}

// closeOpenRound closes the round of a rating that still waits, if there is one,
// in the way the act says: replaced by another text, or given up with the
// rating. It returns the round it closed.
func (c *core) closeOpenRound(ctx context.Context, g security.Grant, ratingID string, state SubmissionState, now time.Time) (*Submission, error) {
	open, err := c.openedRound(ctx, g, ratingID)
	if err != nil || open == nil {
		return nil, err
	}
	if err := open.Close(state, now); err != nil {
		return nil, err
	}
	if _, err := open.Save(ctx, g); err != nil {
		return nil, err
	}
	return open, nil
}

// openRound writes the round of a text the author sent for a rating, closing the
// one that was open as replaced. It runs inside the caller's transaction, so a
// rating never holds two open rounds and never loses one without gaining the
// next.
func (c *core) openRound(ctx context.Context, g security.Grant, actor security.Subject, r *Rating, score int, text string, now time.Time) (*Submission, error) {
	previous := ""
	closed, err := c.closeOpenRound(ctx, g, r.ID, SubmissionRevised, now)
	if err != nil {
		return nil, err
	}
	if closed != nil {
		previous = closed.ID
	}
	row, err := Submissions(c.db).New()
	if err != nil {
		return nil, err
	}
	if row.ID, err = data.NewID(); err != nil {
		return nil, err
	}
	row.TenantID = data.Tenant(g)
	row.RatingID, row.PreviousID, row.AuthorID = r.ID, previous, actor.ID
	row.State = SubmissionScreening
	row.Score, row.OriginalBody = score, text
	open := r.ID
	row.OpenFor = &open
	row.CreatedAt, row.UpdatedAt = now, now
	if _, err := row.Save(ctx, g); err != nil {
		return nil, err
	}
	return row, nil
}

// screenRound asks the Screener about the text of a round that was just written,
// and records the answer. The Screener is asked outside any transaction: it may
// take as long as a provider takes, and the round is already written, so a
// failure leaves a text that is not published and can be sent again.
//
// A clean answer publishes the text before this returns, and the rating it
// answers with is the one as it stands. An error from the Screener, and an
// answer that does not fit the text, are logged without the text and leave the
// round as it is, in SubmissionScreening, with the rating unchanged. Only a
// failure to save or to record what was answered is returned.
func (c *core) screenRound(ctx context.Context, g security.Grant, actor security.Subject, r *Rating, round *Submission) (*Rating, error) {
	subject, err := c.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return nil, err
	}
	answer, err := c.cfg.Screener.Screen(ctx, ScreenRequest{Subject: subject, Text: round.OriginalBody, Locale: c.cfg.Locale})
	if err != nil {
		c.cfg.Logger.Warn("rating: the screener failed; the text stays unpublished", "rating", r.ID, "round", round.ID, "error", err)
		return r, nil
	}
	answer, err = c.checkScreening(answer, round.OriginalBody)
	if err != nil {
		c.cfg.Logger.Warn("rating: the screener's answer cannot be used; the text stays unpublished", "rating", r.ID, "round", round.ID, "error", err)
		return r, nil
	}
	if err := round.Apply(answer, c.now()); err != nil {
		return nil, err
	}
	if _, err := round.Save(ctx, g); err != nil {
		return nil, err
	}
	if err := c.record(ctx, g, actor, ActivityRatingScreened, r.ID, r.Subject(), map[string]any{
		"round": round.ID, "verdict": string(answer.Kind), "findings": len(answer.Findings),
	}); err != nil {
		return nil, err
	}
	if answer.Kind != KindClean {
		return r, nil
	}
	return c.publishClean(ctx, g, actor, r, round)
}

// publishClean publishes the text of a round the Screener found nothing in, with
// no acceptance from the author: the round closes as published by the screening
// (AcceptedByScreening) and the text is the one the author wrote.
//
// The rating is read again inside the transaction, because the screening may
// have taken as long as a provider takes. When it cannot take the text now -- a
// report is open on it, or the moderation changed it since the text was sent --
// nothing is written, the round stays ready and the author accepts it later,
// which is the same publication under the author's word.
func (c *core) publishClean(ctx context.Context, g security.Grant, actor security.Subject, r *Rating, round *Submission) (*Rating, error) {
	var out *Rating
	first := false
	err := database.Transaction(ctx, c.db, func(ctx context.Context) error {
		fresh, err := Ratings(c.db).WhereKey(r.ID).First(ctx, g)
		if err != nil {
			return err
		}
		if fresh == nil {
			return ErrNotFound
		}
		if c.canPublish(fresh, round) != nil {
			return nil
		}
		first = fresh.Status == StatusPending
		if err := c.publishRound(ctx, g, fresh, round, round.OriginalBody, AcceptedByScreening, c.now()); err != nil {
			return err
		}
		out = fresh
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		return r, nil
	}
	event := ActivityRatingUpdated
	if first {
		event = ActivityRatingCreated
	}
	if err := c.record(ctx, g, actor, event, out.ID, out.Subject(), map[string]any{"score": out.Score, "via": AcceptedByScreening}); err != nil {
		return nil, err
	}
	return out, nil
}

// canPublish says whether a round's text may be published over the rating now,
// with the refusal the author or the moderator reads when it may not: a report is
// open on the rating, or it is no longer there to take the text.
func (c *core) canPublish(r *Rating, round *Submission) error {
	switch {
	case bool(r.UnderReview):
		return c.labels.invalid("body", "under_review")
	case !r.TakesRound(round.CreatedAt):
		return c.labels.invalid("body", "round_stale")
	}
	return nil
}

// publishRound publishes the text over the rating and closes the round as
// published, by whoever cleared it, in the caller's transaction. It checks
// canPublish itself, so the two ways in -- the screening and a person -- cannot
// publish what the rating no longer takes.
func (c *core) publishRound(ctx context.Context, g security.Grant, r *Rating, round *Submission, text, by string, now time.Time) error {
	if err := c.canPublish(r, round); err != nil {
		return err
	}
	if err := r.Publish(round.Score, text, now); err != nil {
		return c.labels.invalid("body", "round_stale")
	}
	if err := round.Publish(text, by, now); err != nil {
		return err
	}
	if _, err := r.Save(ctx, g); err != nil {
		return err
	}
	_, err := round.Save(ctx, g)
	return err
}

// checkScreening holds what a Screener answered to what the package can store
// and show: a kind that exists, passages that point inside the text, a proposal
// that is a different text and fits a rating, and a reason wherever the author
// is told one. It returns the answer cleaned of what a kind does not use, and
// clipped where a reason is longer than the package keeps.
func (c *core) checkScreening(in Screening, text string) (Screening, error) {
	out := Screening{Kind: in.Kind}
	runes := utf8.RuneCountInString(text)
	if len(in.Findings) > maxFindings {
		return Screening{}, fmt.Errorf("%d passages pointed at, at most %d are shown", len(in.Findings), maxFindings)
	}
	findings := make([]Finding, 0, len(in.Findings))
	for _, f := range in.Findings {
		if f.Start < 0 || f.End > runes || f.Start >= f.End {
			return Screening{}, fmt.Errorf("the passage %d-%d is not inside a text of %d characters", f.Start, f.End, runes)
		}
		f.Reason = clip(trimmed(f.Reason), c.cfg.MaxReasonChars)
		if f.Reason == "" {
			return Screening{}, fmt.Errorf("the passage %d-%d has no reason", f.Start, f.End)
		}
		findings = append(findings, f)
	}
	switch in.Kind {
	case KindClean:
		return out, nil
	case KindProblem:
		if len(findings) == 0 {
			return Screening{}, fmt.Errorf("a problem points at no passage")
		}
		out.Findings, out.Reason = findings, clip(trimmed(in.Reason), c.cfg.MaxReasonChars)
		return out, nil
	case KindRewrite:
		proposal := body(in.Proposal)
		switch {
		case proposal == "":
			return Screening{}, fmt.Errorf("a rewrite offers no text")
		case proposal == text:
			return Screening{}, fmt.Errorf("a rewrite offers the same text")
		case utf8.RuneCountInString(proposal) > c.cfg.MaxBodyChars:
			return Screening{}, fmt.Errorf("a rewrite of %d characters does not fit a rating of at most %d", utf8.RuneCountInString(proposal), c.cfg.MaxBodyChars)
		}
		out.Reason = clip(trimmed(in.Reason), c.cfg.MaxReasonChars)
		if out.Reason == "" {
			return Screening{}, fmt.Errorf("a rewrite gives no reason")
		}
		out.Findings, out.Proposal = findings, proposal
		return out, nil
	}
	return Screening{}, fmt.Errorf("%q is not something a screener can answer", in.Kind)
}

// Accept publishes the text the screening rewrote, and only its author can: the
// proposal when the Screener offered one. It also publishes the author's own
// text when the Screener found nothing but the publication was refused at that
// moment (a report was open on the rating, or the moderation had changed it), so
// the round stayed ready; a clean text that could be published already was. The
// request names no text, so what is published is what was screened and nothing
// the author could type after it; a text with passages to correct is sent again
// or put in front of the moderation, and is not accepted.
//
// The rating's stars are the ones sent with the text. A rating a report is open
// on, one the moderation changed since the text was sent, and one that is no
// longer there to take it refuse the acceptance, and the author sends the text
// again.
func (s *RatingService) Accept(ctx context.Context, actor security.Subject, id string) (*Rating, error) {
	g, err := security.Authorize(ctx, s.policy, actor, RatingAccept, Rating{})
	if err != nil {
		return nil, err
	}
	if s.cfg.Screener == nil {
		return nil, ErrNotFound
	}
	var published *Rating
	var version string
	var first bool
	err = database.Transaction(ctx, s.db, func(ctx context.Context) error {
		r, err := s.owned(ctx, g, actor, RatingAccept, id)
		if err != nil {
			return err
		}
		round, err := s.openedRound(ctx, g, r.ID)
		if err != nil {
			return err
		}
		if round == nil {
			return ErrNotFound
		}
		text, ok := round.Acceptable()
		if !ok {
			return s.labels.invalid("body", "not_ready")
		}
		version = "text"
		if round.State == SubmissionProposed {
			version = "proposal"
		}
		first = r.Status == StatusPending
		if err := s.publishRound(ctx, g, r, round, text, actor.ID, s.now()); err != nil {
			return err
		}
		published = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := s.record(ctx, g, actor, ActivityRatingAccepted, published.ID, published.Subject(), map[string]any{"version": version}); err != nil {
		return nil, err
	}
	event := ActivityRatingUpdated
	props := map[string]any{"score": published.Score}
	if first {
		event = ActivityRatingCreated
	}
	if err := s.record(ctx, g, actor, event, published.ID, published.Subject(), props); err != nil {
		return nil, err
	}
	return published, nil
}

// History returns the rounds a rating went through, newest first: what the
// author sent, what the Screener answered and what was accepted. It is the
// author's own record, read under the same rule as the rating itself.
func (s *RatingService) History(ctx context.Context, actor security.Subject, id string) ([]SubmissionView, error) {
	g, scope, err := s.authorizeView(ctx, actor)
	if err != nil {
		return nil, err
	}
	r, err := s.seen(ctx, g, scope, actor, id)
	if err != nil {
		return nil, err
	}
	rounds, err := Submissions(s.db).Where("rating_id", "=", r.ID).OrderByDesc("created_at").OrderByDesc("id").Get(ctx, g)
	if err != nil {
		return nil, err
	}
	out := make([]SubmissionView, 0, len(rounds))
	for _, round := range rounds {
		out = append(out, submissionViewOf(round))
	}
	return out, nil
}

// RequestReview puts a text the screening barred in front of a person on the
// team (Lei nº 13.709/2018, art. 20: the review of an automated decision). Only
// the author can, over the round that waits: one with passages to correct, one
// with a rewrite the author does not want, or one the Screener never answered. A
// text that was cleared is accepted instead, and a review already asked for is
// waiting for its answer.
//
// Nothing is published by asking. The round moves to SubmissionReview, the
// author's note is kept with it, the moderation is told (EventReviewRequested)
// and its answer comes through ModerationService.DecideReview. Until then the
// author may still correct the text, which replaces the round, or give the
// rating up.
func (s *RatingService) RequestReview(ctx context.Context, actor security.Subject, id string, in ReviewRequest) (SubmissionView, error) {
	g, err := security.Authorize(ctx, s.policy, actor, RatingRequestReview, Rating{})
	if err != nil {
		return SubmissionView{}, err
	}
	if s.cfg.Screener == nil {
		return SubmissionView{}, ErrNotFound
	}
	note := clip(body(in.Note), s.cfg.MaxReasonChars)
	var r *Rating
	var round *Submission
	err = database.Transaction(ctx, s.db, func(ctx context.Context) error {
		var err error
		if r, err = s.owned(ctx, g, actor, RatingRequestReview, id); err != nil {
			return err
		}
		if round, err = s.openedRound(ctx, g, r.ID); err != nil {
			return err
		}
		switch {
		case round == nil:
			return ErrNotFound
		case round.State == SubmissionReview:
			return s.labels.invalid("body", "review_requested")
		case !round.CanRequestReview():
			return s.labels.invalid("body", "review_not_needed")
		}
		if err := round.RequestReview(note, s.now()); err != nil {
			return s.labels.invalid("body", "review_not_needed")
		}
		_, err = round.Save(ctx, g)
		return err
	})
	if err != nil {
		return SubmissionView{}, err
	}
	if err := s.record(ctx, g, actor, ActivityRatingReviewRequested, r.ID, r.Subject(), map[string]any{"round": round.ID}); err != nil {
		return SubmissionView{}, err
	}
	subject, err := s.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return SubmissionView{}, err
	}
	view := submissionViewOf(round)
	s.notify(ctx, Event{Kind: EventReviewRequested, Subject: subject, Rating: ratingViewOf(r), Submission: view})
	return view, nil
}
