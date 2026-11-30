package rating

import (
	"context"
	"unicode/utf8"

	"github.com/arandu-io/framework/data"
	"github.com/arandu-io/framework/security"
	"github.com/arandu-io/framework/validation"
	"github.com/arandu-io/hesape/database"

	"github.com/hyz-is/arandu-rating/internal/platform"
)

// ModerationService orchestrates what the platform team does with the reports
// of every space.
//
// A moderator is a subject of Config.TeamTenant, and ModerationPolicy decides
// what they may do. The reports are in the owners' tenants and the ratings in
// the authors', so a use case here goes in steps: it asks the policy for a Grant
// in the team's own realm, reads the queue or finds the report's tenant with it,
// and then acts with a Grant scoped to each tenant it touches, which exists only
// because the first one was issued for the same action. Nothing a request names
// chooses a tenant: it is the one the rows say.
type ModerationService struct {
	*core
	policy ModerationPolicy
}

// NewModerationService wires the service over the application's database
// handle.
func NewModerationService(db *data.DB, cfg Config) *ModerationService {
	cfg = cfg.withDefaults()
	return &ModerationService{core: newCore(db, cfg), policy: ModerationPolicy{Realm: cfg.TeamTenant}}
}

// sortableQueue is the ordering allowlist of the moderation's queue.
var sortableQueue = map[string]string{
	"": "created_at", "created_at": "created_at", "decided_at": "decided_at", "status": "status",
	"reporter": "reporter_name", "subject": "subject_id",
}

// List returns a page of the reports of every space: searched by reason,
// reporter and subject, filtered by status and ordered by the server.
func (s *ModerationService) List(ctx context.Context, actor security.Subject, q ReportsQuery) (ReportPage, error) {
	g, err := security.Authorize(ctx, s.policy, actor, RatingViewAll, Report{})
	if err != nil {
		return ReportPage{}, err
	}
	column, ok := sortableQueue[q.Sort]
	if !ok {
		return ReportPage{}, s.labels.invalid("sort", "sort")
	}
	statuses, err := s.reportStatuses(q.Statuses)
	if err != nil {
		return ReportPage{}, err
	}
	perPage, page := s.paging(q.PerPage, q.Page)

	filtered := func() *platform.ReportQuery {
		b := platform.Reports(s.db)
		if len(statuses) > 0 {
			b = b.WhereIn("status", statuses)
		}
		matching(b.Base(), q.Search, "reason", "reporter_name", "subject_id")
		return b
	}
	total, err := filtered().Count(ctx, g)
	if err != nil {
		return ReportPage{}, err
	}
	rows := filtered()
	if q.Dir == "asc" {
		rows = rows.OrderBy(column)
	} else {
		rows = rows.OrderByDesc(column)
	}
	found, err := rows.OrderByDesc("id").Offset((page-1)*perPage).Limit(perPage).Get(ctx, g, platform.ReportColumns...)
	if err != nil {
		return ReportPage{}, err
	}
	out := ReportPage{Rows: make([]ReportEntry, 0, len(found)), Total: int(total), Page: page, Pages: pagesOf(int(total), perPage)}
	seen := map[Ref]Subject{}
	for _, r := range found {
		subject, err := s.describe(ctx, Ref{Type: r.SubjectType, ID: r.SubjectID}, seen)
		if err != nil {
			return ReportPage{}, err
		}
		out.Rows = append(out.Rows, ReportEntry{Report: reportViewOfPlatform(r), Subject: subject})
	}
	return out, nil
}

// Find returns one report with the rating as it stands, in whatever space they
// are: the moderation reads it all.
func (s *ModerationService) Find(ctx context.Context, actor security.Subject, id string) (ReportDetail, error) {
	at, err := s.reach(ctx, actor, RatingViewAll, id)
	if err != nil {
		return ReportDetail{}, err
	}
	read, err := scopedGrant(at.realm, RatingViewAll, at.report.RatingTenant, false)
	if err != nil {
		return ReportDetail{}, err
	}
	r, err := Ratings(s.db).WhereKey(at.report.RatingID).First(ctx, read)
	if err != nil {
		return ReportDetail{}, err
	}
	if r == nil {
		return ReportDetail{}, ErrNotFound
	}
	subject, err := s.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return ReportDetail{}, err
	}
	summary, err := s.summary(ctx, at.realm, r.Subject())
	if err != nil {
		return ReportDetail{}, err
	}
	return ReportDetail{Report: reportViewOf(at.report), Rating: ratingViewOf(r), Subject: subject, Summary: summary}, nil
}

