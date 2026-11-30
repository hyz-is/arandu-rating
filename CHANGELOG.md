# Changelog

Everything worth knowing about a release of Arandu Rating is recorded here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and
the versions follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

A published module version is immutable: Go serves it from the proxy forever, so
a release is corrected by another release and never by moving a tag.

## [Unreleased]

## [0.2.0] - 2026-11-30

### Added

- A gate before publication, optional and off unless the application sets
  `Config.Screener`. A rating with a text is judged first. **A text the Screener
  finds nothing in is published at once, with no acceptance from its author**: the
  round closes as published by the screening (`AcceptedByScreening`,
  `SubmissionView.AutoPublished()`) and `RatingService.Create` and `Update` return
  the rating already published. A text with passages stays pending with the
  reasons, and its author corrects it or asks for a review by a person; a rewrite
  is published only if its author accepts it. The author's acceptance now applies
  only to a rewrite, and to a clean text whose publication was refused when it was
  screened (a report open on the rating, or the moderation changed it since the
  text was sent), which stays `ready`. An application that sets nothing publishes
  at once, as it always did, registers the same fourteen routes and boots with the
  views it already published.
- `Screener`, the interface the application implements (`Screen(ctx,
  ScreenRequest) (Screening, error)`): the package knows no model and no provider.
  It is handed the text, the subject and the locale, and nothing that identifies
  the author. It answers `Clean()`, `Problem(findings...)` (passages pointed at,
  with start and end in runes and the reason) or `Rewrite(proposal, reason)`. An
  error, or an answer that does not fit the text, leaves the text unpublished in
  the state `SubmissionScreening`, where its author sends it again.
- `StatusPending`, the status of a rating whose text waits for the gate, and the
  model `Submission` (`rating_submissions`): one row for each round, with the
  original text, the proposal, the accepted text, who accepted and when. A text
  sent again closes the open round as `SubmissionRevised` and opens a new one that
  points at it, so nothing is rewritten; a rating has one open round, held by a
  unique index. States: `SubmissionScreening`, `SubmissionCorrection`,
  `SubmissionProposed`, `SubmissionReady`, `SubmissionPublished`,
  `SubmissionRevised`, `SubmissionWithdrawn`, `SubmissionReview` and
  `SubmissionRejected`.
- `RatingService.Accept` publishes the proposal, or the author's own text of a
  ready round; the request names no text. `RatingService.History` lists the
  rounds of a rating. `Create` and `Update` send a text through the gate and
  `Withdraw` gives the open round up; the stars alone, and a text taken out, are
  published at once. A change that was screened is refused when a report is open on
  the rating or the moderation changed it since the text was sent.
- `RatingAccept` (`rating.accept`), in `Actions()`: only the author holds the
  acceptance over a rating, and `RatingManageSpace` does not extend it. It is asked
  only with a Screener.
- Human review of an automated decision (Lei nº 13.709/2018, art. 20).
  `RatingService.RequestReview(ctx, actor, id, ReviewRequest{Note})` and the action
  `RatingRequestReview` (`rating.request_review`), in `Actions()` and the author's
  alone, put a round in correction, proposed or screening in front of the
  moderation; the round moves to `SubmissionReview`. `ModerationService.Reviews`,
  `Review` and `DecideReview(ctx, actor, roundID, ReviewDecision{Approve, Note})`
  work the queue: approving publishes the author's own text as written, declining
  closes the round as `SubmissionRejected` and needs a justification, which the
  author reads. The submission gained `review_note`, `review_requested_at`,
  `decided_by`, `decided_at` and `decision_note` (`SubmissionView.ReviewNote`,
  `ReviewRequestedAt`, `DecidedBy`, `DecidedAt`, `DecisionNote`). The package draws
  no screen and registers no route for the request or the queue: the application
  draws them from these methods. The module's review page tells an author whose
  round is in review that a person will look at it.
- `ModerationService.Takedown(ctx, actor, ratingID, TakedownRequest{Note})` takes a
  published or pending rating down with no report to decide (a court order, a
  notice), with a required justification the author reads, and
  `ModerationService.Rating` reads any rating by its identifier for the team. A
  rating a report is open on is decided through the report.
- `Module.Public()`, the `PublicService` and `PublicPolicy`: what anybody reads of
  a subject's ratings, for a public page. `Ratings(ctx, actor, ref, SubjectQuery)`
  answers with `PublicRatings` -- the published ratings across every account, as
  `PublicRating` with the stars, the text, the author's name, the dates and no
  author identifier or tenant -- and `Summary(ctx, actor, ref)` with the count and
  the average. The action `RatingViewPublished` (`rating.view_published`) is a
  read opened to a guest and to any signed-in subject by the policy; it is in
  neither `Actions()` nor `TeamActions()`.
- Notifier events `EventReviewRequested` (for the team), `EventReviewDecided` and
  `EventTakenDown` (for the author), and `Event.Submission`.
- The route `rating.accept` (`POST /ratings/{id}/acceptance`, `Paths.Acceptance`,
  `/aceite` in `PortuguesePaths`), registered only with a Screener, and one more
  screen, `modules.rating.review`, where the author reads what the Screener said,
  corrects the text or accepts. `form` and `show` say that the text is checked first
  when a Screener is set (`FormPageData.Reviewed`, `ShowPageData.Reviewed`).
  `RatingDetail.Submission` and the JSON of the author's rating carry the open round.
