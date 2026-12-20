# Changelog — github.com/brizenchi/go-modules

Repository-level releases of the root module. Per-package details live in each
package's `CHANGELOG.md`; versioning rules are in [VERSIONING.md](VERSIONING.md).

## [Unreleased]

### Changed

- `templates/quickstart`: `GET /account/membership` also returns `subscription`,
  the account's subscription state (`free` / `trialing` / `trial_canceled` /
  `active` / `active_canceled` / `past_due`, the plan in force, dates, a
  pending payment, the unpaid invoice's payment page and the allowed actions).
  `membership.Evaluate` and it share one rule (`membership.StandingOf`).
- `templates/quickstart-nextjs`: `lib/billing-state.ts`, `lib/billing-presentation.ts`,
  `lib/billing-selection.ts` and `lib/pricing-checkout.ts` read that object
  (`AccountSubscription`) instead of Stripe's raw status, the same files as
  NichePop's frontend. The pricing and billing pages pass it; plan cards
  decide what they offer from it too.
- The template's backend now uses `BillingSubscription.TrialEnd` and
  `SubscriptionSnapshot.OpenInvoice` (modules/billing, unreleased): a detached
  copy of the template needs the next go-modules release
  (`scripts/verify-quickstart-release.sh <version>`).

### Changed

- `modules/billing`: stored subscription status keeps Stripe's value (no more
  `canceling`; the cancellation is `cancel_at_period_end`); ending a trial early
  no longer ends the trial when the payment fails (`pending_if_incomplete`);
  cancelling an unpaid (`past_due`) subscription ends it now and voids its open
  invoices. New `billing_subscriptions.trial_end` column and an idempotent data
  migration (`repo.MigrateSubscriptionStatus`, run by `repo.AutoMigrate`).
- `templates/quickstart-nextjs`: past-due subscriptions offer "End subscription
  now" instead of cancelling at the period end.

## [v0.3.2] — 2026-12-19

Auth and billing fixes, additive billing capabilities, and quickstart-nextjs
updates. No breaking public API, database, or configuration changes; upgrade
with `go get github.com/brizenchi/go-modules@v0.3.2`.

### Added