// Decide closes an open report. The moderation removes the rating, corrects its
// text, or archives the report and changes nothing; whichever it does, the
// justification, who decided and when are kept, with the rating before and
// after. A decision is final: a report that was decided takes no other.
func (s *ModerationService) Decide(ctx context.Context, actor security.Subject, id string, in DecisionRequest) (*Report, error) {
	if errs := s.validateDecision(in); errs.Any() {
		return nil, errs
	}
	at, err := s.reach(ctx, actor, RatingModerate, id)
	if err != nil {
		return nil, err
	}
	if !at.report.IsOpen() {
		return nil, s.labels.invalid("verdict", "decided")
	}
	gRating, err := scopedGrant(at.realm, RatingModerate, at.report.RatingTenant, true)
	if err != nil {
		return nil, err
	}
	r, err := Ratings(s.db).WhereKey(at.report.RatingID).First(ctx, gRating)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, ErrNotFound
	}

	who := s.person(ctx, s.cfg.TeamTenant, actor.ID)
	note := trimmed(in.Note)
	text := body(in.Body)
	now := s.now()
	event, outcome := ActivityReportDismissed, OutcomeNone
	scoreBefore := r.Score

	switch in.Verdict {
	case VerdictRemove:
		if err := r.Remove(actor.ID, note, now); err != nil {
			return nil, s.labels.invalid("verdict", "rating_changed")
		}
		event, outcome = ActivityRatingRemoved, OutcomeRemoved
		err = at.report.Uphold(outcome, actor.ID, who.Name, note, 0, "", now)
	case VerdictAlter:
		if text == r.Body && (in.Score == 0 || in.Score == r.Score) {
			return nil, s.labels.invalid("body", "unchanged")
		}
		if err := r.Alter(text, in.Score, actor.ID, note, now); err != nil {
			return nil, s.labels.invalid("verdict", "rating_changed")
		}
		event, outcome = ActivityRatingAltered, OutcomeAltered
		err = at.report.Uphold(outcome, actor.ID, who.Name, note, r.Score, r.Body, now)
	default:
		r.Release(now)
		err = at.report.Dismiss(actor.ID, who.Name, note, now)
	}
	if err != nil {
		return nil, s.labels.invalid("verdict", "decided")
	}

	err = database.Transaction(ctx, s.db, func(ctx context.Context) error {
		if _, err := r.Save(ctx, gRating); err != nil {
			return err
		}
		_, err := at.report.Save(ctx, at.grant)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := s.record(ctx, gRating, actor, event, r.ID, r.Subject(), map[string]any{
		"report": at.report.ID, "score_before": scoreBefore, "score_after": r.Score,
	}); err != nil {
		return nil, err
	}
	subject, err := s.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return nil, err
	}
	s.notify(ctx, Event{Kind: EventDecided, Subject: subject, Rating: ratingViewOf(r), Report: reportViewOf(at.report)})
	return at.report, nil
}

// reached is a report the moderation found, and the Grants to act on it.
type reached struct {
	report *Report
	// realm is the Grant the policy issued, in the team's own tenant.
	realm security.Grant
	// grant is the realm Grant scoped to the tenant the report is in.
	grant security.Grant
}

// reach finds the report a moderator acts on and the Grants to act on it with.
//
// The policy is asked twice, as it is for an author's reading: first for the
// kind of act, with nothing in hand, and then about the report itself. Between
// them the row is found in any tenant -- through the Global table, with the
// realm's Grant -- and its tenant is the one the work is scoped to.
func (s *ModerationService) reach(ctx context.Context, actor security.Subject, a security.Action, id string) (reached, error) {
	realm, err := security.Authorize(ctx, s.policy, actor, a, Report{})
	if err != nil {
		return reached{}, err
	}
	row, err := platform.Reports(s.db).WhereKey(id).First(ctx, realm, "id", "tenant_id")
	if err != nil {
		return reached{}, err
	}
	if row == nil {
		return reached{}, ErrNotFound
	}
	g, err := scopedGrant(realm, a, row.TenantID, !reads(a))
	if err != nil {
		return reached{}, err
	}
	r, err := Reports(s.db).WhereKey(id).First(ctx, g)
	if err != nil {
		return reached{}, err
	}
	if r == nil {
		return reached{}, ErrNotFound
	}
	if _, err := security.Authorize(ctx, s.policy, actor, a, *r); err != nil {
		return reached{}, err
	}
	return reached{report: r, realm: realm, grant: g}, nil
}

