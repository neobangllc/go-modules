package membership

// The subscription state (go-modules #94): from the stored subscription row
// alone, which of six states the account is in and whether its plan is in
// force. Evaluate (the plan in force) and the subscription object of
// GET /account/membership both read StandingOf, so they cannot disagree.
//
// The row is the billing module's billing_subscriptions snapshot. Its status
// is Stripe's (trialing, active, past_due, ...); a pending cancellation is
// cancel_at_period_end / cancel_effective_at. Rows written before
// go-modules v0.4 may still say "canceling" for both kinds of cancelled
// subscription; trial_end tells them apart.
//
// There is no grace period: a failed payment (past_due) loses the plan at
// once, and paying restores it.

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
)

// SubscriptionState is what every page shows the subscription as.
type SubscriptionState string

const (
	// StateFree: never subscribed, or the subscription ended (cancelled,
	// expired, or Stripe gave up retrying and cancelled it).
	StateFree SubscriptionState = "free"
	// StateTrialing: in the free trial, which will turn paid at its end.
	StateTrialing SubscriptionState = "trialing"
	// StateTrialCanceled: in the free trial, set to end with it.
	StateTrialCanceled SubscriptionState = "trial_canceled"
	// StateActive: paid, renewing.
	StateActive SubscriptionState = "active"
	// StateActiveCanceled: paid, set to end with the paid period.
	StateActiveCanceled SubscriptionState = "active_canceled"
	// StatePastDue: a renewal or the first charge after the trial failed;
	// Stripe retries it. The plan is not in force.
	StatePastDue SubscriptionState = "past_due"
)

// Standing is a subscription row read at a moment.
type Standing struct {
	State SubscriptionState
	// Plan is the subscription's billing plan (starter, pro, premium,
	// lifetime) unless the state is StateFree.
	Plan string
	// Interval is monthly or yearly unless the state is StateFree.
	Interval string
	// TrialEnd is when the trial ends, in StateTrialing and StateTrialCanceled.
	TrialEnd *time.Time
	// PeriodEnd is the end of the period: the trial's in a trial, the paid
	// one when active, the unpaid one when past due.
	PeriodEnd *time.Time
	// Entitled says the plan is in force now, until Until (nil for
	// lifetime): the earlier of the period end and the cancellation.
	Entitled bool
	Until    *time.Time
	// Expired: the status would give the plan, but its period is over or
	// not stored yet (Until is then nil). The state is then StateFree.
	Expired bool
	// HasSubscribed: the user has (or had) a subscription that started, as
	// opposed to a checkout that never completed.
	HasSubscribed bool
	// PendingPayment is a change waiting for its payment (ending the trial
	// early, an upgrade), as the stored snapshot has it. The state is the
	// one before the change.
	PendingPayment *domain.PendingPayment
}

// InTrial reports a subscription in its free trial (set to cancel or not).
func (s Standing) InTrial() bool { return s.State == StateTrialing || s.State == StateTrialCanceled }

// paidSubscriptionPlans are the billing plans a subscription sells.
var paidSubscriptionPlans = map[string]bool{"starter": true, "pro": true, "premium": true}

// StandingOf reads row at now. A nil row is a user who never subscribed.
func StandingOf(row *domain.BillingSubscription, now time.Time) Standing {
	if row == nil {
		return Standing{State: StateFree}
	}
	status := domain.SubscriptionStatus(strings.TrimSpace(row.Status))
	plan := strings.ToLower(strings.TrimSpace(row.Plan))
	out := Standing{State: StateFree, HasSubscribed: started(status)}

	if plan == string(domain.PlanLifetime) {
		if status == domain.StatusActive {
			out.State, out.Plan, out.Entitled, out.HasSubscribed = StateActive, plan, true, true
		}
		return out
	}
	if !paidSubscriptionPlans[plan] {
		return out
	}
	canceled := row.CancelAtPeriodEnd || row.CancelEffectiveAt != nil
	var state SubscriptionState
	switch status {
	case domain.StatusTrialing:
		state = pick(canceled, StateTrialCanceled, StateTrialing)
	case domain.StatusActive:
		state = pick(canceled, StateActiveCanceled, StateActive)
	case domain.StatusCanceling:
		// Legacy: go-modules folded a cancelled trial and a cancelled paid
		// subscription into one status.
		state = StateActiveCanceled
		if row.TrialEnd != nil && row.TrialEnd.After(now) {
			state = StateTrialCanceled
		}
	case domain.StatusPastDue, domain.StatusPaymentFailed:
		state = StatePastDue
	default:
		return out
	}

	out.Plan, out.Interval, out.PeriodEnd = plan, strings.TrimSpace(row.BillingInterval), row.PeriodEnd
	if state == StatePastDue {
		out.State = StatePastDue
		out.PendingPayment = pendingPayment(row, now)
		return out
	}
	end := row.PeriodEnd
	if row.CancelEffectiveAt != nil && (end == nil || row.CancelEffectiveAt.Before(*end)) {
		end = row.CancelEffectiveAt
	}
	out.Until = end
	if end == nil || !now.Before(*end) {
		// The period is over (a webhook not received yet) or not stored
		// yet: nothing is in force.
		out.Expired, out.Plan, out.Interval, out.PeriodEnd = true, "", "", nil
		return out
	}
	out.State, out.Entitled = state, true
	if out.InTrial() {
		out.TrialEnd = row.TrialEnd
		if out.TrialEnd == nil {
			out.TrialEnd = row.PeriodEnd
		}
	}
	out.PendingPayment = pendingPayment(row, now)
	return out
}

func pick(canceled bool, ifCanceled, otherwise SubscriptionState) SubscriptionState {
	if canceled {
		return ifCanceled
	}
	return otherwise
}

// started reports a status reached only by a subscription that started (a
// trial or a payment), not by a checkout that was never completed.
func started(status domain.SubscriptionStatus) bool {
	switch status {
	case domain.StatusTrialing, domain.StatusActive, domain.StatusCanceling, domain.StatusPastDue,
		domain.StatusPaymentFailed, domain.StatusCanceled:
		return true
	}
	return false
}

// pendingPayment is the stored snapshot's pending payment, if any and not
// expired (Stripe drops an unpaid pending update after about 23 hours).
func pendingPayment(row *domain.BillingSubscription, now time.Time) *domain.PendingPayment {
	if len(row.RawSnapshotJSON) == 0 {
		return nil
	}
	var raw struct{ PendingPayment *domain.PendingPayment }
	if json.Unmarshal(row.RawSnapshotJSON, &raw) != nil || raw.PendingPayment == nil {
		return nil
	}
	if at := raw.PendingPayment.ExpiresAt; at != nil && !now.Before(*at) {
		return nil
	}
	return raw.PendingPayment
}
