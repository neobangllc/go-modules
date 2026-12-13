# Changelog — github.com/brizenchi/go-modules

Repository-level releases of the root module. Per-package details live in each
package's `CHANGELOG.md`; versioning rules are in [VERSIONING.md](VERSIONING.md).

## [Unreleased]

### Added

- `templates/quickstart-nextjs`: `NEXT_PUBLIC_ADMIN_ONLY=true` deploys only the
  admin console, at the root of its own domain (`/users` instead of
  `/admin/users`; old `/admin/*` links redirect). Public and customer pages are
  not served and every response is `noindex`. `NEXT_PUBLIC_WEBSITE_URL` points
  the console's website links at the product site. Off by default; existing
  deployments are unchanged.
- `templates/quickstart-nextjs`: `NEXT_PUBLIC_ADMIN_EXTRA_LINKS` optionally
  adds external product links in a separate sidebar group in the admin console
  (desktop sidebar and mobile drawer). Accepts a JSON array of
  `{label_en, label_zh, href, icon?}` entries; `href` only allows `https://`,
  local `http://localhost` / `http://127.0.0.1`, or `/...` paths resolved
  against `NEXT_PUBLIC_WEBSITE_URL`, and `icon` is restricted to built-in
  `InterfaceIcon` names (default `arrow`). Empty by default; existing
  deployments are unchanged.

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
