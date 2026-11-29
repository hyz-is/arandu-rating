# Upgrade Guide

## Unreleased

## v0.2.0

Nothing to change to keep what you have: without `Config.Screener` the package
publishes every rating at once, registers the same routes and boots with the views
you already published. Run `aru migrate` for `20261126_0001_create_rating_submissions`,
which is created either way.

To turn the gate on:

1. Implement `rating.Screener` and set `Config.Screener` (see the README).
2. Declare `rating.RatingAccept` through `rating.Actions()` in the permission
   catalogue and grant it with `rating.create`: an author without it can send a
   text and cannot publish it.
3. Publish the views again (`aru vendor:publish --tag=view`) to get
   `modules/rating/review`; with a Screener the module refuses to boot until
   `aru view:build` has compiled it. `form` and `show` carry a line about the
   check as well; a conflict is reported and left alone.

`Paths` gained `Acceptance`; a positional literal of `Paths` no longer compiles,
a keyed one does.

## v0.1.0

First release: nothing to upgrade from. A new installation reads the README, in
this order: `go get`, the wiring (`TeamTenant`, `Subjects` and `Eligibility` are
the required settings), the actions in the arandu-permission catalogue,
`aru migrate`, and `aru vendor:publish` with `aru view:build` for the screens.
The package requires Framework v0.67.0, Hesape v0.88.0, Kyse v0.51.0 (the
`Rating` group of stars first appears there) and arandu-activitylog v0.7.1, and
Go 1.26.10.
