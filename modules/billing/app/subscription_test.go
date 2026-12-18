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

func TestCancel_PublishesCancelingEvent(t *testing.T) {
	prov := newMockProvider()
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_x",
		ProviderSubscriptionID: "sub_x",
	})
	bus := newMockBus()
	svc := NewSubscriptionService(prov, store, bus)

	res, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prov.cancelCalls != 1 {
		t.Errorf("provider cancel calls = %d, want 1", prov.cancelCalls)
	}
	if res.Mode != domain.CancelAtPeriodEnd {
		t.Errorf("mode = %s, want end_of_period", res.Mode)
	}
	pub := bus.Published()
	if len(pub) != 1 || pub[0].Kind != event.KindSubscriptionCanceling {
		t.Errorf("expected one Canceling event, got %v", pub)
	}
}

func TestCancel_RejectsInvalidMode(t *testing.T) {
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{}), newMockBus())
	_, err := svc.Cancel(context.Background(), "u1", domain.CancelMode("immediate"))
	if !errors.Is(err, domain.ErrInvalidCancelMode) {
		t.Errorf("expected ErrInvalidCancelMode, got %v", err)
	}
}

func TestCancel_NoActiveSubscription(t *testing.T) {
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{UserID: "u1"}), newMockBus())
	_, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
	if !errors.Is(err, domain.ErrNoActiveSubscription) {
		t.Errorf("expected ErrNoActiveSubscription, got %v", err)
	}
}

func TestCancel_ReturnsPublishError(t *testing.T) {
	bus := newMockBus()
	bus.publishErr = errors.New("publish failed")
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
	}), bus)

	_, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
	if !errors.Is(err, bus.publishErr) {
		t.Fatalf("error = %v, want publish error", err)
	}
}

func TestReactivate_PublishesReactivatedEvent(t *testing.T) {
	prov := newMockProvider()
	deadline := time.Now().UTC().Add(72 * time.Hour)
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Status:                 domain.StatusCanceling,
		CancelAtPeriodEnd:      false,
		CancelEffectiveAt:      &deadline,
	}
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
		SubscriptionStatus:     domain.StatusCanceling,
	})
	bus := newMockBus()
	svc := NewSubscriptionService(prov, store, bus)

	id, err := svc.Reactivate(context.Background(), "u1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "sub_x" {
		t.Errorf("returned subscription id = %q, want sub_x", id)
	}
	if prov.reactivateCalls != 1 {
		t.Errorf("provider reactivate calls = %d, want 1", prov.reactivateCalls)
	}
	pub := bus.Published()
	if len(pub) != 1 || pub[0].Kind != event.KindSubscriptionReactivated {
		t.Errorf("expected one Reactivated event, got %v", pub)
	}
}

func TestReactivate_NoSubscription(t *testing.T) {
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{UserID: "u1"}), newMockBus())
	_, err := svc.Reactivate(context.Background(), "u1")
	if !errors.Is(err, domain.ErrNoSubscriptionToReactive) {
		t.Errorf("expected ErrNoSubscriptionToReactive, got %v", err)
	}
}

func TestReactivate_ReturnsPublishError(t *testing.T) {
	bus := newMockBus()
	bus.publishErr = errors.New("publish failed")
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Status:                 domain.StatusCanceling,
		CancelAtPeriodEnd:      true,
	}
	svc := NewSubscriptionService(prov, newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
		SubscriptionStatus:     domain.StatusCanceling,
	}), bus)

	_, err := svc.Reactivate(context.Background(), "u1")
	if !errors.Is(err, bus.publishErr) {
		t.Fatalf("error = %v, want publish error", err)
	}
}

func TestReactivate_RejectsSubscriptionThatIsNotCanceling(t *testing.T) {
	prov := newMockProvider()
	svc := NewSubscriptionService(prov, newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
		SubscriptionStatus:     domain.StatusActive,
	}), newMockBus())

	_, err := svc.Reactivate(context.Background(), "u1")
	if !errors.Is(err, domain.ErrNoSubscriptionToReactive) {
		t.Fatalf("error=%v, want ErrNoSubscriptionToReactive", err)
	}
	if prov.reactivateCalls != 0 {
		t.Fatalf("provider reactivation calls=%d, want 0", prov.reactivateCalls)
	}
}

