//go:build kyse

package rating

import (
	"github.com/arandu-io/kyse/components"

	rating "github.com/hyz-is/arandu-rating"
)

@go
// ReviewData is what the handler hands this page.
type ReviewData = rating.ReviewPageData

// sentStars is the read-only group of stars sent with the text under review.
func sentStars(data ReviewData) components.RatingProps {
	return components.RatingProps{
		ComponentProps: components.ComponentProps{Parts: components.Parts{"label": {Class: "sr-only"}}},
		Name:           "score-sent", Label: data.StarsLabel(data.Rating.Subject, data.Submission.Score), Value: data.Submission.ScoreText, ReadOnly: true,
		OptionLabels: data.Labels.StarNames(),
	}
}
@endgo

@extends('layouts.app')

@section('content')
<section class="mx-auto w-full max-w-2xl min-w-0 px-4 py-8 sm:px-6 lg:px-8">
	<p class="text-sm"><a class="text-muted-foreground hover:underline" href="{{ .BackURL }}">{{ .Labels.T("control.back") }}</a></p>

	<header class="mt-3 flex flex-wrap items-start justify-between gap-3">
		<div class="min-w-0">
			<p class="text-muted-foreground text-sm">{{ .Labels.T("screen.review_title") }}</p>
			<h1 class="text-2xl font-semibold tracking-tight break-words">{{ .Rating.Subject }}</h1>
		</div>
		<div class="flex flex-wrap gap-2">
			{!! components.Badge(components.BadgeProps{Label: .Rating.Status, Variant: rating.StatusVariant(.Rating.StatusKey)}) !!}
			{!! components.Badge(components.BadgeProps{Label: .Submission.State, Variant: "secondary"}) !!}
		</div>
	</header>

	@if(.HasErrors())
		<ul class="text-destructive mt-4 grid gap-1 text-sm" role="alert">
			@foreach(.All() as line)
				<li>{{ line }}</li>
			@endforeach
		</ul>
	@endif

	@if(.Submission.Screening)
		<div class="mt-4">{!! components.Alert(components.AlertProps{Title: .Labels.T("screen.review_screening_title"), Message: .Labels.T("screen.review_screening_lead")}) !!}</div>
	@endif
	@if(.Submission.Correction)
		<div class="mt-4">{!! components.Alert(components.AlertProps{Variant: "destructive", Title: .Labels.T("screen.review_correction_title"), Message: .Labels.T("screen.review_correction_lead")}) !!}</div>
	@endif
	@if(.Submission.Proposed)
		<div class="mt-4">{!! components.Alert(components.AlertProps{Title: .Labels.T("screen.review_proposed_title"), Message: .Labels.T("screen.review_proposed_lead")}) !!}</div>
	@endif
	@if(.Submission.Ready)
		<div class="mt-4">{!! components.Alert(components.AlertProps{Title: .Labels.T("screen.review_ready_title"), Message: .Labels.T("screen.review_ready_lead")}) !!}</div>
	@endif

	@if(.Submission.InReview)
		<div class="mt-4">{!! components.Alert(components.AlertProps{Title: .Labels.T("screen.review_waiting_title"), Message: .Labels.T("screen.review_waiting_lead")}) !!}</div>
	@endif

	@if(.Rating.Body != "")
		<div class="card mt-6 grid gap-2 p-5">
			<h2 class="text-base font-semibold">{{ .Labels.T("screen.review_published_now") }}</h2>
			<p class="text-sm break-words whitespace-pre-line">{{ .Rating.Body }}</p>
		</div>
	@endif

	<div class="card mt-6 grid gap-3 p-5">
		<h2 class="text-base font-semibold">{{ .Labels.T("screen.review_original") }}</h2>
		{!! components.Rating(sentStars(.)) !!}
		<p class="text-sm break-words whitespace-pre-line">{{ .Submission.Original }}</p>
		<p class="text-muted-foreground text-sm">{{ .Labels.T("screen.review_sent") }} {{ .Submission.Sent }}</p>
	</div>

	@if(.Submission.Correction)
		<div class="card mt-6 grid gap-3 p-5">
			<h2 class="text-base font-semibold">{{ .Labels.T("screen.review_findings_title") }}</h2>
			@if(.Submission.Reason != "")
				<p class="text-sm break-words">{{ .Submission.Reason }}</p>
			@endif
			<ul class="grid gap-3 text-sm">
				@foreach(.Submission.Findings as finding)
					<li class="grid gap-1">
						<q class="font-medium break-words">{{ finding.Quote }}</q>
						<span class="text-muted-foreground break-words">{{ finding.Reason }}</span>
					</li>
				@endforeach
			</ul>
		</div>
	@endif

	@if(.Submission.Proposed)
		<div class="card mt-6 grid gap-3 p-5">
			<h2 class="text-base font-semibold">{{ .Labels.T("screen.review_proposal") }}</h2>
			<p class="text-sm break-words whitespace-pre-line">{{ .Submission.Proposal }}</p>
			<p class="text-muted-foreground text-sm break-words">{{ .Submission.Reason }}</p>
		</div>
	@endif

	@if(.CanAccept)
		<form class="mt-6" method="post" action="{{ .AcceptURL }}">
			@csrf
			@if(.Submission.Proposed)
				<p class="text-muted-foreground mb-3 text-sm">{{ .Labels.T("screen.review_accept_proposal_lead") }}</p>
				{!! components.Button(components.ButtonProps{Label: .Labels.T("control.accept_proposal"), Type: "submit"}) !!}
			@else
				<p class="text-muted-foreground mb-3 text-sm">{{ .Labels.T("screen.review_accept_text_lead") }}</p>
				{!! components.Button(components.ButtonProps{Label: .Labels.T("control.accept_text"), Type: "submit"}) !!}
			@endif
		</form>
	@endif

	@if(.CanRevise)
		<form class="card mt-6 grid gap-4 p-5" method="post" action="{{ .UpdateURL }}">
			@csrf
			<h2 class="text-base font-semibold">{{ .Labels.T("screen.review_edit_title") }}</h2>
			<p class="text-muted-foreground text-sm">{{ .Labels.T("screen.review_edit_lead") }}</p>
			{!! components.Rating(components.RatingProps{Name: "score", Label: .Labels.T("field.score"), Value: .Submission.ScoreText, Required: true, OptionLabels: .Labels.StarNames(), Page: .Form()}) !!}
			{!! components.Textarea(components.TextareaProps{Name: "body", Label: .Labels.T("field.body"), Value: .Submission.Original, Hint: .CharsHint(.MaxChars, .BodyRequire), Rows: 6, Required: .BodyRequire, Page: .Form()}) !!}
			<div>{!! components.Button(components.ButtonProps{Label: .Labels.T("control.send_again"), Type: "submit", Variant: "outline"}) !!}</div>
		</form>
	@endif

	@if(.CanWithdraw)
		<div class="mt-6">
			{!! components.DialogTrigger(components.DialogTriggerProps{Dialog: "withdraw-rating", Label: .Labels.T("control.withdraw"), Variant: "outline"}) !!}
		</div>
		{!! components.FormDialog(components.FormDialogProps{
			ID: "withdraw-rating", Title: .Labels.T("screen.withdraw_title"), Description: .Labels.T("screen.withdraw_lead"),
			Action: .WithdrawURL, SubmitLabel: .Labels.T("control.withdraw"), SubmitVariant: "destructive",
			CancelLabel: .Labels.T("control.cancel"), CloseLabel: .Labels.T("control.close"), Alert: true, Page: .Page,
		}) !!}
	@endif
</section>
@endsection