// validateDecision checks a verdict, its justification and, for an alteration,
// the corrected text and stars.
func (c *core) validateDecision(in DecisionRequest) validation.Errors {
	errs := validation.Errors{}
	if !in.Verdict.Valid() {
		errs.Add("verdict", c.labels.message("verdict"))
	}
	note := trimmed(in.Note)
	switch {
	case note == "":
		errs.Add("note", c.labels.message("required"))
	case utf8.RuneCountInString(note) > c.cfg.MaxNoteChars:
		errs.Add("note", c.labels.message("max", map[string]any{"max": c.cfg.MaxNoteChars}))
	}
	if in.Verdict == VerdictAlter && utf8.RuneCountInString(body(in.Body)) > c.cfg.MaxBodyChars {
		errs.Add("body", c.labels.message("max", map[string]any{"max": c.cfg.MaxBodyChars}))
	}
	if in.Score != 0 {
		switch {
		case in.Verdict != VerdictAlter:
		case !c.cfg.ModerationMayChangeScore:
			errs.Add("score", c.labels.message("score_locked"))
		case !ValidScore(in.Score):
			errs.Add("score", c.labels.message("score"))
		}
	}
	return errs
}

// sortableReviews is the ordering allowlist of the queue of reviews.
var sortableReviews = map[string]string{
	"": "review_requested_at", "review_requested_at": "review_requested_at", "created_at": "created_at",
}

// Reviews returns a page of the reviews authors asked a person to make, in every
// space, oldest request first: the rounds in state SubmissionReview. The text
// under review is the round's, and nobody but the moderation reads it.
func (s *ModerationService) Reviews(ctx context.Context, actor security.Subject, q ReviewsQuery) (ReviewPage, error) {
	g, err := security.Authorize(ctx, s.policy, actor, RatingViewAll, Report{})
	if err != nil {
		return ReviewPage{}, err
	}
	column, ok := sortableReviews[q.Sort]
	if !ok {
		return ReviewPage{}, s.labels.invalid("sort", "sort")
	}
	perPage, page := s.paging(q.PerPage, q.Page)

	filtered := func() *platform.SubmissionQuery {
		b := platform.Submissions(s.db).Where("state", "=", string(SubmissionReview))
		matching(b.Base(), q.Search, "review_note", "original_body", "rating_id")
		return b
	}
	total, err := filtered().Count(ctx, g)
	if err != nil {
		return ReviewPage{}, err
	}
	rows := filtered()
	if q.Dir == "desc" {
		rows = rows.OrderByDesc(column)
	} else {
		rows = rows.OrderBy(column)
	}
	found, err := rows.OrderBy("id").Offset((page-1)*perPage).Limit(perPage).Get(ctx, g, platform.SubmissionColumns...)
	if err != nil {
		return ReviewPage{}, err
	}
	out := ReviewPage{Rows: make([]ReviewEntry, 0, len(found)), Total: int(total), Page: page, Pages: pagesOf(int(total), perPage)}
	seen := map[Ref]Subject{}
	for _, round := range found {
		r, err := platform.Ratings(s.db).WhereKey(round.RatingID).First(ctx, g, platform.RatingColumns...)
		if err != nil {
			return ReviewPage{}, err
		}
		if r == nil {
			return ReviewPage{}, ErrNotFound
		}
		entry, err := s.reviewEntry(ctx, round, r, seen)
		if err != nil {
			return ReviewPage{}, err
		}
		out.Rows = append(out.Rows, entry)
	}
	return out, nil
}

// Review returns one round that waits for the moderation, with its rating and
// subject.
func (s *ModerationService) Review(ctx context.Context, actor security.Subject, id string) (ReviewEntry, error) {
	g, err := security.Authorize(ctx, s.policy, actor, RatingViewAll, Report{})
	if err != nil {
		return ReviewEntry{}, err
	}
	round, err := platform.Submissions(s.db).WhereKey(id).First(ctx, g, platform.SubmissionColumns...)
	if err != nil {
		return ReviewEntry{}, err
	}
	if round == nil || SubmissionState(round.State) != SubmissionReview {
		return ReviewEntry{}, ErrNotFound
	}
	r, err := platform.Ratings(s.db).WhereKey(round.RatingID).First(ctx, g, platform.RatingColumns...)
	if err != nil {
		return ReviewEntry{}, err
	}
	if r == nil {
		return ReviewEntry{}, ErrNotFound
	}
	return s.reviewEntry(ctx, round, r, map[Ref]Subject{})
}