- `modules/billing`: support ending an active free trial early and starting
  paid billing immediately (`POST /api/v1/stripe/subscription/end-trial` and
  `/end-trial/preview`, optional `port.TrialEnder`,
  `domain.ErrSubscriptionNotTrialing`, additive `SubscriptionSnapshot.TrialEnd`
  and `event.TrialConverted` invoice metadata) (#69).
- `modules/billing`: `domain.ErrAccountNotFound` (#65), optional
  `port.SubscriptionReader`, and `domain.InvoiceItem` fields `AmountPaid`,
  `AmountRemaining`, and `HostedInvoiceURL` (#68).
- `templates/quickstart-nextjs`: `NEXT_PUBLIC_ADMIN_ONLY=true` deploys only the
  admin console, at the root of its own domain (`/users` instead of
  `/admin/users`; old `/admin/*` links redirect). Public and customer pages are
  not served and every response is `noindex`. `NEXT_PUBLIC_WEBSITE_URL` points
  the console's website links at the product site. Off by default; existing
  deployments are unchanged (#50).
- `templates/quickstart-nextjs`: `NEXT_PUBLIC_ADMIN_COSTS_ENABLED=true` enables
  a native `Costs` (`/costs` in admin-only mode, `/admin/costs` on full sites)
  administrator section wired to `/api/v1/admin/costs/*`, including KPI summary
  cards, account/conversation/report/monitor breakdowns with run & external data
  call inspection, and an interactive model pricing editor with historical cost
  recalculation. Off by default; existing deployments keep the original 5-item
  admin sidebar and return 404 for `/costs` (#56, #62, #63).

### Changed

- `modules/billing`: reset the billing cycle immediately
  (`ChangeModeImmediateResetCycle`, `billing_cycle_anchor=now`) for
  same-interval tier upgrades (monthly → monthly and yearly → yearly) with
  unused-time credit applied to the new invoice, and clamp negative upcoming
  invoice `amount_due` previews to `0` (#61).
- `templates/quickstart-nextjs`: upgraded to React 19 (#37) and Next.js 16
  (#39). The frontend is copied, not imported, so existing products update in
  their own copy.

### Fixed

- `modules/auth`: `adapter/google` `(*Provider).AuthorizeURL` no longer
  hardcodes `access_type=offline` and `prompt=consent`, defaulting to
  `prompt=select_account` unless `prompt` is explicitly provided via `extra`
  (#66).
- `modules/billing`: map missing host accounts in `CustomerStore.LoadCustomer`
  and `UserResolver.Resolve` to `domain.ErrAccountNotFound` and respond with
  HTTP 401 Unauthorized instead of HTTP 500 on authenticated billing endpoints
  (#65).
- `modules/billing`: populate full subscription snapshots on
  `checkout.session.completed`, prevent incomplete or out-of-order webhook
  events from overwriting existing period/cancellation fields, report billed
  amounts for unpaid invoices with bounded Stripe listing, and harden trialing
  subscription change/preview edge cases (#68).

## [v0.3.1] — 2026-11-30

Patch release: one billing fix and dependency updates. No public API, database
or configuration changes; upgrade with
`go get github.com/brizenchi/go-modules@v0.3.1`.

### Fixed

- `modules/billing`: changing plan or billing interval during a Stripe trial
  keeps the original `trial_end` with nothing due until it ends, instead of
  failing with `subscription_update_trial_after_billing_cycle_anchor` (upgrades)
  or being scheduled for the end of the trial (downgrades, yearly → monthly).
  Only products with `TrialDays > 0` are affected (#35).

### Security

- Dependency updates (#33), including OpenTelemetry v1.47.0 / contrib v0.72.0,
  `jackc/pgx/v5` v5.13.0 (GHSA-w9rp-vfrh-q8vv), `redis/go-redis/v9` v9.23.0,
  AWS SDK v2, `gorm` v1.31.2 and `golang.org/x/{crypto,net}`. Modules that
  depend on go-modules get these minimum versions automatically.
- `templates/quickstart-nextjs`: `next` 15.5.29 (#31). The frontend is copied,
  not imported, so existing products update `next` in their own copy.

## [v0.3.0] — 2026-11-18

First release of the single root module and of the template-owned composition
from [ADR-0001](docs/adr/0001-template-owned-composition-and-user-schema.md).
Products copied from the saascore template (`d6a572f`, 2026-08-07, or earlier)
upgrade with [docs/MIGRATE_FROM_SAASCORE.md](docs/MIGRATE_FROM_SAASCORE.md); it
covers code, frontend, data migration, verification and rollback, and is
rehearsed by `scripts/saascore-rehearsal/run.sh`.

### Breaking

Compared with `v0.2.1-0.20260807080018-d6a572f8ab3a` (checked with `apidiff`):

- Removed `stacks/saascore` and `modules/user` (all subpackages). The user table,
  module composition and event callbacks now belong to the copied
  `templates/quickstart`.
- Renamed `cmd/saascore-billing-migrate` to `cmd/legacy-billing-migrate`.
- `modules/auth`: access tokens carry `token_type`; tokens issued by earlier
  versions are rejected, so every user signs in again after upgrading.
  `POST /auth/logout` revokes the token (`jwt.Config.Revocations`).
- `modules/auth`: OAuth flows are bound to the browser.
  `OAuthService.StartOAuth`, `OAuthCallback`, `ExchangeToken` and
  `port.ExchangeCodeStore.Consume` (and `memstore.ExchangeStore.Consume`) take an
  extra challenge/verifier argument; browser clients send `challenge` to
  `/auth/:provider/authorize` and `oauth_verifier` to `/auth/exchange-token`.
- `modules/billing`: `port.EventBus.Publish` and `eventbus.InProc.Publish` return
  `error`; `port.Provider` adds `FindCheckoutSession` and `GetCheckoutSession`;
  `repo.NewCustomerStore` and `repo.NewUserResolver` take a `port.AccountLookup`;
  `repo.SubscriptionRepo.UpsertSnapshot` takes the event time and ID and reports
  whether the snapshot was applied; `app.NewWebhookService` takes a
  `port.SubscriptionRepository`; `app.CheckoutService` is no longer comparable.
- `modules/referral`: `port.EventBus.Publish` and `eventbus.InProc.Publish`
  return `error`.

### Added

- `foundation/aix`, plus the additions listed in each package's changelog.
- `cmd/legacy-billing-migrate --json` prints only the report on stdout, so it can
  be parsed; database warnings go to stderr.
