import type { AccountSubscription, SubscriptionAction, SubscriptionState } from "../../lib/billing-state";

/** The actions the backend offers in each state (billing-states contract, #94). */
export const STATE_ACTIONS: Record<SubscriptionState, SubscriptionAction[]> = {
  free: ["subscribe"],
  trialing: ["start_paid_now", "change_plan", "cancel"],
  trial_canceled: ["resume", "start_paid_now"],
  active: ["change_plan", "cancel", "manage_payment_method"],
  active_canceled: ["resume", "manage_payment_method"],
  past_due: ["update_payment_and_pay", "cancel_now"],
};

/** An account subscription in `state` on Starter monthly, as GET /usage and /account/membership give it. */
export function accountSubscription(state: SubscriptionState, overrides: Partial<AccountSubscription> = {}): AccountSubscription {
  const subscribed = state !== "free";
  const trial = state === "trialing" || state === "trial_canceled";
  return {
    state,
    plan: subscribed ? "starter" : null,
    entitled_plan: state === "free" || state === "past_due" ? "free" : "starter",
    interval: subscribed ? "monthly" : null,
    trial_end: trial ? "2026-12-23T08:16:00Z" : null,
    period_end: subscribed ? (trial ? "2026-12-23T08:16:00Z" : "2027-01-20T08:19:00Z") : null,
    overdue_since: state === "past_due" ? "2026-12-20T08:19:00Z" : null,
    auto_cancel_at: state === "past_due" ? "2027-01-03T08:19:00Z" : null,
    has_subscribed: subscribed,
    first_payment_failed: false,
    pending_payment: null,
    actions: STATE_ACTIONS[state],
    ...overrides,
  };
}
