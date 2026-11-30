package rating

import (
	"context"
	"errors"
	"time"
)

// The things the application provides. This package knows no table of
// subjects, no table of users and sends no message of its own: each of those is
// an interface the application implements with what it already has, and passes
// in Config.

// ErrNoSubject is what Subjects answers when nothing has the reference.
var ErrNoSubject = errors.New("rating: no such subject")

// ErrNoPerson is what a Directory answers when it does not know the user.
var ErrNoPerson = errors.New("rating: no such person")

// Subject is a thing that can be rated, as the application knows it.
type Subject struct {
	// Ref is what the package stores to name it.
	Ref Ref
	// Name is how screens call it, and URL where it is, or empty. A name is
	// plain text, escaped when it is drawn; a URL is the application's own
	// address, and the screens draw a link only to one that starts with "/" or
	// with https://.
	Name string
	URL  string
	// OwnerTenant is the tenant that owns the subject: the space whose people
	// may read its ratings and report them. It is the application's answer and
	// nothing a request names, and it has to be a valid tenant.
	OwnerTenant string
}

// Subjects tells the package what a subject is and who owns it.
//
// It is the application's: it reads its own catalogue. The package asks it on
// every act that depends on ownership and trusts the answer, so it answers
// ErrNoSubject for a reference that is not one and never invents an owner.
type Subjects interface {
	// Subject returns the subject, or ErrNoSubject.
	Subject(ctx context.Context, ref Ref) (Subject, error)
	// Owned returns the subjects a tenant owns, in the order a list offers
	// them. The package pages and sorts what it gets, so it is a list of a size
	// a person reads, not a table.
	Owned(ctx context.Context, tenant string) ([]Subject, error)
}

// Eligibility says whether an account may rate a subject. In an application
// where only the people who use a thing may judge it, this is where that is
// said: the package asks it before it writes a rating, and a false answer is a
// refusal.
type Eligibility interface {
	// CanRate reports whether the user of the tenant may rate the subject.
	CanRate(ctx context.Context, tenant, userID string, ref Ref) (bool, error)
}

// Person is somebody the application knows, as the screens name them.
type Person struct {
	ID    string
	Name  string
	Email string
}

// Directory names people. It is optional: without one a rating keeps its
// author's name empty, and the screens call the author by what they have.
type Directory interface {
	// Person returns a user of a tenant, or ErrNoPerson when there is none.
	Person(ctx context.Context, tenant, id string) (Person, error)
}

// ScreenRequest is what a Screener is asked about: the text, and the little
// around it that helps to judge it. It carries no tenant, no account and no
// author, so an application that sends it to a provider sends nothing that
// identifies whoever wrote it.
type ScreenRequest struct {
	// Subject is what the text is about, as Subjects answered it: its name helps
	// to tell an opinion from an accusation.
	Subject Subject
	// Text is the text the author wrote, plain, trimmed, never empty.
	Text string
	// Locale is the language of the screens the author reads, so a reason the
	// Screener writes for them comes in the same one.
	Locale string
}

// ScreenKind is what a Screener decided about a text.
type ScreenKind string

// The three things a Screener can say.
const (
	// KindClean says it found nothing to take out. The text is published at
	// once.
	KindClean ScreenKind = "clean"
	// KindProblem says it found passages that should not be published, and
	// points at them. The author corrects them.
	KindProblem ScreenKind = "problem"
	// KindRewrite says it found a problem and offers the text without it. The
	// author accepts the offer or corrects the text by hand.
	KindRewrite ScreenKind = "rewrite"
)

// Finding is a passage of the text a Screener points at.
//
// Start and End are offsets in runes, not bytes, into the Text the Screener was
// handed: Start counts from zero and is included, End is not.
type Finding struct {
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Reason string `json:"reason"`
}

// Quote is the passage the finding points at in the text it was found in, and
// empty when it points outside it.
func (f Finding) Quote(text string) string {
	runes := []rune(text)
	if f.Start < 0 || f.End > len(runes) || f.Start >= f.End {
		return ""
	}
	return string(runes[f.Start:f.End])
}

// Screening is what a Screener answers: clean, problems pointed at, or a
// rewrite offered with the reason. Build one with Clean, Problem or Rewrite.
type Screening struct {
	Kind ScreenKind
	// Findings are the passages. A KindProblem answer carries at least one; a
	// KindRewrite answer may carry the ones its rewrite takes out.
	Findings []Finding
	// Proposal is the text offered in place of the author's, for KindRewrite.
	Proposal string
	// Reason is why, in a sentence the author reads: for a rewrite, what it
	// changes and why.
	Reason string
}