// reviewEntry puts a round of the queue beside the rating it is for, which the
// caller read after the policy answered, and the subject.
func (s *ModerationService) reviewEntry(ctx context.Context, round *platform.Submission, r *platform.Rating, seen map[Ref]Subject) (ReviewEntry, error) {
	subject, err := s.describe(ctx, Ref{Type: r.SubjectType, ID: r.SubjectID}, seen)
	if err != nil {
		return ReviewEntry{}, err
	}
	return ReviewEntry{Round: submissionViewOfPlatform(round), Rating: ratingViewOfPlatform(r), Subject: subject}, nil
}

// DecideReview answers an author who asked a person to look at a text the
// screening barred. Approving publishes the author's own text, as written: a
// person cleared it, and the round records who. Declining keeps it out and
// closes the round as rejected with the justification, which is required and is
// what the author reads; the rating stays as it was, pending or published with
// its old text, and the author may correct the text and send it again.
//
// A rating a report is open on, one the moderation changed since the text was
// sent and one taken down take no approval: the rating no longer takes the text.
func (s *ModerationService) DecideReview(ctx context.Context, actor security.Subject, id string, in ReviewDecision) (SubmissionView, error) {
	note := body(in.Note)
	switch {
	case !in.Approve && note == "":
		return SubmissionView{}, s.labels.invalid("note", "required")
	case utf8.RuneCountInString(note) > s.cfg.MaxNoteChars:
		return SubmissionView{}, s.labels.invalid("note", "max", map[string]any{"max": s.cfg.MaxNoteChars})
	}
	at, err := s.reachRound(ctx, actor, id)
	if err != nil {
		return SubmissionView{}, err
	}
	r, err := Ratings(s.db).WhereKey(at.round.RatingID).First(ctx, at.grant)
	if err != nil {
		return SubmissionView{}, err
	}
	if r == nil {
		return SubmissionView{}, ErrNotFound
	}
	now := s.now()
	first := r.Status == StatusPending
	err = database.Transaction(ctx, s.db, func(ctx context.Context) error {
		if !in.Approve {
			if err := at.round.Reject(actor.ID, note, now); err != nil {
				return s.labels.invalid("note", "review_decided")
			}
			_, err := at.round.Save(ctx, at.grant)
			return err
		}
		at.round.Decide(actor.ID, note, now)
		return s.publishRound(ctx, at.grant, r, at.round, at.round.OriginalBody, actor.ID, now)
	})
	if err != nil {
		return SubmissionView{}, err
	}
	if err := s.record(ctx, at.grant, actor, ActivityRatingReviewDecided, r.ID, r.Subject(), map[string]any{
		"round": at.round.ID, "approved": in.Approve,
	}); err != nil {
		return SubmissionView{}, err
	}
	if in.Approve {
		event := ActivityRatingUpdated
		if first {
			event = ActivityRatingCreated
		}
		if err := s.record(ctx, at.grant, actor, event, r.ID, r.Subject(), map[string]any{"score": r.Score, "via": "review"}); err != nil {
			return SubmissionView{}, err
		}
	}
	subject, err := s.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return SubmissionView{}, err
	}
	view := submissionViewOf(at.round)
	s.notify(ctx, Event{Kind: EventReviewDecided, Subject: subject, Rating: ratingViewOf(r), Submission: view})
	return view, nil
}

// reachedRound is a round the moderation found, and the Grant to act on it: the
// realm's, scoped to the tenant of the round.
type reachedRound struct {
	round *Submission
	grant security.Grant
}

// reachRound finds the round in review a moderator acts on and the Grant to act
// on it with, as reach does for a report: the policy is asked first, the row is
// found in any tenant through the Global table with the realm's Grant, and the
// work is scoped to the tenant the row says.
func (s *ModerationService) reachRound(ctx context.Context, actor security.Subject, id string) (reachedRound, error) {
	realm, err := security.Authorize(ctx, s.policy, actor, RatingModerate, Report{})
	if err != nil {
		return reachedRound{}, err
	}
	row, err := platform.Submissions(s.db).WhereKey(id).First(ctx, realm, "id", "tenant_id", "state")
	if err != nil {
		return reachedRound{}, err
	}
	if row == nil {
		return reachedRound{}, ErrNotFound
	}
	g, err := scopedGrant(realm, RatingModerate, row.TenantID, true)
	if err != nil {
		return reachedRound{}, err
	}
	round, err := Submissions(s.db).WhereKey(id).First(ctx, g)
	if err != nil {
		return reachedRound{}, err
	}
	if round == nil {
		return reachedRound{}, ErrNotFound
	}
	if round.State != SubmissionReview {
		return reachedRound{}, s.labels.invalid("note", "review_decided")
	}
	return reachedRound{round: round, grant: g}, nil
}