func TestReactivate_RejectsCanceledSubscriptionEvenWithHistoricalCancelTimestamp(t *testing.T) {
	prov := newMockProvider()
	future := time.Now().UTC().Add(time.Hour)
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Status:                 domain.StatusCanceled,
		CancelEffectiveAt:      &future,
	}
	svc := NewSubscriptionService(prov, newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
		SubscriptionStatus:     domain.StatusCanceled,
	}), newMockBus())

	_, err := svc.Reactivate(context.Background(), "u1")
	if !errors.Is(err, domain.ErrNoSubscriptionToReactive) {
		t.Fatalf("error=%v, want ErrNoSubscriptionToReactive", err)
	}
	if prov.reactivateCalls != 0 {
		t.Fatalf("provider reactivation calls=%d, want 0", prov.reactivateCalls)
	}
}

func TestChange_PublishesUpdatedEvent(t *testing.T) {
	prov := newMockProvider()
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
	})
	bus := newMockBus()
	svc := NewSubscriptionService(prov, store, bus)

	res, err := svc.Change(context.Background(), "u1", domain.SubscriptionChangeInput{
		Plan:     domain.PlanPro,
		Interval: domain.IntervalMonthly,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prov.changeCalls != 1 {
		t.Errorf("provider change calls = %d, want 1", prov.changeCalls)
	}
	if res.Snapshot.Plan != domain.PlanPro {
		t.Errorf("plan = %s, want pro", res.Snapshot.Plan)
	}
	pub := bus.Published()
	if len(pub) != 1 || pub[0].Kind != event.KindSubscriptionUpdated {
		t.Errorf("expected one Updated event, got %v", pub)
	}
}

func TestChange_NoActiveSubscription(t *testing.T) {
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{UserID: "u1"}), newMockBus())
	_, err := svc.Change(context.Background(), "u1", domain.SubscriptionChangeInput{
		Plan:     domain.PlanPro,
		Interval: domain.IntervalMonthly,
	})
	if !errors.Is(err, domain.ErrNoActiveSubscription) {
		t.Errorf("expected ErrNoActiveSubscription, got %v", err)
	}
}

func TestChange_ReturnsPublishError(t *testing.T) {
	bus := newMockBus()
	bus.publishErr = errors.New("publish failed")
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
	}), bus)

	_, err := svc.Change(context.Background(), "u1", domain.SubscriptionChangeInput{
		Plan:     domain.PlanPro,
		Interval: domain.IntervalMonthly,
	})
	if !errors.Is(err, bus.publishErr) {
		t.Fatalf("error = %v, want publish error", err)
	}
}

func TestOpenBillingPortal_ReturnsURL(t *testing.T) {
	prov := newMockProvider()
	store := newMockCustomerStore(port.Customer{
		UserID:             "u1",
		ProviderCustomerID: "cus_x",
	})
	svc := NewSubscriptionService(prov, store, newMockBus())

	res, err := svc.OpenBillingPortal(context.Background(), "u1", "https://app.test/billing")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.URL == "" {
		t.Fatal("expected portal URL")
	}
}

func TestOpenBillingPortal_NoCustomer(t *testing.T) {
	svc := NewSubscriptionService(newMockProvider(), newMockCustomerStore(port.Customer{UserID: "u1"}), newMockBus())
	_, err := svc.OpenBillingPortal(context.Background(), "u1", "https://app.test/billing")
	if !errors.Is(err, domain.ErrNoBillingCustomer) {
		t.Errorf("expected ErrNoBillingCustomer, got %v", err)
	}
}

func TestChange_ResolvesMonthlyToYearlyAsImmediateResetCycle(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusActive,
	}
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
	})
	res, err := NewSubscriptionService(prov, store, newMockBus()).Change(context.Background(), "u1", domain.SubscriptionChangeInput{
		Plan:     domain.PlanPro,
		Interval: domain.IntervalYearly,
		Mode:     domain.ChangeModePeriodEnd, // untrusted caller override is ignored
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Mode != domain.ChangeModeImmediateResetCycle {
		t.Errorf("mode = %s", res.Mode)
	}
}

func TestPreviewChange_IgnoresCallerSuppliedMode(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalYearly,
		Status:                 domain.StatusActive,
	}
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_x",
		ProviderSubscriptionID: "sub_x",
	})
	res, err := NewSubscriptionService(prov, store, newMockBus()).PreviewChange(context.Background(), "u1", domain.SubscriptionPreviewInput{
		Plan:     domain.PlanPro,
		Interval: domain.IntervalMonthly,
		Mode:     domain.ChangeModeImmediateResetCycle,
	})
	if err != nil {
		t.Fatalf("PreviewChange: %v", err)
	}
	if res.Mode != domain.ChangeModePeriodEnd {
		t.Fatalf("mode = %s, want server-selected period_end", res.Mode)
	}
}

