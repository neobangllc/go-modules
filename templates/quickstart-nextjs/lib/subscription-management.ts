import type { SubscriptionPreview, SubscriptionView } from "./api";
import { hasOngoingRecurringSubscription } from "./billing-state";
import { canConfirmSubscriptionChange, canKeepCurrentPlan, subscriptionChangeBlocker, type SubscriptionSelection } from "./subscription-change";

export function isScheduledSelection(selection: SubscriptionSelection, subscription: SubscriptionView): boolean {
  return subscriptionChangeBlocker(subscription) === "scheduled"
    && subscription.scheduled_change?.plan === selection.plan
    && subscription.scheduled_change.billing_cycle === selection.interval;
}

function subscriptionIdentity(subscription: SubscriptionView, includeSchedule = true): string {
  const schedule = subscription.scheduled_change;
  return JSON.stringify([subscription.plan, subscription.status, subscription.billing_cycle, subscription.current_period_end,
    Boolean(subscription.cancel_at_period_end), subscription.effective_cancel_at,
    includeSchedule && schedule ? [schedule.plan, schedule.billing_cycle, schedule.effective_at] : null]);
}

function priceIdentity(preview: SubscriptionPreview): string {
  return JSON.stringify([preview.target_plan, preview.target_interval, preview.currency.toLowerCase(), preview.amount_due_now, preview.unused_credit_amount,
    preview.change_mode, preview.immediate_charge, preview.effective_at_period_end, preview.current_period_end]);
}

function sameReviewedPrice(reviewed: SubscriptionPreview, fresh: SubscriptionPreview): boolean {
  if (priceIdentity(reviewed) !== priceIdentity(fresh)) return false;
  if (reviewed.next_billing_at === fresh.next_billing_at) return true;
  // A cycle reset starts at confirmation time. Stripe's second preview moves
  // the anniversary by the time spent reviewing; this is not a new price.
  // Keep a short bound, require both dates, and never tolerate money changes.
  if (reviewed.change_mode !== "immediate_reset_cycle" || !reviewed.next_billing_at || !fresh.next_billing_at) return false;
  const elapsed = Date.parse(fresh.next_billing_at) - Date.parse(reviewed.next_billing_at);
  return Number.isFinite(elapsed) && elapsed >= 0 && elapsed <= 5 * 60_000;
}

/** One reviewed confirmation may replace its known schedule; changed billing details need a new review. */
export async function confirmPlanSelection<T>(reviewed: {
  selection: SubscriptionSelection;
  subscription: SubscriptionView;
  preview: SubscriptionPreview;
}, deps: ScheduleDependencies & {
  preview: () => Promise<SubscriptionPreview>;
  submit: () => Promise<T>;
}): Promise<{ state: "submitted"; result: T } | { state: "review"; subscription: SubscriptionView } | null> {
  let latest = await deps.load();
  if (!deps.current()) return null;
  const needsReview = () => ({ state: "review" as const, subscription: latest });
  if (subscriptionIdentity(latest) !== subscriptionIdentity(reviewed.subscription)
    || latest.pending_payment || isScheduledSelection(reviewed.selection, latest)) return needsReview();
  const eligible = (subscription: SubscriptionView) => canConfirmSubscriptionChange({
    selection: reviewed.selection, subscription, preview: reviewed.preview, ready: true, busy: false
  });
  if (!eligible({ ...latest, scheduled_change: null })) return needsReview();
  if (latest.scheduled_change) {
    await deps.removeSchedule();
    if (!deps.current()) return null;
    latest = await deps.load();
    if (!deps.current()) return null;
    if (subscriptionIdentity(latest, false) !== subscriptionIdentity(reviewed.subscription, false)) return needsReview();
  }
  if (!eligible(latest)) return needsReview();
  const freshPrice = await deps.preview();
  if (!deps.current()) return null;
  if (!canConfirmSubscriptionChange({ selection: reviewed.selection, subscription: latest, preview: freshPrice, ready: true, busy: false })
    || !sameReviewedPrice(reviewed.preview, freshPrice)) return needsReview();
  const result = await deps.submit();
  return deps.current() ? { state: "submitted", result } : null;
}

const UNPAID_STATUSES = new Set(["past_due", "unpaid", "payment_failed"]);

/** An unpaid (past due) subscription has no paid period to keep: cancelling ends it now. */
export function isUnpaidSubscription(subscription: Pick<SubscriptionView, "status"> | null | undefined): boolean {
  return Boolean(subscription && UNPAID_STATUSES.has(subscription.status.trim().toLowerCase()));
}

