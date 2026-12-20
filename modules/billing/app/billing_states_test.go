package app

import (
	"context"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	"github.com/brizenchi/go-modules/modules/billing/port"
)

func pastDueCustomer() *mockCustomerStore {
	return newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_x",
		ProviderSubscriptionID: "sub_x",
		SubscriptionStatus:     domain.StatusPastDue,
	})
}

// An unpaid subscription has no paid period to keep: cancel ends it now,
// stores the canceled snapshot and publishes SubscriptionCanceled, whatever
// mode was requested and even with a pending change.
func TestCancel_PastDueCancelsImmediately(t *testing.T) {
	for _, status := range []domain.SubscriptionStatus{domain.StatusPastDue, domain.StatusPaymentFailed} {
		t.Run(string(status), func(t *testing.T) {
			prov := newMockProvider()
			prov.subSnapshot = &domain.SubscriptionSnapshot{
				ProviderSubscriptionID: "sub_x",
				Status:                 status,
				PendingPayment:         &domain.PendingPayment{AmountDue: 4900},
			}
			subs := &mockSubscriptionRepo{}
			bus := newMockBus()
			svc := NewSubscriptionService(prov, pastDueCustomer(), bus).WithSubscriptions(subs)

			res, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
			if err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			if prov.cancelNowCalls != 1 || prov.cancelCalls != 0 {
				t.Fatalf("cancel now calls = %d, scheduled cancel calls = %d", prov.cancelNowCalls, prov.cancelCalls)
			}
			if res.Mode != domain.CancelImmediately || res.EffectiveAt == nil || res.Snapshot == nil || res.Snapshot.Status != domain.StatusCanceled {
				t.Fatalf("result = %+v", res)
			}
			if len(subs.writes) != 1 || subs.writes[0].snapshot.Status != domain.StatusCanceled || subs.writes[0].userID != "u1" ||
				subs.writes[0].snapshot.ProviderCustomerID != "cus_x" || subs.writes[0].providerEventID != "cancel_now:sub_x" {
				t.Fatalf("snapshot writes = %+v", subs.writes)
			}
			pub := bus.Published()
			if len(pub) != 1 || pub[0].Kind != event.KindSubscriptionCanceled {
				t.Fatalf("published = %+v, want one SubscriptionCanceled", pub)
			}
			if payload, ok := pub[0].Payload.(event.SubscriptionCanceled); !ok || payload.Snapshot.Status != domain.StatusCanceled {
				t.Fatalf("payload = %+v", pub[0].Payload)
			}
		})
	}
}

// A paying or trialing subscription keeps the period it paid for (or its
// trial): cancel only schedules the end, as before.
func TestCancel_TrialingAndActiveStillScheduleCancellation(t *testing.T) {
	for _, status := range []domain.SubscriptionStatus{domain.StatusTrialing, domain.StatusActive} {
		t.Run(string(status), func(t *testing.T) {
			prov := newMockProvider()
			prov.subSnapshot = &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Status: status}
			bus := newMockBus()
			svc := NewSubscriptionService(prov, pastDueCustomer(), bus)
			res, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
			if err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			if prov.cancelNowCalls != 0 || prov.cancelCalls != 1 || res.Mode != domain.CancelAtPeriodEnd {
				t.Fatalf("cancel now = %d, scheduled = %d, mode = %s", prov.cancelNowCalls, prov.cancelCalls, res.Mode)
			}
			if pub := bus.Published(); len(pub) != 1 || pub[0].Kind != event.KindSubscriptionCanceling {
				t.Fatalf("published = %+v", pub)
			}
		})
	}
}

// providerWithoutImmediateCancel hides CancelSubscriptionNow.
type providerWithoutImmediateCancel struct{ port.Provider }

func TestCancel_PastDueWithoutImmediateCapabilityFallsBackToScheduled(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Status: domain.StatusPastDue}
	svc := NewSubscriptionService(providerWithoutImmediateCancel{prov}, pastDueCustomer(), newMockBus())
	res, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if prov.cancelNowCalls != 0 || prov.cancelCalls != 1 || res.Mode != domain.CancelAtPeriodEnd {
		t.Fatalf("cancel now = %d, scheduled = %d, mode = %s", prov.cancelNowCalls, prov.cancelCalls, res.Mode)
	}
}

func TestSubscriptionCanReactivate_TrialingWithCancelFlag(t *testing.T) {
	now := time.Now().UTC()
	end := now.Add(48 * time.Hour)
	cases := []struct {
		name string
		snap domain.SubscriptionSnapshot
		want bool
	}{
		{"trialing set to cancel", domain.SubscriptionSnapshot{Status: domain.StatusTrialing, CancelAtPeriodEnd: true, CancelEffectiveAt: &end}, true},
		{"active set to cancel without effective time", domain.SubscriptionSnapshot{Status: domain.StatusActive, CancelAtPeriodEnd: true}, true},
		{"legacy canceling", domain.SubscriptionSnapshot{Status: domain.StatusCanceling}, true},
		{"trialing not canceled", domain.SubscriptionSnapshot{Status: domain.StatusTrialing}, false},
		{"canceled", domain.SubscriptionSnapshot{Status: domain.StatusCanceled, CancelAtPeriodEnd: true}, false},
	}
	for _, tc := range cases {
		if got := subscriptionCanReactivate(tc.snap, now); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Ending a trial early after a failed payment: the subscription is still
// trialing with a pending payment, so a second attempt is refused until the
// pending payment is completed or expires.
func TestEndTrial_RejectsWhilePaymentPending(t *testing.T) {
	trialEnd := time.Now().Add(48 * time.Hour)
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Status:                 domain.StatusTrialing,
		TrialEnd:               &trialEnd,
		PendingPayment:         &domain.PendingPayment{AmountDue: 4900},
	}
	store := newMockCustomerStore(port.Customer{UserID: "u1", ProviderCustomerID: "cus_x", ProviderSubscriptionID: "sub_x", SubscriptionStatus: domain.StatusTrialing})
	svc := NewSubscriptionService(prov, store, newMockBus())
	if _, err := svc.EndTrial(context.Background(), "u1"); err != domain.ErrPendingSubscriptionChange {
		t.Fatalf("EndTrial err = %v, want ErrPendingSubscriptionChange", err)
	}
	if prov.endTrialCalls != 0 {
		t.Fatalf("provider end trial calls = %d", prov.endTrialCalls)
	}
}