func TestChange_ResolvesYearlyToMonthlyAsPeriodEnd(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalYearly,
		Status:                 domain.StatusActive,
	}
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderSubscriptionID: "sub_x",
	})
	res, err := NewSubscriptionService(prov, store, newMockBus()).Change(context.Background(), "u1", domain.SubscriptionChangeInput{
		Plan:     domain.PlanPro,
		Interval: domain.IntervalMonthly,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Mode != domain.ChangeModePeriodEnd {
		t.Errorf("mode = %s", res.Mode)
	}
	if prov.scheduleCalls != 1 {
		t.Errorf("schedule calls = %d, want 1", prov.scheduleCalls)
	}
}

func TestPreviewChange_UsesProviderPreview(t *testing.T) {
	prov := newMockProvider()
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_x",
		ProviderSubscriptionID: "sub_x",
	})
	res, err := NewSubscriptionService(prov, store, newMockBus()).PreviewChange(context.Background(), "u1", domain.SubscriptionPreviewInput{
		Plan:     domain.PlanPremium,
		Interval: domain.IntervalMonthly,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.TargetPlan != domain.PlanPremium {
		t.Errorf("target plan = %s", res.TargetPlan)
	}
}

func TestPendingChangeBlocksFurtherMutations(t *testing.T) {
	for _, snapshot := range []*domain.SubscriptionSnapshot{
		{ScheduledChange: &domain.ScheduledChange{Plan: domain.PlanStarter}},
		{PendingPayment: &domain.PendingPayment{AmountDue: 100}},
	} {
		prov := newMockProvider()
		prov.subSnapshot = snapshot
		svc := NewSubscriptionService(prov, newMockCustomerStore(port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_x"}), newMockBus())
		if _, err := svc.Change(t.Context(), "u1", domain.SubscriptionChangeInput{Plan: domain.PlanPro, Interval: domain.IntervalMonthly}); !errors.Is(err, domain.ErrPendingSubscriptionChange) {
			t.Fatalf("change: %v", err)
		}
		if _, err := svc.Cancel(t.Context(), "u1", domain.CancelAtPeriodEnd); !errors.Is(err, domain.ErrPendingSubscriptionChange) {
			t.Fatalf("cancel: %v", err)
		}
		if prov.cancelCalls != 0 {
			t.Fatal("unexpected provider cancellation")
		}
	}
}

func TestCrossIntervalDowngradePreservesPaidTier(t *testing.T) {
	current := &domain.SubscriptionSnapshot{Plan: domain.PlanPremium, Interval: domain.IntervalMonthly}
	if mode := resolveChangeMode(current, domain.SubscriptionChangeInput{Plan: domain.PlanStarter, Interval: domain.IntervalYearly}); mode != domain.ChangeModePeriodEnd {
		t.Fatalf("downgrade mode: %s", mode)
	}
}

func TestTierUpgradesResetCycleImmediatelyAcrossAllBillingIntervals(t *testing.T) {
	upgradePairs := []struct {
		from domain.PlanType
		to   domain.PlanType
	}{
		{domain.PlanStarter, domain.PlanPro},
		{domain.PlanStarter, domain.PlanPremium},
		{domain.PlanPro, domain.PlanPremium},
	}
	for _, pair := range upgradePairs {
		for _, currentInterval := range []domain.BillingInterval{domain.IntervalMonthly, domain.IntervalYearly} {
			for _, targetInterval := range []domain.BillingInterval{domain.IntervalMonthly, domain.IntervalYearly} {
				name := string(pair.from) + "/" + string(currentInterval) + "_to_" + string(pair.to) + "/" + string(targetInterval)
				t.Run(name, func(t *testing.T) {
					provider := newMockProvider()
					provider.subSnapshot = &domain.SubscriptionSnapshot{
						ProviderSubscriptionID: "sub_x",
						Plan:                   pair.from,
						Interval:               currentInterval,
						Status:                 domain.StatusActive,
					}
					service := NewSubscriptionService(provider, newMockCustomerStore(port.Customer{
						UserID:                 "u1",
						ProviderCustomerID:     "cus_x",
						ProviderSubscriptionID: "sub_x",
					}), newMockBus())
					selection := domain.SubscriptionChangeInput{Plan: pair.to, Interval: targetInterval}
					result, err := service.Change(t.Context(), "u1", selection)
					if err != nil {
						t.Fatal(err)
					}
					want := domain.ChangeModeImmediateResetCycle
					if result.Mode != want || provider.changeCalls != 1 || provider.scheduleCalls != 0 || provider.lastChangeInput.Mode != want {
						t.Fatalf("upgrade %s -> %s: result.Mode=%s providerMode=%s changes=%d schedules=%d, want %s",
							name, targetInterval, result.Mode, provider.lastChangeInput.Mode, provider.changeCalls, provider.scheduleCalls, want)
					}
					preview, err := service.PreviewChange(t.Context(), "u1", domain.SubscriptionPreviewInput(selection))
					if err != nil || preview.Mode != want || provider.previewCalls != 1 || provider.lastPreviewInput.Mode != want {
						t.Fatalf("preview disagrees with change: preview=%+v providerMode=%s calls=%d err=%v", preview, provider.lastPreviewInput.Mode, provider.previewCalls, err)
					}
				})
			}
		}
	}
}

func TestDowngradesAndYearlyToMonthlyScheduleAtPeriodEnd(t *testing.T) {
	cases := []struct {
		name         string
		fromPlan     domain.PlanType
		fromInterval domain.BillingInterval
		toPlan       domain.PlanType
		toInterval   domain.BillingInterval
	}{
		{"pro_monthly_to_starter_monthly", domain.PlanPro, domain.IntervalMonthly, domain.PlanStarter, domain.IntervalMonthly},
		{"premium_monthly_to_pro_monthly", domain.PlanPremium, domain.IntervalMonthly, domain.PlanPro, domain.IntervalMonthly},
		{"premium_monthly_to_starter_monthly", domain.PlanPremium, domain.IntervalMonthly, domain.PlanStarter, domain.IntervalMonthly},
		{"pro_yearly_to_starter_yearly", domain.PlanPro, domain.IntervalYearly, domain.PlanStarter, domain.IntervalYearly},
		{"premium_yearly_to_pro_yearly", domain.PlanPremium, domain.IntervalYearly, domain.PlanPro, domain.IntervalYearly},
		{"premium_monthly_to_starter_yearly", domain.PlanPremium, domain.IntervalMonthly, domain.PlanStarter, domain.IntervalYearly},
		{"pro_yearly_to_starter_monthly", domain.PlanPro, domain.IntervalYearly, domain.PlanStarter, domain.IntervalMonthly},
		{"starter_yearly_to_starter_monthly", domain.PlanStarter, domain.IntervalYearly, domain.PlanStarter, domain.IntervalMonthly},
		{"pro_yearly_to_pro_monthly", domain.PlanPro, domain.IntervalYearly, domain.PlanPro, domain.IntervalMonthly},
		{"premium_yearly_to_premium_monthly", domain.PlanPremium, domain.IntervalYearly, domain.PlanPremium, domain.IntervalMonthly},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := newMockProvider()
			provider.subSnapshot = &domain.SubscriptionSnapshot{
				ProviderSubscriptionID: "sub_x",
				Plan:                   tc.fromPlan,
				Interval:               tc.fromInterval,
				Status:                 domain.StatusActive,
			}
			service := NewSubscriptionService(provider, newMockCustomerStore(port.Customer{
				UserID:                 "u1",
				ProviderCustomerID:     "cus_x",
				ProviderSubscriptionID: "sub_x",
			}), newMockBus())

			preview, err := service.PreviewChange(t.Context(), "u1", domain.SubscriptionPreviewInput{
				Plan: tc.toPlan, Interval: tc.toInterval,
			})
			if err != nil {
				t.Fatalf("PreviewChange: %v", err)
			}
			if preview.Mode != domain.ChangeModePeriodEnd || provider.previewCalls != 1 || provider.lastPreviewInput.Mode != domain.ChangeModePeriodEnd {
				t.Fatalf("preview mode=%s providerMode=%s calls=%d, want period_end", preview.Mode, provider.lastPreviewInput.Mode, provider.previewCalls)
			}

			result, err := service.Change(t.Context(), "u1", domain.SubscriptionChangeInput{
				Plan: tc.toPlan, Interval: tc.toInterval,
			})
			if err != nil {
				t.Fatalf("Change: %v", err)
			}
			if result.Mode != domain.ChangeModePeriodEnd || provider.scheduleCalls != 1 || provider.changeCalls != 0 || provider.lastScheduleInput.Mode != domain.ChangeModePeriodEnd {
				t.Fatalf("change mode=%s providerMode=%s schedules=%d changes=%d, want period_end",
					result.Mode, provider.lastScheduleInput.Mode, provider.scheduleCalls, provider.changeCalls)
			}
		})
	}
}

type cancelScheduleTestProvider struct {
	*mockProvider
	id string
}

func (p *cancelScheduleTestProvider) CancelScheduledChange(_ context.Context, id string) error {
	p.id = id
	return nil
}

func TestCancelScheduledChangeUsesCustomerSubscriptionAndRejectsMissingCapability(t *testing.T) {
	provider := &cancelScheduleTestProvider{mockProvider: newMockProvider()}
	store := newMockCustomerStore(port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_owned"})
	service := NewSubscriptionService(provider, store, newMockBus())
	if err := service.CancelScheduledChange(t.Context(), "u1"); err != nil || provider.id != "sub_owned" {
		t.Fatalf("cancel schedule: %s / %v", provider.id, err)
	}
	store.loadErr = errors.New("db unavailable")
	if err := service.CancelScheduledChange(t.Context(), "u1"); !errors.Is(err, store.loadErr) {
		t.Fatalf("lookup error: %v", err)
	}
	store.loadErr = nil
	store.customer.ProviderSubscriptionID = ""
	if err := service.CancelScheduledChange(t.Context(), "u1"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("missing subscription: %v", err)
	}
	store.customer.ProviderSubscriptionID = "sub_owned"
	service = NewSubscriptionService(newMockProvider(), store, newMockBus())
	if err := service.CancelScheduledChange(t.Context(), "u1"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("unsupported provider: %v", err)
	}
}

func TestTrialPlanChangesPreserveCycle(t *testing.T) {
	type selection struct {
		plan     domain.PlanType
		interval domain.BillingInterval
	}
	var selections []selection
	for _, plan := range []domain.PlanType{domain.PlanStarter, domain.PlanPro, domain.PlanPremium} {
		for _, interval := range []domain.BillingInterval{domain.IntervalMonthly, domain.IntervalYearly} {
			selections = append(selections, selection{plan, interval})
		}
	}
	for _, from := range selections {
		for _, to := range selections {
			t.Run(string(from.plan)+"/"+string(from.interval)+"/to/"+string(to.plan)+"/"+string(to.interval), func(t *testing.T) {
				prov := newMockProvider()
				prov.subSnapshot = &domain.SubscriptionSnapshot{
					ProviderSubscriptionID: "sub_trial", Plan: from.plan,
					Interval: from.interval, Status: domain.StatusTrialing,
				}
				store := newMockCustomerStore(port.Customer{
					UserID: "u1", ProviderCustomerID: "cus_trial", ProviderSubscriptionID: "sub_trial",
				})
				service := NewSubscriptionService(prov, store, newMockBus())
				preview, err := service.PreviewChange(t.Context(), "u1", domain.SubscriptionPreviewInput{
					Plan: to.plan, Interval: to.interval,
				})
				if err != nil {
					t.Fatal(err)
				}
				if preview.Mode != domain.ChangeModeImmediateProrated {
					t.Errorf("preview must preserve cycle, got %s", preview.Mode)
				}
				result, err := service.Change(t.Context(), "u1", domain.SubscriptionChangeInput{
					Plan: to.plan, Interval: to.interval,
				})
				if err != nil {
					t.Fatal(err)
				}
				if result.Mode != domain.ChangeModeImmediateProrated || prov.changeCalls != 1 || prov.scheduleCalls != 0 {
					t.Errorf("must update in place preserving cycle: mode=%s changes=%d schedules=%d", result.Mode, prov.changeCalls, prov.scheduleCalls)
				}
			})
		}
	}
}

func TestChangeRejectsEndedSubscriptionAndLifetimePlan(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_canceled",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusCanceled,
	}
	store := newMockCustomerStore(port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_canceled",
	})
	service := NewSubscriptionService(prov, store, newMockBus())

	if _, err := service.Change(t.Context(), "u1", domain.SubscriptionChangeInput{
		Plan: domain.PlanPremium, Interval: domain.IntervalMonthly,
	}); !errors.Is(err, domain.ErrNoActiveSubscription) {
		t.Fatalf("ended subscription Change err = %v, want ErrNoActiveSubscription", err)
	}
	if prov.changeCalls != 0 {
		t.Fatalf("changeCalls = %d, want 0", prov.changeCalls)
	}

	if _, err := service.Change(t.Context(), "u1", domain.SubscriptionChangeInput{
		Plan: domain.PlanLifetime, Interval: domain.IntervalYearly,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("lifetime Change err = %v, want ErrInvalidInput", err)
	}
	if _, err := service.PreviewChange(t.Context(), "u1", domain.SubscriptionPreviewInput{
		Plan: domain.PlanLifetime, Interval: domain.IntervalYearly,
	}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("lifetime PreviewChange err = %v, want ErrInvalidInput", err)
	}
}