// Clean answers that the text has nothing to take out.
func Clean() Screening { return Screening{Kind: KindClean} }

// Problem answers that these passages should not be published. The author
// corrects them; the package never changes the text itself.
func Problem(findings ...Finding) Screening {
	return Screening{Kind: KindProblem, Findings: findings}
}

// Rewrite answers with the text it offers in place of the author's and the
// reason. The rewrite is published only if its author accepts it.
func Rewrite(proposal, reason string) Screening {
	return Screening{Kind: KindRewrite, Proposal: proposal, Reason: reason}
}

// Screener judges a text before it is published.
//
// It is the application's, and optional: without one every rating is published
// as soon as it is sent. With one, the answer is one of three things -- the text
// is clean, the text has passages to correct, or here is a rewrite. A clean text
// is published at once, with no word from its author; a text with passages stays
// pending with the reasons, and its author corrects it or asks for a person on
// the team to look at it (RequestReview); a rewrite is published only if its
// author accepts it. The package knows nothing about how it judges: a model, a
// list of words, a person on a queue. It never changes the text by itself.
//
// Screen runs while the author waits, once for each text sent, with the request's
// own context, so a Screener that talks to a provider sets its own timeout. It
// has to be safe to call from several requests at once. An error, and an answer
// that does not fit the text, leave the text unpublished and in the state
// SubmissionScreening, where its author can send it again: the package fails
// closed.
type Screener interface {
	Screen(ctx context.Context, in ScreenRequest) (Screening, error)
}

// EventKind says what happened that somebody should be told about.
type EventKind string

// The events a Notifier is told about.
const (
	// EventReported is a rating the owner of a subject reported. The moderation
	// is the one to tell.
	EventReported EventKind = "rating.reported"
	// EventDecided is a report the moderation decided. The reporter is the one
	// to tell, and the author of the rating when the decision touched it.
	EventDecided EventKind = "rating.decided"
	// EventReviewRequested is an author asking a person on the team to look at a
	// text the screening barred. The moderation is the one to tell.
	EventReviewRequested EventKind = "rating.review_requested"
	// EventReviewDecided is the moderation's answer to that request. The author
	// is the one to tell: the round is published, or rejected with a reason.
	EventReviewDecided EventKind = "rating.review_decided"
	// EventTakenDown is the moderation taking a rating down with no report to
	// decide. The author is the one to tell, with the reason in the rating.
	EventTakenDown EventKind = "rating.taken_down"
)

// ForTeam says whether the moderation is the one to tell.
func (k EventKind) ForTeam() bool { return k == EventReported || k == EventReviewRequested }

// Event is what a Notifier is handed.
type Event struct {
	Kind    EventKind
	Subject Subject
	// Rating is the rating after the change.
	Rating RatingView
	// Report is the report after the change.
	Report ReportView
	// Submission is the round after the change, for the events of the gate: a
	// review asked for or decided. It is empty for the others.
	Submission SubmissionView
}

// Notifier tells people that something happened.
//
// The application implements it with its own mailer: this package sends no
// message. Notify runs after the change is stored, and its error does not undo
// the change: the report is filed and the decision taken, and a mail server
// that is down is no reason to ask anybody to do it twice. The error is logged
// and the request goes on. An application that must not lose a notification
// enqueues it here and delivers it from its queue.
type Notifier interface {
	Notify(ctx context.Context, e Event) error
}

// RateRequest is what an author gives when they rate a subject. There is no
// tenant, no author and no subject here and there must never be one in the
// body: the tenant and the author come from the Grant and the session, and the
// subject from the address.
type RateRequest struct {
	Score int
	Body  string
}

// ReportRequest is what the owner of a subject gives when they report a rating.
type ReportRequest struct {
	Reason string
}

// DecisionRequest is what the moderation gives when it decides a report.
type DecisionRequest struct {
	Verdict Verdict
	// Note is the justification, kept with the decision. For a removal or an
	// alteration it is also what the author reads.
	Note string
	// Body is the corrected text, for VerdictAlter.
	Body string
	// Score is the corrected stars, for VerdictAlter, and only when
	// Config.ModerationMayChangeScore allows it. Zero keeps the stars.
	Score int
}

// ReviewRequest is what an author gives when they ask a person on the team to
// look at a text the screening barred.
type ReviewRequest struct {
	// Note is what the author wants the reviewer to know, plain text, optional.
	Note string
}

