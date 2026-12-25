# Changelog — billing

All notable changes to this module are documented here. Format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions
follow [SemVer](https://semver.org/) within the rules described in the
top-level [VERSIONING.md](../../VERSIONING.md).

## [Unreleased]

### Changed

- **`SubscriptionService.Cancel` cancels a subscription with a pending
  payment instead of refusing it.** A change waiting for its payment
  (`PendingPayment`: ending the trial early, or an upgrade whose charge
  failed) used to return `ErrPendingSubscriptionChange`. Now, when the
  provider implements the new `port.SingleInvoiceVoider` (Stripe does), that
  change's open invoice (the subscription's latest invoice) is voided first,
  and no other invoice is touched. Stripe then drops the pending update
  (verified in the Stripe sandbox, 2026-12-25). The subscription is read again
  and canceled with the requested mode. Nothing is canceled, and
  `ErrPendingSubscriptionChange` is returned (HTTP 409, reason
  `subscription_change_pending`, so the client reloads), when that read shows
  any of these:
  - the invoice was paid in the meantime (status, price, period start or
    trial end changed);
  - the payment is still pending;
  - a schedule appeared.

  A failed void or read returns that failure and cancels nothing. Providers
  without `SingleInvoiceVoider` keep the old refusal, and a scheduled change
  still blocks cancellation.
- **`Cancel` stores the subscription right after canceling.** When a
  `SubscriptionRepository` is attached (`WithSubscriptions`), the
  subscription is read back from the provider and stored with
  `UpsertSnapshot` (event id `cancel:<subscription id>`), so hosts that read
  or cache the stored row see `cancel_at_period_end` before the webhook
  arrives. A failed store returns an error (repeating the cancel is safe); a
  failed read-back only logs a warning and stores nothing.
- **`SubscriptionService.Reactivate` returns `ErrPendingSubscriptionChange`
  while a payment is pending**, instead of renewing a subscription whose
  change is still unpaid. After a successful resume it also reads the
  subscription back and stores it (event id `reactivate:<subscription id>`),
  so a cancellation stored by `Cancel` is never left behind when the resume
  webhook carries an older timestamp. No storage changes.

### Added

- `port.SingleInvoiceVoider` (`VoidInvoice(ctx, invoiceID) (voided bool, err error)`),
  implemented by the Stripe provider: voids one invoice, and an invoice
  already void or paid meanwhile reports `false` without an error.

### Fixed

- **Renewals and plan changes charge the card the customer switched to.**
  Stripe charges a subscription with the subscription's own card
  (`default_payment_method`) before the customer's default card. Paying an
  invoice on the hosted invoice page, or changing the card in the customer
  portal, only changed the customer's card, so later charges kept using the
  old one while the billing page showed the new one.
  - Subscriptions now get `payment_settings.save_default_payment_method=on_subscription`,
    so the card that pays any of their invoices becomes the subscription's
    card. It is set on `customer.subscription.created` (every new
    subscription, Checkout ones included; skipped when the payload already
    shows it on) and `invoice.payment_failed` webhooks (best effort: a
    provider error is logged and the event still completes),
    and before `EndTrialNow` and `ChangeSubscription` charge (in a request of
    its own; Stripe rejects it together with `pending_if_incomplete`).
    Existing subscriptions get it at their next such event; no backfill.
  - A `customer.updated` webhook that changes
    `invoice_settings.default_payment_method` copies the customer's current
    default card onto each of its subscriptions that has not ended. A failure
    leaves the event unprocessed for the provider's retry.
  - Both webhook syncs only touch subscriptions whose price is one of the
    configured plan prices, so other products sharing the Stripe account are
    left alone. **Hosts must add
    `customer.updated` to the Stripe webhook endpoint's events.**
  - `GET /stripe/subscription` `payment_method` now shows the card the next
    charge uses: the subscription's card (`default_payment_method`, then
    `default_source`), then the customer's (`invoice_settings.default_payment_method`,
    then `default_source`). The response shape is unchanged.
- **Voiding unpaid invoices is idempotent.** An immediate cancellation of an
  overdue subscription and the `customer.subscription.deleted` webhook it
  triggers both void the same invoices; whichever came second got Stripe's
  "This invoice isn't open" and failed (the cancel request returned 500, the
  webhook waited for a retry). When Stripe rejects a void, the invoice is read
  again and an invoice that is already void (or paid) counts as done.
