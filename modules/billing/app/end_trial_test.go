package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	"github.com/brizenchi/go-modules/modules/billing/port"
)

func TestEndTrial_PaidSuccessUpdatesSnapshotAndPublishesTrialConverted(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	trialEnd := now.Add(5 * 24 * time.Hour)
	periodEnd := now.AddDate(0, 1, 0)

	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_trial",
		ProviderCustomerID:     "cus_1",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusTrialing,
		TrialEnd:               &trialEnd,
		PeriodEnd:              &trialEnd,
	}
	prov.endTrialResult = &domain.EndTrialResult{
		ProviderSubscriptionID: "sub_trial",
		Snapshot: domain.SubscriptionSnapshot{
			ProviderSubscriptionID: "sub_trial",
			ProviderCustomerID:     "cus_1",
			ProductType:            domain.ProductSubscription,
			Plan:                   domain.PlanPro,
			Interval:               domain.IntervalMonthly,
			Status:                 domain.StatusActive,
			PeriodStart:            &now,
			PeriodEnd:              &periodEnd,
		},
		PaymentStatus: domain.EndTrialPaymentPaid,
		InvoiceID:     "in_paid_1",
		InvoiceStatus: "paid",
		AmountPaid:    1900,
		AmountDue:     1900,
		Currency:      "usd",
	}

	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_trial",
		SubscriptionStatus:     domain.StatusTrialing,
	})
	subsRepo := &mockSubscriptionRepo{}
	bus := newMockBus()
	svc := NewSubscriptionService(prov, store, bus).WithSubscriptions(subsRepo)

	res, err := svc.EndTrial(context.Background(), "u1")
	if err != nil {
		t.Fatalf("EndTrial: %v", err)
	}
	if prov.endTrialCalls != 1 {
		t.Fatalf("endTrialCalls = %d, want 1", prov.endTrialCalls)
	}
	if res.PaymentStatus != domain.EndTrialPaymentPaid || res.Snapshot.Status != domain.StatusActive {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(subsRepo.writes) != 1 {
		t.Fatalf("snapshot writes = %d, want 1", len(subsRepo.writes))
	}
	write := subsRepo.writes[0]
	if write.userID != "u1" || write.provider != "mock" || write.providerEventID != "end_trial:in_paid_1" {
		t.Fatalf("unexpected snapshot write metadata: %+v", write)
	}
	if write.snapshot.Status != domain.StatusActive || write.snapshot.PeriodStart == nil || write.snapshot.PeriodEnd == nil || !write.snapshot.PeriodEnd.Equal(periodEnd) {
		t.Fatalf("unexpected persisted snapshot: %+v", write.snapshot)
	}

	pub := bus.Published()
	if len(pub) != 1 || pub[0].Kind != event.KindTrialConverted {
		t.Fatalf("published = %+v, want one KindTrialConverted", pub)
	}
	if pub[0].ProviderEventID != "end_trial:in_paid_1" {
		t.Fatalf("event id = %q, want end_trial:in_paid_1", pub[0].ProviderEventID)
	}
	payload, ok := pub[0].Payload.(event.TrialConverted)
	if !ok {
		t.Fatalf("payload type = %T, want event.TrialConverted", pub[0].Payload)
	}
	if payload.InvoiceID != "in_paid_1" || payload.AmountPaid != 1900 || payload.Currency != "usd" || payload.Snapshot.Status != domain.StatusActive {
		t.Fatalf("unexpected TrialConverted payload: %+v", payload)
	}

	// Idempotency: calling EndTrial again after conversion returns ErrSubscriptionNotTrialing
	// and does NOT invoke provider EndTrialNow again.
	_, err = svc.EndTrial(context.Background(), "u1")
	if !errors.Is(err, domain.ErrSubscriptionNotTrialing) {
		t.Fatalf("second EndTrial err = %v, want ErrSubscriptionNotTrialing", err)
	}
	if prov.endTrialCalls != 1 {
		t.Fatalf("endTrialCalls after second call = %d, want 1", prov.endTrialCalls)
	}
}

func TestEndTrial_AllowsCancelingSubscriptionStillInTrial(t *testing.T) {
	futureTrialEnd := time.Now().UTC().Add(4 * 24 * time.Hour)
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_trial_cancel",
		ProviderCustomerID:     "cus_1",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusCanceling,
		CancelAtPeriodEnd:      true,
		CancelEffectiveAt:      &futureTrialEnd,
		TrialEnd:               &futureTrialEnd,
		PeriodEnd:              &futureTrialEnd,
	}
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_trial_cancel",
		SubscriptionStatus:     domain.StatusCanceling,
	})
	subsRepo := &mockSubscriptionRepo{}
	bus := newMockBus()
	svc := NewSubscriptionService(prov, store, bus).WithSubscriptions(subsRepo)

	res, err := svc.EndTrial(context.Background(), "u1")
	if err != nil {
		t.Fatalf("EndTrial on canceling trial: %v", err)
	}
	if prov.endTrialCalls != 1 || res.Snapshot.Status != domain.StatusActive || res.Snapshot.CancelAtPeriodEnd {
		t.Fatalf("unexpected result: calls=%d res=%+v", prov.endTrialCalls, res)
	}
	if len(subsRepo.writes) != 1 || subsRepo.writes[0].snapshot.CancelAtPeriodEnd {
		t.Fatalf("expected persisted active snapshot without cancel flag: %+v", subsRepo.writes)
	}
}