/**
 * "cancel" stops renewal at the period (or trial) end; "cancel_now" ends an
 * unpaid subscription immediately and voids its unpaid invoice; "renew"
 * clears a pending cancellation. The status keeps the provider value
 * (trialing, active, ...): a pending cancellation is only the
 * cancel_at_period_end / effective_cancel_at fields ("canceling" is legacy).
 */
export function subscriptionRenewalAction(subscription: SubscriptionView | null): "cancel" | "cancel_now" | "renew" | null {
  if (!subscription || !hasOngoingRecurringSubscription(subscription)) return null;
  if (isUnpaidSubscription(subscription)) return "cancel_now";
  return subscription.cancel_at_period_end || subscription.effective_cancel_at || subscription.status.trim().toLowerCase() === "canceling" ? "renew" : "cancel";
}

type ScheduleDependencies = {
  load: () => Promise<SubscriptionView>;
  removeSchedule: () => Promise<unknown>;
  current: () => boolean;
};

/** Keeping the current plan only removes the reviewed future change; it never purchases a plan. */
export async function keepCurrentSubscription(reviewed: SubscriptionView, deps: ScheduleDependencies): Promise<{ state: "kept" | "review"; subscription: SubscriptionView } | null> {
  let latest = await deps.load();
  if (!deps.current()) return null;
  const unchanged = () => subscriptionIdentity(latest, false) === subscriptionIdentity(reviewed, false)
    && subscriptionChangeBlocker({ ...latest, scheduled_change: null }) === null;
  const outcome = (state: "kept" | "review") => ({ state, subscription: latest });
  if (!canKeepCurrentPlan(reviewed) || !unchanged()) return outcome("review");
  // An exact retry may follow a lost response after the schedule was removed.
  if (!latest.scheduled_change) return outcome("kept");
  if (subscriptionIdentity(latest) !== subscriptionIdentity(reviewed)) return outcome("review");
  await deps.removeSchedule();
  if (!deps.current()) return null;
  latest = await deps.load();
  if (!deps.current()) return null;
  return outcome(unchanged() && !latest.scheduled_change ? "kept" : "review");
}

/** Removing a future change is explicit and never submits a replacement plan. */
export async function removeScheduledChangeForSelection(deps: ScheduleDependencies): Promise<SubscriptionView | null> {
  const latest = await deps.load();
  if (!deps.current()) return null;
  if (!latest.scheduled_change || latest.pending_payment) return latest;
  await deps.removeSchedule();
  if (!deps.current()) return null;
  const refreshed = await deps.load();
  return deps.current() ? refreshed : null;
}

type CancellationResult = {
  state: "canceled" | "ended" | "blocked" | "unconfirmed";
  subscription: SubscriptionView;
};

/** Stop renewal only after explicit confirmation, clearing a conflicting future plan first. */
export async function cancelRenewalForSubscription(deps: ScheduleDependencies & { cancel: () => Promise<unknown> }): Promise<CancellationResult | null> {
  let latest = await deps.load();
  if (!deps.current()) return null;
  if (subscriptionRenewalAction(latest) === "renew") return { state: "canceled", subscription: latest };
  if (!subscriptionRenewalAction(latest)) return { state: "ended", subscription: latest };
  if (subscriptionRenewalAction(latest) === "cancel_now") {
    // The server ends an unpaid subscription at once (and voids its unpaid
    // invoice); a pending change or schedule goes with it.
    await deps.cancel();
    if (!deps.current()) return null;
    latest = await deps.load();
    if (!deps.current()) return null;
    return { state: subscriptionRenewalAction(latest) ? "unconfirmed" : "ended", subscription: latest };
  }
  // A pending payment alone does not block: the server voids its invoice
  // first and answers 409 subscription_change_pending if it was paid meanwhile.
  if (latest.pending_payment && latest.scheduled_change) return { state: "blocked", subscription: latest };
  if (latest.scheduled_change) {
    await deps.removeSchedule();
    if (!deps.current()) return null;
    latest = await deps.load();
    if (!deps.current()) return null;
    if (latest.pending_payment || latest.scheduled_change) return { state: "blocked", subscription: latest };
    if (subscriptionRenewalAction(latest) === "renew") return { state: "canceled", subscription: latest };
    if (!subscriptionRenewalAction(latest)) return { state: "ended", subscription: latest };
  }
  await deps.cancel();
  if (!deps.current()) return null;
  latest = await deps.load();
  if (!deps.current()) return null;
  return { state: subscriptionRenewalAction(latest) === "renew" ? "canceled" : !subscriptionRenewalAction(latest) ? "ended" : "unconfirmed", subscription: latest };
}