- `CancelSubscriptionNow` no longer fails once Stripe has canceled the
  subscription: a void failure is logged at ERROR and left to the
  `customer.subscription.deleted` webhook, which is retried until it succeeds.
  The cancellation is stored and `SubscriptionCanceled` is published as usual.
- Uncollectible invoices of the subscription are voided too (both on immediate
  cancellation and in the webhook), so they can no longer be paid through
  their payment link. Draft invoices are left alone: Stripe turns their
  `auto_advance` off when the subscription is canceled, so they are never
  finalized or charged (verified in the Stripe sandbox).

### Added

- Optional `port.PaymentMethodSyncer` (`EnsureSubscriptionSavesPaymentMethod`,
  `SyncCustomerDefaultPaymentMethod`), implemented by `adapter/stripe.Provider`.
- `port.WebhookParseResult.SavePaymentMethodSubscriptionID` and
  `DefaultPaymentMethodChangedCustomerID`.
- `domain.SubscriptionSnapshot.PaymentMethod`: the card set on the
  subscription, filled by `adapter/stripe.Provider.GetSubscription`.

### Changed

- A `customer.subscription.deleted` webhook (for example Stripe cancelling a
  subscription after its last failed retry) now voids the subscription's open
  invoices, through the new optional `port.InvoiceVoider`
  (`adapter/stripe.Provider.VoidOpenInvoices`). Stripe stops retrying such an
  invoice but leaves it payable; paying it would neither restore the
  subscription nor grant anything. A void failure leaves the event
  unprocessed so the provider's retry voids it.
- `PreviewEndTrial` and `PreviewSubscriptionChange` use Stripe's Create
  Preview Invoice API (`POST /v1/invoices/create_preview`) instead of the
  Upcoming Invoice API, which rejects subscriptions with
  `billing_mode=flexible`. Results are unchanged for classic subscriptions
  (compared in the Stripe sandbox).

### Changed

- **Stored status keeps the provider value.** A trialing or active subscription
  set to cancel now stays `trialing` / `active`; the cancellation is carried only
  by `cancel_at_period_end` / `cancel_effective_at`. Earlier versions folded both
  into `canceling`, which lost whether the subscription was still in its trial.
  `domain.StatusCanceling` is kept for rows not yet migrated. Readers that
  checked `status == "canceling"` must check the cancel fields instead.
- `SubscriptionService.EndTrial` / `Provider.EndTrialNow` use
  `payment_behavior=pending_if_incomplete` instead of `allow_incomplete`. When
  the first payment fails or needs authentication, the subscription stays
  trialing (same trial end, same pending cancellation) with a
  `PendingPayment`; it no longer turns `past_due`. Paying the invoice applies
  the change (verified in the Stripe sandbox). The idempotency key also covers
  the latest invoice, so a new attempt after a failed one is not a replay.
  A pending `cancel_at_period_end` is cleared as part of the pending update
  (only once paid); an explicit `cancel_at` is cleared in a separate update
  first, because Stripe rejects `cancel_at` with `pending_if_incomplete`.
- When that held payment is paid later, the `customer.subscription.updated`
  webhook (trialing → active with a previous `pending_update`) is published as
  `TrialConverted` instead of `SubscriptionUpdated`, like an immediate success.
- `SubscriptionService.Cancel` ends an unpaid (`past_due` / `payment_failed`)
  subscription immediately when the provider implements
  `port.ImmediateCanceler`: it cancels without proration or a final invoice,
  voids the subscription's open invoices, stores the canceled snapshot and
  publishes `SubscriptionCanceled`. The result's `Mode` is the new
  `domain.CancelImmediately` and `POST /stripe/subscription/cancel` answers
  `status: "canceled"`, `cancel_type: "immediately"`. Trialing and active
  subscriptions are still canceled at the period end.
- `repo.AutoMigrate` also runs `repo.MigrateSubscriptionStatus` (idempotent).

### Added

- `billing_subscriptions.trial_end` column (`domain.BillingSubscription.TrialEnd`),
  written from every snapshot.
- `repo.MigrateSubscriptionStatus`: fills `trial_end` from the stored raw
  snapshot and rewrites legacy `canceling` rows to `trialing` (trial not over)
  or `active`.
- `port.ImmediateCanceler`, implemented by `adapter/stripe.Provider.CancelSubscriptionNow`.
- `domain.SubscriptionSnapshot.OpenInvoice` (`domain.OpenInvoice`: id, hosted URL,
  amount, currency, billing reason, created, next retry) for an unpaid latest
  invoice; `GET /stripe/subscription` returns it as `open_invoice`, plus `trial_end`.