func TestEndTrial_RejectsCancelingSubscriptionAfterTrialEnded(t *testing.T) {
	pastTrialEnd := time.Now().UTC().Add(-24 * time.Hour)
	for _, tc := range []struct {
		name     string
		trialEnd *time.Time
	}{
		{name: "past trial_end", trialEnd: &pastTrialEnd},
		{name: "nil trial_end", trialEnd: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prov := newMockProvider()
			prov.subSnapshot = &domain.SubscriptionSnapshot{
				ProviderSubscriptionID: "sub_active_canceling",
				Status:                 domain.StatusCanceling,
				CancelAtPeriodEnd:      true,
				TrialEnd:               tc.trialEnd,
			}
			store := newMockCustomerStore(port.Customer{
				UserID:                 "u1",
				ProviderSubscriptionID: "sub_active_canceling",
				SubscriptionStatus:     domain.StatusCanceling,
			})
			svc := NewSubscriptionService(prov, store, newMockBus())

			_, err := svc.EndTrial(context.Background(), "u1")
			if !errors.Is(err, domain.ErrSubscriptionNotTrialing) {
				t.Fatalf("err = %v, want ErrSubscriptionNotTrialing", err)
			}
			if prov.endTrialCalls != 0 {
				t.Fatalf("endTrialCalls = %d, want 0", prov.endTrialCalls)
			}
		})
	}
}

func TestEndTrial_PaymentFailedAndRequiresActionPersistStateWithoutTrialConverted(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	trialEnd := now.Add(5 * 24 * time.Hour)
	periodEnd := now.AddDate(0, 1, 0)

	cases := []struct {
		name       string
		payStatus  domain.EndTrialPaymentStatus
		snapStatus domain.SubscriptionStatus
	}{
		{name: "payment failed past_due", payStatus: domain.EndTrialPaymentFailed, snapStatus: domain.StatusPastDue},
		{name: "3DS requires_action incomplete", payStatus: domain.EndTrialPaymentRequiresAction, snapStatus: domain.StatusIncomplete},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := newMockProvider()
			prov.subSnapshot = &domain.SubscriptionSnapshot{
				ProviderSubscriptionID: "sub_trial",
				ProviderCustomerID:     "cus_1",
				Plan:                   domain.PlanPro,
				Interval:               domain.IntervalMonthly,
				Status:                 domain.StatusTrialing,
				TrialEnd:               &trialEnd,
			}
			prov.endTrialResult = &domain.EndTrialResult{
				ProviderSubscriptionID: "sub_trial",
				Snapshot: domain.SubscriptionSnapshot{
					ProviderSubscriptionID: "sub_trial",
					ProviderCustomerID:     "cus_1",
					ProductType:            domain.ProductSubscription,
					Plan:                   domain.PlanPro,
					Interval:               domain.IntervalMonthly,
					Status:                 tc.snapStatus,
					PeriodStart:            &now,
					PeriodEnd:              &periodEnd,
				},
				PaymentStatus:    tc.payStatus,
				InvoiceID:        "in_unpaid_1",
				InvoiceStatus:    "open",
				HostedInvoiceURL: "https://invoice.stripe.test/unpaid_1",
				AmountPaid:       0,
				AmountDue:        1900,
				Currency:         "usd",
			}

			store := newMockCustomerStore(port.Customer{
				UserID:                 "u1",
				ProviderCustomerID:     "cus_1",
				ProviderSubscriptionID: "sub_trial",
				SubscriptionStatus:     domain.StatusTrialing,
			})
			subsRepo := &mockSubscriptionRepo{}
			bus := newMockBus()
			svc := NewSubscriptionService(prov, store, bus).WithSubscriptions(subsRepo)

			res, err := svc.EndTrial(context.Background(), "u1")
			if err != nil {
				t.Fatalf("EndTrial: %v", err)
			}
			if res.PaymentStatus != tc.payStatus || res.HostedInvoiceURL != "https://invoice.stripe.test/unpaid_1" {
				t.Fatalf("unexpected result: %+v", res)
			}
			if len(subsRepo.writes) != 1 || subsRepo.writes[0].snapshot.Status != tc.snapStatus {
				t.Fatalf("expected persisted %s snapshot, got %+v", tc.snapStatus, subsRepo.writes)
			}
			pub := bus.Published()
			if len(pub) != 1 || pub[0].Kind != event.KindSubscriptionUpdated {
				t.Fatalf("published = %+v, want one KindSubscriptionUpdated (never TrialConverted)", pub)
			}
			updated, ok := pub[0].Payload.(event.SubscriptionUpdated)
			if !ok || updated.Snapshot.Status != tc.snapStatus {
				t.Fatalf("unexpected SubscriptionUpdated payload: %+v", pub[0].Payload)
			}
		})
	}
}