// ReviewDecision is what the moderation gives when it decides a review. A
// review is approved or declined: approving publishes the author's own text, so
// a person cleared it, and declining keeps it out with the reason the author
// reads.
type ReviewDecision struct {
	Approve bool
	// Note is the justification, kept with the decision and read by the author.
	// It is required when the review is declined.
	Note string
}

// TakedownRequest is what the moderation gives when it takes a rating down with
// no report to decide: a court order, a notice. The note is required and is
// what the author reads.
type TakedownRequest struct {
	Note string
}

// ReviewsQuery narrows the queue of reviews the authors asked for. Page counts
// from one.
type ReviewsQuery struct {
	// Search matches the author's note, the text sent and the rating's
	// identifier.
	Search  string
	Sort    string
	Dir     string
	Page    int
	PerPage int
}

// ListQuery narrows the author's list. Page counts from one.
type ListQuery struct {
	Search string
	// Scores narrows to ratings with these stars.
	Scores   []int
	Statuses []Status
	Sort     string
	Dir      string
	Page     int
	PerPage  int
}

// OwnedQuery narrows the list of subjects the owner owns. Page counts from one.
type OwnedQuery struct {
	Search  string
	Sort    string
	Dir     string
	Page    int
	PerPage int
}

// SubjectQuery narrows the ratings of one subject. Page counts from one.
type SubjectQuery struct {
	Search  string
	Scores  []int
	Sort    string
	Dir     string
	Page    int
	PerPage int
}

// ReportsQuery narrows a list of reports, the owner's own or the moderation's
// queue. Page counts from one.
type ReportsQuery struct {
	// Search matches the reason, the reporter's name and the subject's
	// identifier.
	Search   string
	Statuses []ReportStatus
	Sort     string
	Dir      string
	Page     int
	PerPage  int
}

// RatingEntry is a rating with the subject it is about.
type RatingEntry struct {
	Rating  RatingView
	Subject Subject
}

// RatingPage is one page of ratings, and how many rows the whole list has.
type RatingPage struct {
	Rows  []RatingEntry
	Total int
	Page  int
	Pages int
}

// ReportEntry is a report with the subject it is about.
type ReportEntry struct {
	Report  ReportView
	Subject Subject
}

// ReportPage is one page of reports.
type ReportPage struct {
	Rows  []ReportEntry
	Total int
	Page  int
	Pages int
}

// OwnedEntry is a subject the owner owns, and what its ratings add up to.
type OwnedEntry struct {
	Subject Subject
	Summary Summary
}

// OwnedPage is one page of the owner's subjects.
type OwnedPage struct {
	Rows  []OwnedEntry
	Total int
	Page  int
	Pages int
}

// SubjectCard is a subject as the form that rates it shows it.
type SubjectCard struct {
	Subject Subject
	Summary Summary
	// Rated says the account already has a rating of it that stands, and
	// RatingID is that rating: the form that rates the subject is then the
	// rating's own page. A rating the author withdrew does not count.
	Rated    bool
	RatingID string
}

// RatingDetail is one rating as its author reads it.
type RatingDetail struct {
	Rating  RatingView
	Subject Subject
	Summary Summary
	// CanEdit and CanWithdraw say whether the rating's own state allows it; the
	// policy still decides whether the subject may.
	CanEdit     bool
	CanWithdraw bool
	// Submission is the round of the gate that still waits for the author, nil
	// when there is none or the application configured no Screener.
	Submission *SubmissionView
}

// SubjectRatings is a subject's published ratings as its owner reads them.
type SubjectRatings struct {
	Subject Subject
	Summary Summary
	Page    RatingPage
}

// ReviewEntry is a round the author asked a person to look at, with the rating it
// is for and the subject it is about. The rating is read across tenants, so its
// text is the one published, and the text under review is the round's.
type ReviewEntry struct {
	Round   SubmissionView
	Rating  RatingView
	Subject Subject
}

// ReviewPage is one page of the queue of reviews.
type ReviewPage struct {
	Rows  []ReviewEntry
	Total int
	Page  int
	Pages int
}

// ReportDetail is one report as the moderation reads it: with the rating as it
// stands now, which can differ from the one reported only by a decision.
type ReportDetail struct {
	Report  ReportView
	Rating  RatingView
	Subject Subject
	Summary Summary
}

// pagesOf is how many pages of perPage rows hold total rows, at least one.
func pagesOf(total, perPage int) int {
	if perPage <= 0 || total <= 0 {
		return 1
	}
	return (total + perPage - 1) / perPage
}

// clock is what the services read the time from.
type clock func() time.Time