- Webhook snapshots carry `pending_update` as `PendingPayment` (expiry only), and
  `customer.subscription.pending_update_applied` / `pending_update_expired` are
  handled like `customer.subscription.updated`.
- `CancelResult.Snapshot`.

## [v0.3.2] — 2026-12-19

### Added

- Support ending an active free trial early and starting paid billing immediately:
  - `POST /api/v1/stripe/subscription/end-trial` and `POST /api/v1/stripe/subscription/end-trial/preview` routes, handlers (`Handler.EndTrial`, `Handler.PreviewEndTrial`), and `SubscriptionService.EndTrial` / `SubscriptionService.PreviewEndTrial` (plus `SubscriptionService.WithSubscriptions` wired in `billing.New`).
  - Optional `port.TrialEnder` capability implemented by `adapter/stripe.Provider` with `trial_end=now`, automatic pending-cancellation clearing (`cancel_at_period_end=false` / `cancel_at=""`), `latest_invoice` + `latest_invoice.payment_intent` expansion, deterministic `Idempotency-Key`, and explicit `paid` / `requires_action` / `payment_failed` classification with `hosted_invoice_url`.
  - `domain.ErrSubscriptionNotTrialing` (HTTP 400 with `reason: "subscription_not_trialing"`), `domain.EndTrialPaymentStatus`, `domain.EndTrialResult`, `domain.EndTrialPreview`, and additive `domain.SubscriptionSnapshot.TrialEnd` + `event.TrialConverted` invoice metadata (`InvoiceID`, `AmountPaid`, `Currency`).
- `domain.ErrAccountNotFound` for missing host accounts returned by `port.AccountLookup`.
- Optional `port.SubscriptionReader` capability for inspecting stored subscription snapshots during webhook reconciliation.
- `domain.InvoiceItem` fields `AmountPaid`, `AmountRemaining` (integer minor units), and `HostedInvoiceURL`, with explicit backward-compatible PascalCase JSON tags.

### Changed

- Reset the billing cycle immediately (`ChangeModeImmediateResetCycle`,
  `billing_cycle_anchor=now`) for same-interval tier upgrades (monthly → monthly
  and yearly → yearly), unifying all paid subscription upgrades. Unused time on
  the previous plan is credited against the new cycle invoice, while trial plan
  changes, downgrades, and yearly → monthly switches keep their existing behavior.
- Clamp negative upcoming-invoice `amount_due` previews to `0` (with
  `immediate_charge=false`) when unused-time proration credit exceeds the new
  invoice amount.

### Fixed

- Populate full subscription snapshots (including `PeriodStart`, `PeriodEnd`, and cancellation flags) on `checkout.session.completed`, defend `SubscriptionRepo.UpsertSnapshot` against incomplete snapshots overwriting existing period/cancel fields to NULL, and backfill missing `period_end` on stale out-of-order events without regressing status.
- Report billed amount (`AmountDue`/`Total` fallback to `AmountPaid`) instead of `$0` for unpaid invoices in Stripe `ListInvoices`, and bound Stripe invoice listing with `Limit=100` and a scan cap.
- Handle trialing subscription previews and changes safely under clock skew, missing top-level `current_period_end`, `period_end` mode overrides, terminal schedules, and direct `QueryService.PreviewSubscriptionChange` / `ScheduleSubscriptionChange` calls; reject `PlanLifetime` and ended subscriptions cleanly before calling Stripe.
- Map missing host accounts (`gorm.ErrRecordNotFound`, `sql.ErrNoRows`, or
  `domain.ErrAccountNotFound`) from `CustomerStore.LoadCustomer` and
  `UserResolver.Resolve` to `domain.ErrAccountNotFound`, and respond with
  HTTP 401 Unauthorized instead of HTTP 500 on authenticated billing endpoints.

## [v0.3.1] — 2026-11-30

### Fixed

- Preserve the remaining trial across subscription plan and billing interval
  changes, with no payment due until the original trial ends.

## [v0.3.0] — 2026-11-18

### Breaking

- `port.EventBus.Publish` and `eventbus.InProc.Publish` return `error`.
- `port.Provider` adds `FindCheckoutSession` and `GetCheckoutSession`.
- `repo.NewCustomerStore` and `repo.NewUserResolver` take a `port.AccountLookup`;
  `app.NewWebhookService` takes a `port.SubscriptionRepository`.
