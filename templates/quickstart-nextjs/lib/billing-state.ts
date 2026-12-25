import type { SubscriptionView } from "./api";

/**
 * The account's subscription as the backend works it out (GET /usage and GET
 * /account/membership `subscription`). It is the only source for what the
 * pages say about the plan and which billing actions they offer: Stripe's own
 * status (GET /stripe/subscription) is never read for that.
 */
export type SubscriptionState = "free" | "trialing" | "trial_canceled" | "active" | "active_canceled" | "past_due";

export type SubscriptionAction =
  | "start_paid_now"
  | "change_plan"
  | "cancel"
  | "resume"
  | "manage_payment_method"
  | "update_payment_and_pay"
  | "cancel_now"
  | "complete_payment"
  | "subscribe";

/** A plan change or "start paid plan now" whose payment has not gone through: the change has not happened yet. */
export type PendingSubscriptionPayment = {
  reason: "end_trial" | "change_plan";
  expires_at: string | null;
  /** Minor currency units. */
  amount: number;
  currency: string;
};

export type AccountSubscription = {
  state: SubscriptionState;
  /** The plan subscribed to (still the plan while past_due); null without a subscription. */
  plan: string | null;
  /** The plan the account has now. */
  entitled_plan: string;
  interval: "monthly" | "yearly" | null;
  trial_end: string | null;
  /** End of the current period (active_canceled: the last day of access). */
  period_end: string | null;
  overdue_since: string | null;
  /** past_due: about when Stripe's last retry happens and the subscription ends; null when not known. */
  auto_cancel_at: string | null;
  has_subscribed: boolean;
  /** past_due on the first charge after a trial: not a renewal. */
  first_payment_failed: boolean;
  pending_payment: PendingSubscriptionPayment | null;
  /** Where the unpaid invoice is paid (Stripe's invoice page), when the backend gives it. */
  pay_url?: string | null;
  actions: SubscriptionAction[];
};

/** While a payment is pending, only finishing it, changing the card or canceling (which voids the pending invoice) is offered. */
const PENDING_ACTIONS: SubscriptionAction[] = ["complete_payment", "cancel", "manage_payment_method"];

/** The actions the backend offers, as the pages may show them. */
export function subscriptionActions(subscription: AccountSubscription | null | undefined): SubscriptionAction[] {
  if (!subscription) return [];
  const actions = Array.isArray(subscription.actions) ? subscription.actions : [];
  return subscription.pending_payment ? actions.filter((action) => PENDING_ACTIONS.includes(action)) : actions;
}

export function canSubscription(subscription: AccountSubscription | null | undefined, action: SubscriptionAction): boolean {
  return subscriptionActions(subscription).includes(action);
}

/** A subscription that has not ended and is paid up (a trial counts): it can be changed rather than bought again. */
export function isOngoingSubscription(subscription: AccountSubscription | null | undefined): boolean {
  return ["trialing", "trial_canceled", "active", "active_canceled"].includes(subscription?.state || "");
}

export function isTrialSubscription(subscription: AccountSubscription | null | undefined): boolean {
  return subscription?.state === "trialing" || subscription?.state === "trial_canceled";
}

/** Set to end at the end of its trial or period. */
export function isCanceledSubscription(subscription: AccountSubscription | null | undefined): boolean {
  return subscription?.state === "trial_canceled" || subscription?.state === "active_canceled";
}

/** The date the state's line is about: the trial's end in a trial, otherwise the period's end. */
export function subscriptionDate(subscription: AccountSubscription | null | undefined): string | null {
  if (!subscription) return null;
  if (isTrialSubscription(subscription)) return subscription.trial_end || subscription.period_end;
  if (subscription.state === "active" || subscription.state === "active_canceled") return subscription.period_end;
  if (subscription.state === "past_due") return subscription.auto_cancel_at;
  return null;
}

/** What needs paying: "overdue" (past_due) or "pending" (a change or "start paid plan now" not yet paid). */
export type PaymentAttention = "overdue" | "pending" | null;

export function paymentAttention(subscription: AccountSubscription | null | undefined): PaymentAttention {
  if (!subscription) return null;
  if (subscription.state === "past_due") return "overdue";
  if (subscription.pending_payment) return "pending";
  return null;
}

/**
 * Whether the page may point at unpaid invoices (the payment history's "some invoices are unpaid" note
 * and its pay link). Not once the subscription has ended (state free): its unpaid invoices are voided
 * and paying one would bring nothing back. Unknown state (still loading): not yet.
 */
export function asksForUnpaidInvoices(subscription: AccountSubscription | null | undefined): boolean {
  return Boolean(subscription && subscription.state !== "free");
}

/** The plan to name in "payment did not go through" lines: the subscribed plan. */
export function subscribedPlan(subscription: AccountSubscription | null | undefined): string {
  const plan = (subscription?.plan || "").trim().toLowerCase();
  return plan && plan !== "free" ? plan : "";
}

export const CHECKOUT_REFRESH_DELAYS_MS = [0, 1000, 2000, 4000, 8000] as const;

export type CheckoutReturnStatus = "success" | "cancelled" | null;

export function checkoutReturnStatus(search: string): CheckoutReturnStatus {
  const value = new URLSearchParams(search).get("checkout")?.trim().toLowerCase();
  return value === "success" || value === "cancelled" ? value : null;
}

/**
 * Whether GET /stripe/subscription describes a subscription Stripe still runs
 * (it may be overdue). Only for the plan-change and cancellation steps, which
 * check Stripe's details again before they submit; what the pages show and
 * offer follows AccountSubscription.
 */
const ENDED_SUBSCRIPTION_STATUSES = new Set([
  "canceled",
  "inactive",
  "expired",
  "ended",
  "incomplete_expired"
]);

export function hasOngoingRecurringSubscription(
  subscription: Pick<SubscriptionView, "plan" | "status"> | null | undefined
): boolean {
  if (!subscription) return false;

  const plan = subscription.plan.trim().toLowerCase();
  if (!plan || plan === "free" || plan === "lifetime") return false;

  const status = subscription.status.trim().toLowerCase();
  return !ENDED_SUBSCRIPTION_STATUSES.has(status);
}

/** What the plan button does: buy a plan, change the subscription, nothing to buy (lifetime), or not known yet. */
export function subscriptionUpgradeAction(
  subscription: AccountSubscription | null | undefined
): "pricing" | "change" | "lifetime" | "loading" | null {
  if (!subscription) return "loading";
  if ((subscription.entitled_plan || "").trim().toLowerCase() === "lifetime") return "lifetime";
  if (canSubscription(subscription, "change_plan")) return "change";
  if (canSubscription(subscription, "subscribe")) return "pricing";
  return null;
}

export function parseCreditsQuantity(value: string): number | null {
  const normalized = value.trim();
  if (!/^\d+$/.test(normalized)) return null;

  const quantity = Number(normalized);
  return Number.isSafeInteger(quantity) && quantity >= 1 && quantity <= 100
    ? quantity
    : null;
}

export function stripeInvoiceURL(value?:string):string|null {
 if(!value)return null;
 try {const url=new URL(value);return url.protocol==="https:" && url.hostname==="invoice.stripe.com" && !url.username && !url.password?url.toString():null;}catch{return null;}
}
