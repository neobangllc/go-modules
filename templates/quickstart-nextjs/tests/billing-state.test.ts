import assert from "node:assert/strict";
import { test } from "node:test";
import {
  CHECKOUT_REFRESH_DELAYS_MS,
  asksForUnpaidInvoices,
  canSubscription,
  checkoutReturnStatus,
  hasOngoingRecurringSubscription,
  isCanceledSubscription,
  isOngoingSubscription,
  isTrialSubscription,
  parseCreditsQuantity,
  paymentAttention,
  stripeInvoiceURL,
  subscribedPlan,
  subscriptionActions,
  subscriptionDate,
  subscriptionUpgradeAction,
} from "../lib/billing-state";
import { accountSubscription } from "./fixtures/subscription";

test("the plan button follows the actions the backend offers", () => {
  assert.equal(subscriptionUpgradeAction(accountSubscription("free")), "pricing");
  assert.equal(subscriptionUpgradeAction(accountSubscription("free", { has_subscribed: true })), "pricing");
  for (const state of ["trialing", "active"] as const) assert.equal(subscriptionUpgradeAction(accountSubscription(state)), "change", state);
  // Overdue and canceled renewals change nothing until paid or resumed.
  for (const state of ["past_due", "trial_canceled", "active_canceled"] as const) assert.equal(subscriptionUpgradeAction(accountSubscription(state)), null, state);
});

test("lifetime disables upgrades; an unknown state waits", () => {
  assert.equal(subscriptionUpgradeAction(accountSubscription("free", { entitled_plan: " Lifetime " })), "lifetime");
  assert.equal(subscriptionUpgradeAction(null), "loading");
  assert.equal(subscriptionUpgradeAction(undefined), "loading");
});

test("a pending payment leaves only finishing it, changing the card or canceling", () => {
  const pending = accountSubscription("trialing", {
    pending_payment: { reason: "end_trial", expires_at: null, amount: 4900, currency: "usd" },
    actions: ["start_paid_now", "change_plan", "cancel", "complete_payment", "manage_payment_method"],
  });
  assert.deepEqual(subscriptionActions(pending), ["cancel", "complete_payment", "manage_payment_method"]);
  assert.equal(canSubscription(pending, "start_paid_now"), false);
  assert.equal(subscriptionUpgradeAction(pending), null);
  assert.equal(paymentAttention(pending), "pending");
  // Still a trial: the failed charge did not end it.
  assert.equal(isTrialSubscription(pending), true);
});

test("past_due asks for payment and is not an ongoing subscription", () => {
  const overdue = accountSubscription("past_due");
  assert.equal(paymentAttention(overdue), "overdue");
  assert.equal(isOngoingSubscription(overdue), false);
  assert.deepEqual(subscriptionActions(overdue), ["update_payment_and_pay", "cancel_now"]);
  assert.equal(subscribedPlan(overdue), "starter");
  assert.equal(subscriptionDate(overdue), "2027-01-03T08:19:00Z");
  assert.equal(subscriptionDate(accountSubscription("past_due", { auto_cancel_at: null })), null);
});

test("state helpers", () => {
  for (const state of ["trialing", "trial_canceled", "active", "active_canceled"] as const) assert.equal(isOngoingSubscription(accountSubscription(state)), true, state);
  assert.equal(isOngoingSubscription(accountSubscription("free")), false);
  assert.equal(isOngoingSubscription(null), false);
  assert.equal(isCanceledSubscription(accountSubscription("trial_canceled")), true);
  assert.equal(isCanceledSubscription(accountSubscription("active_canceled")), true);
  assert.equal(isCanceledSubscription(accountSubscription("active")), false);
  assert.equal(subscriptionDate(accountSubscription("trialing")), "2026-12-23T08:16:00Z");
  assert.equal(subscriptionDate(accountSubscription("active_canceled")), "2027-01-20T08:19:00Z");
  assert.equal(subscriptionDate(accountSubscription("free")), null);
  assert.equal(paymentAttention(accountSubscription("active")), null);
  assert.equal(paymentAttention(null), null);
  assert.deepEqual(subscriptionActions(accountSubscription("free", { actions: undefined as never })), []);
});

test("Stripe's subscription still counts as running for the change and cancel steps", () => {
  for (const status of ["trialing", "active", "past_due", "canceling", "incomplete", "payment_failed", ""]) {
    assert.equal(hasOngoingRecurringSubscription({ plan: "pro", status }), true, status || "empty status");
  }
  assert.equal(hasOngoingRecurringSubscription(null), false);
  assert.equal(hasOngoingRecurringSubscription({ plan: "free", status: "inactive" }), false);
  assert.equal(hasOngoingRecurringSubscription({ plan: "lifetime", status: "active" }), false);
  for (const status of ["canceled", "inactive", "expired", "ended", "incomplete_expired"]) {
    assert.equal(hasOngoingRecurringSubscription({ plan: "starter", status }), false, status);
  }
});

test("credits quantity accepts only whole numbers from 1 through 100", () => {
  assert.equal(parseCreditsQuantity("1"), 1);
  assert.equal(parseCreditsQuantity(" 100 "), 100);
  for (const value of ["", "0", "101", "1.5", "1e2", "-1", "not-a-number"]) {
    assert.equal(parseCreditsQuantity(value), null, value);
  }
});

test("checkout return parsing accepts only supported terminal values", () => {
  assert.equal(checkoutReturnStatus("?checkout=success"), "success");
  assert.equal(checkoutReturnStatus("?source=stripe&checkout=CANCELLED"), "cancelled");
  assert.equal(checkoutReturnStatus("?checkout=pending"), null);
  assert.equal(checkoutReturnStatus(""), null);
});

test("checkout refresh uses a bounded backoff window", () => {
  assert.deepEqual(CHECKOUT_REFRESH_DELAYS_MS, [0, 1000, 2000, 4000, 8000]);
  assert.ok(CHECKOUT_REFRESH_DELAYS_MS.length <= 5);
});

test("payment links accept only Stripe hosted invoices", () => {
  assert.equal(stripeInvoiceURL("https://invoice.stripe.com/i/test"), "https://invoice.stripe.com/i/test");
  assert.equal(stripeInvoiceURL("javascript:alert(1)"), null);
  assert.equal(stripeInvoiceURL("https://invoice.stripe.com.evil.test/test"), null);
  assert.equal(stripeInvoiceURL("https://user:pass@invoice.stripe.com/test"), null);
});

test("an ended subscription (state free) no longer points at unpaid invoices (#94 A)", () => {
  assert.equal(asksForUnpaidInvoices(accountSubscription("free", { has_subscribed: true })), false);
  assert.equal(asksForUnpaidInvoices(accountSubscription("free")), false);
  assert.equal(asksForUnpaidInvoices(null), false);
  for (const state of ["past_due", "active", "trialing", "active_canceled"] as const) assert.equal(asksForUnpaidInvoices(accountSubscription(state)), true, state);
});