- `repo.SubscriptionRepo.UpsertSnapshot` takes the event time and ID and reports
  whether the snapshot was applied; older events no longer overwrite newer state.

### Fixed

- Subscription previews distinguish invoice collection from the next renewal
  date and expose unused-time credits in integer minor units when available.

- Verify Lifetime uses an active one-time Stripe price before opening Checkout.
  Invalid catalog prices return 503 with reason `billing_price_configuration`
  instead of an unexplained internal error; existing recurring access is untouched.

- Include the Checkout Session ID in paid credit events so hosts can deduplicate
  one purchase across return confirmation, webhook retries and async events.

- Qualify PostgreSQL subscription snapshot conflict columns so successful Stripe
  webhooks can persist subscription state without an ambiguous-column error.

### Added

- Additive `LifetimeSubscriptionRetirer` provider capability and
  `WebhookService.WithCustomers` wiring. Verified Lifetime payments stop the
  superseded recurring contract without refund/proration, preserving retryability
  before replacing its canonical entitlement.

- Optional `CreditsCheckoutReader` capability and Stripe implementation for
  authenticated payment-return confirmation. Checks settled payment, server-owned
  product metadata, configured price and actual line-item quantity without charging.

- Optional `CheckoutService.WithObserver` and read-only checkout result facts for
  host-owned checkout history. Observation does not verify payment or change
  checkout, subscription or entitlement decisions.

- Optional `CheckoutSessionExpirer` capability; Stripe can expire abandoned open
  checkouts before switching to a different offer, while preserving paid and
  concurrently completed checkout protection.

- Optional `ContextWebhookParser`, `EventRetriever`, and `ScheduledChangeCanceler`
  provider capabilities; authenticated event replay and bounded Stripe event feed.
- Scheduled plan and pending-payment snapshots, plus an authenticated scheduled
  change cancellation endpoint. Existing provider interfaces remain compatible.
- One-time Checkout invoice creation and subscription user metadata.

- `stripe.Config.HTTPClient`: replaces the global stripe-go backend client
  when set.

### Changed

- Allow a full-price Lifetime Checkout alongside a recurring subscription and
  safely replace that subscription's settled Checkout reservation. Unpaid
  completed sessions and existing Lifetime ownership remain protected.
- Apply higher-tier upgrades immediately even when switching from yearly to
  monthly billing; preview and confirmation use the same prorated/reset policy.

- Fix Stripe schedule creation's incompatible `from_subscription` / `end_behavior`
  parameters and mutually exclusive reactivation parameters. Release completed
  schedules before subsequent plan changes or cancellation.

- Support both legacy and modern Stripe invoice/subscription webhook shapes;
  retain failed-payment status when cancellation is also scheduled.
- Downgrades across billing intervals wait until period end. Pending changes
  block conflicting mutations with a stable HTTP 409 reason.

- Stripe API calls carry the caller's `context.Context`, so they join the
  request trace and honour cancellation.
- stripe-go's own diagnostics go through slog instead of stderr.

## [v0.2.0] — 2026-04

### Added

- HTTP `CreateCheckoutSession` accepts a `metadata` object on the
  request body. Caller fields are passed through to Stripe Session
  metadata after sanitisation (trim, drop empty pairs and reserved
  keys, cap at 20 entries). Enables Rewardful integration:
  `metadata.referral` is read by Rewardful from the Stripe Session.
- `domain.ReservedMetadataKeys` + `domain.IsReservedMetadataKey`
  centralise the system-owned metadata field names; the stripe
  provider asserts the set in its tests so adding a new system field
  without updating the reserved set fails CI.
- `adapter/stripe/provider_test.go`: full httpmock-backed coverage of
  `EnsureCustomer`, `CreateCheckout`, `CancelSubscription`,
  `ReactivateSubscription`, `GetSubscription`, `ListInvoices`,
  `GetDefaultPaymentMethod`. Coverage 39% → 76.1%.

### Changed

- `adapter/stripe.buildCheckoutMetadata` writes system fields **last**
  so caller metadata can never spoof `user_id` / `email` / `plan` etc.

## [v0.1.0] — 2025

### Added

- Initial release. Stripe-backed checkout (subscription + credits) +
  webhook idempotency + cancel/reactivate flows. DDD layout with
  pluggable `port.Provider` so non-Stripe back-ends can be added
  without touching app or http layers. Hosts integrate via
  `port.CustomerStore`, `port.UserResolver`, and event listeners.
