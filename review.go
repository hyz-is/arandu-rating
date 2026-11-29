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
// Screener; the answer puts the round in one of three states -- ready, because
// nothing was found, correction, because passages were pointed at, proposed,
// because a rewrite was offered -- and only the author's acceptance of a ready or
// proposed round publishes anything. A text sent again closes the open round as
// revised and opens another, so what the Screener proposed and what the author
// did about it stay on record. The package never changes a text by itself: a
// rewrite is published only if it is accepted.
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
// An error from the Screener, and an answer that does not fit the text, are
// logged without the text and leave the round as it is, in
// SubmissionScreening. Only a failure to save or to record what was answered is
// returned.
func (c *core) screenRound(ctx context.Context, g security.Grant, actor security.Subject, r *Rating, round *Submission) error {
	subject, err := c.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return err
	}
	answer, err := c.cfg.Screener.Screen(ctx, ScreenRequest{Subject: subject, Text: round.OriginalBody, Locale: c.cfg.Locale})
	if err != nil {
		c.cfg.Logger.Warn("rating: the screener failed; the text stays unpublished", "rating", r.ID, "round", round.ID, "error", err)
		return nil
	}
	answer, err = c.checkScreening(answer, round.OriginalBody)
	if err != nil {
		c.cfg.Logger.Warn("rating: the screener's answer cannot be used; the text stays unpublished", "rating", r.ID, "round", round.ID, "error", err)
		return nil
	}
	if err := round.Apply(answer, c.now()); err != nil {
		return err
	}
	if _, err := round.Save(ctx, g); err != nil {
		return err
	}
	return c.record(ctx, g, actor, ActivityRatingScreened, r.ID, r.Subject(), map[string]any{
		"round": round.ID, "verdict": string(answer.Kind), "findings": len(answer.Findings),
	})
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

// Accept publishes the text the screening cleared or rewrote, and only its
// author can: the proposal when the Screener offered one, the author's own text
// when it found nothing. The request names no text, so what is published is what
// was screened and nothing the author could type after it; a text with passages
// to correct is sent again, and is not accepted.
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
		switch {
		case bool(r.UnderReview):
			return s.labels.invalid("body", "under_review")
		case !r.TakesRound(round.CreatedAt):
			return s.labels.invalid("body", "round_stale")
		}
		version = "text"
		if round.State == SubmissionProposed {
			version = "proposal"
		}
		first = r.Status == StatusPending
		now := s.now()
		if err := r.Publish(round.Score, text, now); err != nil {
			return s.labels.invalid("body", "round_stale")
		}
		if err := round.Accept(actor.ID, now); err != nil {
			return err
		}
		if _, err := r.Save(ctx, g); err != nil {
			return err
		}
		if _, err := round.Save(ctx, g); err != nil {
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