func TestEndTrialAndPreview_RejectNonTrialingStates(t *testing.T) {
	cases := []struct {
		name     string
		customer port.Customer
		snapshot *domain.SubscriptionSnapshot
		wantErr  error
	}{
		{
			name:     "no subscription",
			customer: port.Customer{UserID: "u1", ProviderCustomerID: "cus_1"},
			wantErr:  domain.ErrSubscriptionNotTrialing,
		},
		{
			name:     "lifetime plan",
			customer: port.Customer{UserID: "u1", ProviderCustomerID: "cus_1", Plan: string(domain.PlanLifetime), SubscriptionStatus: domain.StatusActive},
			wantErr:  domain.ErrSubscriptionNotTrialing,
		},
		{
			name:     "active subscription",
			customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_1", SubscriptionStatus: domain.StatusActive},
			snapshot: &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_1", Status: domain.StatusActive},
			wantErr:  domain.ErrSubscriptionNotTrialing,
		},
		{
			name:     "canceled subscription",
			customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_1", SubscriptionStatus: domain.StatusCanceled},
			snapshot: &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_1", Status: domain.StatusCanceled},
			wantErr:  domain.ErrSubscriptionNotTrialing,
		},
		{
			name:     "past_due subscription",
			customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_1", SubscriptionStatus: domain.StatusPastDue},
			snapshot: &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_1", Status: domain.StatusPastDue},
			wantErr:  domain.ErrSubscriptionNotTrialing,
		},
		{
			name:     "incomplete subscription",
			customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_1", SubscriptionStatus: domain.StatusIncomplete},
			snapshot: &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_1", Status: domain.StatusIncomplete},
			wantErr:  domain.ErrSubscriptionNotTrialing,
		},
		{
			name:     "pending scheduled change during trial",
			customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_1", SubscriptionStatus: domain.StatusTrialing},
			snapshot: &domain.SubscriptionSnapshot{
				ProviderSubscriptionID: "sub_1",
				Status:                 domain.StatusTrialing,
				ScheduledChange:        &domain.ScheduledChange{Plan: domain.PlanStarter, Interval: domain.IntervalMonthly},
			},
			wantErr: domain.ErrPendingSubscriptionChange,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := newMockProvider()
			prov.subSnapshot = tc.snapshot
			svc := NewSubscriptionService(prov, newMockCustomerStore(tc.customer), newMockBus())

			if _, err := svc.EndTrial(context.Background(), "u1"); !errors.Is(err, tc.wantErr) {
				t.Fatalf("EndTrial err = %v, want %v", err, tc.wantErr)
			}
			if _, err := svc.PreviewEndTrial(context.Background(), "u1"); !errors.Is(err, tc.wantErr) {
				t.Fatalf("PreviewEndTrial err = %v, want %v", err, tc.wantErr)
			}
			if prov.endTrialCalls != 0 || prov.previewEndTrialCalls != 0 {
				t.Fatalf("unexpected provider mutation/preview calls: end=%d preview=%d", prov.endTrialCalls, prov.previewEndTrialCalls)
			}
		})
	}
}

func TestPreviewEndTrial_Success(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	nextBilling := time.Date(2027, 1, 18, 0, 0, 0, 0, time.UTC)

	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_trial",
		ProviderCustomerID:     "cus_1",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusTrialing,
		TrialEnd:               &trialEnd,
	}
	prov.endTrialPreview = &domain.EndTrialPreview{
		Plan:            domain.PlanPro,
		Interval:        domain.IntervalMonthly,
		Currency:        "usd",
		AmountDue:       1900,
		CurrentTrialEnd: &trialEnd,
		NextBillingAt:   &nextBilling,
		PeriodEnd:       &nextBilling,
		Message:         "ending the trial now will charge the subscription immediately and start the paid billing period",
	}

	svc := NewSubscriptionService(prov, newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_trial",
		SubscriptionStatus:     domain.StatusTrialing,
	}), newMockBus())

	res, err := svc.PreviewEndTrial(context.Background(), "u1")
	if err != nil {
		t.Fatalf("PreviewEndTrial: %v", err)
	}
	if prov.previewEndTrialCalls != 1 {
		t.Fatalf("previewEndTrialCalls = %d, want 1", prov.previewEndTrialCalls)
	}
	if res.AmountDue != 1900 || res.Currency != "usd" || res.Plan != domain.PlanPro || res.Interval != domain.IntervalMonthly {
		t.Fatalf("unexpected preview: %+v", res)
	}
	if res.NextBillingAt == nil || !res.NextBillingAt.Equal(nextBilling) || res.PeriodEnd == nil || !res.PeriodEnd.Equal(nextBilling) {
		t.Fatalf("unexpected dates: next=%v period_end=%v", res.NextBillingAt, res.PeriodEnd)
	}
}