// Rating returns any rating by its identifier, in whatever space it is, as the
// tenant holds it: the moderation reads what it acts on.
func (s *ModerationService) Rating(ctx context.Context, actor security.Subject, ratingID string) (RatingEntry, error) {
	g, err := s.reachRating(ctx, actor, RatingViewAll, ratingID)
	if err != nil {
		return RatingEntry{}, err
	}
	r, err := Ratings(s.db).WhereKey(ratingID).First(ctx, g)
	if err != nil {
		return RatingEntry{}, err
	}
	if r == nil {
		return RatingEntry{}, ErrNotFound
	}
	subject, err := s.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return RatingEntry{}, err
	}
	return RatingEntry{Rating: ratingViewOf(r), Subject: subject}, nil
}

// Takedown takes a rating down with no report to decide: a court order, a notice
// the moderation found well founded. The justification is required, is kept with
// who decided and when, and is what the author reads. The rating stops counting
// and its text is read by nobody but its author; an open round of the gate is
// closed as rejected. A rating a report is open on is decided through the
// report, which can remove it, and is not taken down here.
func (s *ModerationService) Takedown(ctx context.Context, actor security.Subject, ratingID string, in TakedownRequest) (RatingView, error) {
	note := body(in.Note)
	switch {
	case note == "":
		return RatingView{}, s.labels.invalid("note", "required")
	case utf8.RuneCountInString(note) > s.cfg.MaxNoteChars:
		return RatingView{}, s.labels.invalid("note", "max", map[string]any{"max": s.cfg.MaxNoteChars})
	}
	g, err := s.reachRating(ctx, actor, RatingModerate, ratingID)
	if err != nil {
		return RatingView{}, err
	}
	r, err := Ratings(s.db).WhereKey(ratingID).First(ctx, g)
	if err != nil {
		return RatingView{}, err
	}
	if r == nil {
		return RatingView{}, ErrNotFound
	}
	now := s.now()
	err = database.Transaction(ctx, s.db, func(ctx context.Context) error {
		if err := r.TakeDown(actor.ID, note, now); err != nil {
			if bool(r.UnderReview) {
				return s.labels.invalid("note", "under_review")
			}
			return s.labels.invalid("note", "not_takedownable")
		}
		if _, err := r.Save(ctx, g); err != nil {
			return err
		}
		open, err := s.openedRound(ctx, g, r.ID)
		if err != nil || open == nil {
			return err
		}
		if open.State == SubmissionReview {
			err = open.Reject(actor.ID, note, now)
		} else {
			err = open.Close(SubmissionWithdrawn, now)
		}
		if err != nil {
			return err
		}
		_, err = open.Save(ctx, g)
		return err
	})
	if err != nil {
		return RatingView{}, err
	}
	if err := s.record(ctx, g, actor, ActivityRatingTakenDown, r.ID, r.Subject(), nil); err != nil {
		return RatingView{}, err
	}
	subject, err := s.describe(ctx, r.Subject(), map[Ref]Subject{})
	if err != nil {
		return RatingView{}, err
	}
	view := ratingViewOf(r)
	s.notify(ctx, Event{Kind: EventTakenDown, Subject: subject, Rating: view})
	return view, nil
}

// reachRating finds the tenant a rating is in, with the realm's Grant, and
// returns the Grant scoped to it for the act. The policy is asked first; a
// rating that is not there is not found.
func (s *ModerationService) reachRating(ctx context.Context, actor security.Subject, a security.Action, ratingID string) (security.Grant, error) {
	realm, err := security.Authorize(ctx, s.policy, actor, a, Report{})
	if err != nil {
		return security.Grant{}, err
	}
	row, err := platform.Ratings(s.db).WhereKey(ratingID).First(ctx, realm, "id", "tenant_id")
	if err != nil {
		return security.Grant{}, err
	}
	if row == nil {
		return security.Grant{}, ErrNotFound
	}
	return scopedGrant(realm, a, row.TenantID, !reads(a))
}
