package membership

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
)

func TestStandingOf(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	day := 24 * time.Hour
	row := func(status, plan string, mut ...func(*domain.BillingSubscription)) *domain.BillingSubscription {
		r := &domain.BillingSubscription{Status: status, Plan: plan, BillingInterval: "monthly", PeriodEnd: at(20 * day)}
		for _, m := range mut {
			m(r)
		}
		return r
	}
	canceled := func(r *domain.BillingSubscription) { r.CancelAtPeriodEnd, r.CancelEffectiveAt = true, r.PeriodEnd }
	trial := func(r *domain.BillingSubscription) { r.PeriodEnd, r.TrialEnd = at(2*day), at(2*day) }

	cases := []struct {
		name       string
		row        *domain.BillingSubscription
		state      SubscriptionState
		entitled   bool
		subscribed bool
		expired    bool
		trialEnd   bool
	}{
		{"never subscribed", nil, StateFree, false, false, false, false},
		{"trialing", row("trialing", "starter", trial), StateTrialing, true, true, false, true},
		{"trial set to cancel", row("trialing", "starter", trial, canceled), StateTrialCanceled, true, true, false, true},
		{"legacy canceling in trial", row("canceling", "starter", trial, canceled), StateTrialCanceled, true, true, false, true},
		{"legacy canceling paid", row("canceling", "pro", canceled), StateActiveCanceled, true, true, false, false},
		{"active", row("active", "pro"), StateActive, true, true, false, false},
		{"active set to cancel", row("active", "pro", canceled), StateActiveCanceled, true, true, false, false},
		{"cancel_at without the period-end flag", row("active", "pro", func(r *domain.BillingSubscription) { r.CancelEffectiveAt = at(3 * day) }), StateActiveCanceled, true, true, false, false},
		{"past due", row("past_due", "starter"), StatePastDue, false, true, false, false},
		{"past due set to cancel", row("past_due", "starter", canceled), StatePastDue, false, true, false, false},
		{"unpaid", row("payment_failed", "starter"), StatePastDue, false, true, false, false},
		{"ended", row("canceled", "starter"), StateFree, false, true, false, false},
		{"checkout never completed", row("incomplete", "starter"), StateFree, false, false, false, false},
		{"checkout expired", row("incomplete_expired", "starter"), StateFree, false, false, false, false},
		{"period over, no webhook yet", row("active", "pro", func(r *domain.BillingSubscription) { r.PeriodEnd = at(-time.Hour) }), StateFree, false, true, true, false},
		{"period not stored yet", row("active", "pro", func(r *domain.BillingSubscription) { r.PeriodEnd = nil }), StateFree, false, true, true, false},
		{"lifetime", row("active", "lifetime", func(r *domain.BillingSubscription) { r.PeriodEnd = nil }), StateActive, true, true, false, false},
		{"unknown plan", row("active", "gold"), StateFree, false, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StandingOf(tc.row, now)
			if got.State != tc.state || got.Entitled != tc.entitled || got.HasSubscribed != tc.subscribed || got.Expired != tc.expired {
				t.Fatalf("got state %s entitled %v subscribed %v expired %v, want %s %v %v %v",
					got.State, got.Entitled, got.HasSubscribed, got.Expired, tc.state, tc.entitled, tc.subscribed, tc.expired)
			}
			if (got.TrialEnd != nil) != tc.trialEnd || got.InTrial() != tc.trialEnd {
				t.Fatalf("trial end %v in trial %v, want %v", got.TrialEnd, got.InTrial(), tc.trialEnd)
			}
			if got.State == StateFree && (got.Plan != "" || got.Interval != "") {
				t.Fatalf("free with plan %q interval %q", got.Plan, got.Interval)
			}
		})
	}

	// Access to a cancelled subscription ends at the earlier of the period
	// end and the cancellation.
	early := StandingOf(row("active", "pro", func(r *domain.BillingSubscription) { r.CancelEffectiveAt = at(3 * day) }), now)
	if early.Until == nil || !early.Until.Equal(*at(3 * day)) {
		t.Fatalf("until = %v, want the cancellation", early.Until)
	}
	// Past due keeps the plan and the unpaid period, gives nothing.
	pd := StandingOf(row("past_due", "starter"), now)
	if pd.Plan != "starter" || pd.PeriodEnd == nil || pd.Until != nil {
		t.Fatalf("past due = %+v", pd)
	}
	// Period not stored yet: no Until (plans.AwaitingPeriod reads that).
	if s := StandingOf(row("active", "pro", func(r *domain.BillingSubscription) { r.PeriodEnd = nil }), now); s.Until != nil {
		t.Fatalf("until = %v, want nil", s.Until)
	}
}

func TestStandingOfPendingPayment(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	end := now.Add(48 * time.Hour)
	raw := func(p *domain.PendingPayment) []byte {
		b, _ := json.Marshal(domain.SubscriptionSnapshot{PendingPayment: p})
		return b
	}
	soon, past := now.Add(20*time.Hour), now.Add(-time.Hour)
	base := domain.BillingSubscription{Status: "trialing", Plan: "starter", PeriodEnd: &end, TrialEnd: &end}

	r := base
	r.RawSnapshotJSON = raw(&domain.PendingPayment{ExpiresAt: &soon, AmountDue: 4900, Currency: "usd"})
	got := StandingOf(&r, now)
	if got.State != StateTrialing || !got.Entitled || got.PendingPayment == nil || got.PendingPayment.AmountDue != 4900 {
		t.Fatalf("pending trial end = %+v", got)
	}
	r.RawSnapshotJSON = raw(&domain.PendingPayment{ExpiresAt: &past})
	if got := StandingOf(&r, now); got.PendingPayment != nil {
		t.Fatalf("expired pending payment kept: %+v", got.PendingPayment)
	}
	r.RawSnapshotJSON = raw(nil)
	if got := StandingOf(&r, now); got.PendingPayment != nil {
		t.Fatalf("pending payment without one: %+v", got.PendingPayment)
	}
}