- Migrations `20261126_0001_create_rating_submissions`, created whether or not the
  application sets a Screener, and `20261130_0001_add_review_to_rating_submissions`
  for the columns of the review. Run `aru migrate`.
- Activity `rating.submitted`, `rating.screened`, `rating.accepted`,
  `rating.review_requested`, `rating.review_decided` and `rating.taken_down`, with
  no text; the publication is still recorded as `rating.created` or
  `rating.updated`, with `via` set to `screening` or `review` when no author
  accepted it.
- Sentences in `pt-BR` and `en` for the gate, the review and the takedown.

### Changed

- `Rating.CanWithdraw` is true for a pending rating, which its author may give
  up. `Statuses` lists `StatusPending`.
- `aru model:build` regenerated the queries with aru v0.89.0.

## [0.1.0] - 2026-11-03

### Added

- Ratings with stars, reports and moderation, for the accounts of a multi-tenant
  application and for the platform team, as three separate sides: the author's
  and the owner's belong to the customer's panel and share its session, the
  moderation's to the operator console (`Module.CustomerRoutes`,
  `Module.TeamRoutes`, or `Module.Routes` for both). Each side has its own
  service, policy, controllers, screens and prefix.
- `Rating`: an account's evaluation of one subject -- a kind and an identifier
  the application chose, so the package is generic over what is rated -- with one
  to five stars and an optional text, published at once. An account rates a
  subject once, whoever in it wrote the text, and the database holds that line
  with a unique index. The author edits and deletes their own; a deleted rating
  loses its text, keeps its row, and the account can rate again over it. Its own
  rules are pure methods: `Revise`, `Withdraw`, `Renew`, `Remove`, `Alter`,
  `Release`.
- `Report`: the owner of a subject saying a rating should not stand, with a
  reason. A rating under a report keeps being published and counted until the
  moderation decides, and takes no change from its author in the meantime; it
  has one report open at a time, held by a conditional update so two reports at
  once file one. The decision keeps who decided, when, the justification, and
  the rating before and after.
- The author's side: `RatingService` with `List` (a data table paged, searched,
  ordered and filtered by stars and status on the server), `Find`, `Card`,
  `Create`, `Update`, `Withdraw`, `CanRate` and `Summaries`. An author reads what
  they wrote, or the whole space's with `rating.view_space`, and sees where each
  rating stands -- published, under review, removed by the moderation -- and the
  reason the moderation recorded.
- The owner's side: `OwnerService` with `Subjects` (the subjects the account owns
  with their average and count), `Received` (the published ratings of one, with
  the author by name and no identifier of their account), `Rating`, `Report` and
  `Filed` (the reports the account filed and what was decided about each).
- The moderation's side: `ModerationService` with `List` (the queue of reports of
  every space, oldest first), `Find` and `Decide`: remove the rating, correct its
  text, or archive the report. A removal and a correction close the report as
  upheld; the stars are the author's and stay, unless
  `Config.ModerationMayChangeScore` lets the moderation correct them. Nothing is
  deleted: a removed rating is a row that says `removed` and why.
- Averages and counts per subject count the published ratings only: a removed or
  a deleted rating does not count, and a reported one does until it is decided.
  `Summary` carries them, and `RatingService.Summaries` hands an application the
  numbers for the stars it draws beside its own catalogue.
- Three things the application provides, as interfaces in `Config`: `Subjects`
  (what a subject is, its name and link, and who owns it -- the tenant is the
  application's answer and nothing a request names), `Eligibility` (whether an
  account may rate a subject; a `false` is a 403) and, optional, `Directory` and
  `Notifier` (told when a rating is reported and when a report is decided).
- Settings with defaults, none of them a literal in a service: `MaxBodyChars`,
  `MaxReasonChars`, `MaxNoteChars`, `RequireBody`, `EditWindow`,
  `ModerationMayChangeScore` and `PageSize`.
- Fourteen routes, named `rating.*`: `rating.index`, `rating.create`,
  `rating.store`, `rating.show`, `rating.update`, `rating.withdraw`,
  `rating.owner.index`, `rating.owner.subject`, `rating.owner.reports`,
  `rating.owner.report_form`, `rating.owner.report`, `rating.team.index`,
  `rating.team.show` and `rating.team.decide`. Every GET answers the screen to a
  browser and JSON to a client that asks for it.
- Eleven actions, which arandu-permission fills on the subject and the policies
  decide on: `RatingCreate`, `RatingViewOwn`, `RatingViewSpace`, `RatingUpdate`,
  `RatingDelete`, `RatingManageSpace`, `RatingViewSummary`, `RatingViewSubject`,
  `RatingReport` (`Actions()`), `RatingViewAll` and `RatingModerate`
  (`TeamActions()`). A role opens nothing.
- Nine screens built from Kyse components -- the `Rating` group of stars, `DataTable`
  paged and filtered on the server, `Badge`, `Alert`, `FormDialog`, `Empty` --
  published to the application with `aru vendor:publish --tag=view`, in
  `pt-BR` and `en`, with no inline script or style.
- Activity recorded in arandu-activitylog under the log `rating` (`rating.created`,
  `rating.updated`, `rating.withdrawn`, `rating.reported`, `rating.removed`,
  `rating.altered`, `rating.report_dismissed`), under the Grant of the act and
  naming the operator when someone acts as the user. No entry carries a text.
- Migration `20261103_0001_create_ratings`, creating `ratings` and
  `rating_reports`.
