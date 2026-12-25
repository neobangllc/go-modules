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

// scriptedProvider returns the subscription reads in order (the last one
// repeats) and records the order of the void, cancel and read calls.
type scriptedProvider struct {
	*mockProvider
	reads    []*domain.SubscriptionSnapshot
	readErrs []error
	readN    int
	voidErr  error
	calls    []string
}

func (p *scriptedProvider) GetSubscription(_ context.Context, _ string) (*domain.SubscriptionSnapshot, error) {
	i := p.readN
	p.readN++
	p.calls = append(p.calls, "get")
	if i < len(p.readErrs) && p.readErrs[i] != nil {
		return nil, p.readErrs[i]
	}
	if i >= len(p.reads) {
		i = len(p.reads) - 1
	}
	snap := *p.reads[i]
	return &snap, nil
}

func (p *scriptedProvider) VoidInvoice(_ context.Context, id string) (bool, error) {
	p.calls = append(p.calls, "void:"+id)
	if p.voidErr != nil {
		return false, p.voidErr
	}
	return true, nil
}

// VoidOpenInvoices must not be used for a pending payment: it would void
// other unpaid invoices too.
func (p *scriptedProvider) VoidOpenInvoices(_ context.Context, _ string) (int, error) {
	p.calls = append(p.calls, "void all")
	return 0, nil
}

func (p *scriptedProvider) CancelSubscription(ctx context.Context, subID string, mode domain.CancelMode) error {
	p.calls = append(p.calls, "cancel")
	return p.mockProvider.CancelSubscription(ctx, subID, mode)
}

func pendingTrial() *domain.SubscriptionSnapshot {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	trialEnd := start.Add(7 * 24 * time.Hour)
	expires := start.Add(23 * time.Hour)
	return &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_x",
		ProviderCustomerID:     "cus_x",
		ProviderPriceID:        "price_pro_monthly",
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusTrialing,
		PeriodStart:            &start,
		PeriodEnd:              &trialEnd,
		TrialEnd:               &trialEnd,
		PendingPayment:         &domain.PendingPayment{ExpiresAt: &expires, AmountDue: 4900, Currency: "usd"},
		OpenInvoice:            &domain.OpenInvoice{ID: "in_pending", AmountDue: 4900, Currency: "usd"},
	}
}

// discarded is the subscription after its pending invoice was voided: the
// provider dropped the pending update and nothing else changed.
func discarded(s *domain.SubscriptionSnapshot) *domain.SubscriptionSnapshot {
	out := *s
	out.PendingPayment = nil
	out.OpenInvoice = nil
	return &out
}

func canceledAtPeriodEnd(s *domain.SubscriptionSnapshot) *domain.SubscriptionSnapshot {
	out := *discarded(s)
	out.CancelAtPeriodEnd = true
	out.CancelEffectiveAt = out.PeriodEnd
	return &out
}

func pendingCustomer() *mockCustomerStore {
	return newMockCustomerStore(port.Customer{UserID: "u1", ProviderCustomerID: "cus_x", ProviderSubscriptionID: "sub_x"})
}

// Canceling a trial whose "start paid now" payment failed: the pending
// invoice is voided first, the subscription is read back to confirm the
// invoice was not paid, then canceled at period end and stored at once.
func TestCancel_PendingPaymentVoidsInvoiceThenCancelsAtPeriodEnd(t *testing.T) {
	before := pendingTrial()
	prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{before, discarded(before), canceledAtPeriodEnd(before)}}
	subs := &mockSubscriptionRepo{}
	bus := newMockBus()
	svc := NewSubscriptionService(prov, pendingCustomer(), bus).WithSubscriptions(subs)

	res, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got, want := prov.calls, []string{"get", "void:in_pending", "get", "cancel", "get"}; !equalStrings(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if res.Mode != domain.CancelAtPeriodEnd || res.EffectiveAt == nil || !res.EffectiveAt.Equal(*before.TrialEnd) {
		t.Fatalf("result = %+v", res)
	}
	if len(subs.writes) != 1 {
		t.Fatalf("snapshot writes = %d, want 1", len(subs.writes))
	}
	w := subs.writes[0]
	if w.userID != "u1" || w.providerEventID != "cancel:sub_x" || !w.snapshot.CancelAtPeriodEnd || w.snapshot.PendingPayment != nil ||
		w.snapshot.OpenInvoice != nil || w.snapshot.ProductType != domain.ProductSubscription || w.snapshot.Status != domain.StatusTrialing {
		t.Fatalf("stored snapshot = %+v", w)
	}
	pub := bus.Published()
	if len(pub) != 1 || pub[0].Kind != event.KindSubscriptionCanceling {
		t.Fatalf("published = %+v", pub)
	}
}

// The customer pays the pending invoice while it is being voided (the void
// finds it paid and skips it). The read after the void shows the update
// went through, so nothing is canceled, stored or published and the caller
// gets the pending-change conflict (the client reloads).
func TestCancel_PendingPaymentPaidDuringVoidIsAConflict(t *testing.T) {
	before := pendingTrial()
	paidTrialEnd := func() *domain.SubscriptionSnapshot {
		s := discarded(before)
		now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
		end := now.AddDate(0, 1, 0)
		s.Status, s.PeriodStart, s.PeriodEnd, s.TrialEnd = domain.StatusActive, &now, &end, &now
		return s
	}()
	paidUpgrade := func() *domain.SubscriptionSnapshot {
		s := discarded(before)
		s.Status = domain.StatusActive
		s.TrialEnd = nil
		s.ProviderPriceID, s.Plan = "price_premium_monthly", domain.PlanPremium
		return s
	}()
	activeBefore := func() *domain.SubscriptionSnapshot {
		s := *before
		s.Status = domain.StatusActive
		s.TrialEnd = nil
		return &s
	}()
	cycleReset := func() *domain.SubscriptionSnapshot {
		s := discarded(activeBefore)
		start := s.PeriodStart.Add(48 * time.Hour)
		s.PeriodStart = &start
		return s
	}()
	stillPending := func() *domain.SubscriptionSnapshot { s := *before; return &s }()
	scheduled := func() *domain.SubscriptionSnapshot {
		s := discarded(before)
		s.ScheduledChange = &domain.ScheduledChange{Plan: domain.PlanStarter}
		return s
	}()

	cases := []struct {
		name          string
		before, after *domain.SubscriptionSnapshot
	}{
		{"trial ended by the paid invoice", before, paidTrialEnd},
		{"upgrade applied by the paid invoice", activeBefore, paidUpgrade},
		{"billing cycle reset", activeBefore, cycleReset},
		{"payment still pending", before, stillPending},
		{"schedule appeared", before, scheduled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{tc.before, tc.after}}
			subs := &mockSubscriptionRepo{}
			bus := newMockBus()
			svc := NewSubscriptionService(prov, pendingCustomer(), bus).WithSubscriptions(subs)

			_, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
			if !errors.Is(err, domain.ErrPendingSubscriptionChange) {
				t.Fatalf("err = %v, want ErrPendingSubscriptionChange", err)
			}
			if prov.cancelCalls != 0 || len(subs.writes) != 0 || len(bus.Published()) != 0 {
				t.Fatalf("cancel calls = %d, writes = %d, published = %d", prov.cancelCalls, len(subs.writes), len(bus.Published()))
			}
			if got, want := prov.calls, []string{"get", "void:in_pending", "get"}; !equalStrings(got, want) {
				t.Fatalf("calls = %v, want %v", got, want)
			}
		})
	}
}

// A failed void or a failed read after it cancels nothing: the invoice may
// still be payable, or whether it was paid is unknown.
func TestCancel_PendingPaymentVoidOrReadFailureCancelsNothing(t *testing.T) {
	before := pendingTrial()
	voidErr := errors.New("stripe down")
	readErr := errors.New("read failed")
	for name, prov := range map[string]*scriptedProvider{
		"void fails": {mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{before}, voidErr: voidErr},
		"read fails": {mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{before}, readErrs: []error{nil, readErr}},
	} {
		t.Run(name, func(t *testing.T) {
			subs := &mockSubscriptionRepo{}
			svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus()).WithSubscriptions(subs)
			_, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
			if !errors.Is(err, voidErr) && !errors.Is(err, readErr) {
				t.Fatalf("err = %v", err)
			}
			if errors.Is(err, domain.ErrPendingSubscriptionChange) {
				t.Fatalf("an infrastructure failure must not look like a conflict: %v", err)
			}
			if prov.cancelCalls != 0 || len(subs.writes) != 0 {
				t.Fatalf("cancel calls = %d, writes = %d", prov.cancelCalls, len(subs.writes))
			}
		})
	}
}

// A pending payment whose invoice is not open any more (paid or voided
// between the reads) voids nothing; the read after it decides.
func TestCancel_PendingPaymentWithoutOpenInvoiceVoidsNothing(t *testing.T) {
	before := pendingTrial()
	before.OpenInvoice = nil
	prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{before}}
	svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus())
	if _, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd); !errors.Is(err, domain.ErrPendingSubscriptionChange) {
		t.Fatalf("err = %v", err)
	}
	if got, want := prov.calls, []string{"get", "get"}; !equalStrings(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

// A provider that cannot void invoices keeps refusing to cancel a
// subscription with a pending payment.
func TestCancel_PendingPaymentWithoutVoiderIsRefused(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = pendingTrial()
	svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus())
	if _, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd); !errors.Is(err, domain.ErrPendingSubscriptionChange) {
		t.Fatalf("err = %v", err)
	}
	if prov.cancelCalls != 0 {
		t.Fatal("unexpected provider cancellation")
	}
}

// A scheduled change still blocks cancellation and voids nothing.
func TestCancel_ScheduledChangeStillBlocks(t *testing.T) {
	s := discarded(pendingTrial())
	s.Status = domain.StatusActive
	s.ScheduledChange = &domain.ScheduledChange{Plan: domain.PlanStarter}
	prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{s}}
	svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus())
	if _, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd); !errors.Is(err, domain.ErrPendingSubscriptionChange) {
		t.Fatalf("err = %v", err)
	}
	if got, want := prov.calls, []string{"get"}; !equalStrings(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

// An ordinary cancellation also stores the subscription read back after it.
func TestCancel_StoresSnapshotAfterCancellation(t *testing.T) {
	active := discarded(pendingTrial())
	active.Status = domain.StatusActive
	active.TrialEnd = nil
	prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{active, canceledAtPeriodEnd(active)}}
	subs := &mockSubscriptionRepo{}
	svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus()).WithSubscriptions(subs)

	if _, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got, want := prov.calls, []string{"get", "cancel", "get"}; !equalStrings(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if len(subs.writes) != 1 || !subs.writes[0].snapshot.CancelAtPeriodEnd || subs.writes[0].providerEventID != "cancel:sub_x" ||
		subs.writes[0].snapshot.ProductType != domain.ProductSubscription {
		t.Fatalf("writes = %+v", subs.writes)
	}
}

// The cancellation already happened at the provider when storing fails; the
// error is returned so the caller retries (a repeated cancel is harmless).
func TestCancel_ReturnsSnapshotStoreError(t *testing.T) {
	active := discarded(pendingTrial())
	active.Status = domain.StatusActive
	prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{active}}
	subs := &mockSubscriptionRepo{err: errors.New("db down")}
	bus := newMockBus()
	svc := NewSubscriptionService(prov, pendingCustomer(), bus).WithSubscriptions(subs)
	if _, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd); !errors.Is(err, subs.err) {
		t.Fatalf("err = %v, want store error", err)
	}
	if len(bus.Published()) != 0 {
		t.Fatal("published despite store failure")
	}
}

// When the read after the cancellation fails, nothing is stored (a stub
// would overwrite the stored subscription) and the cancellation succeeds.
func TestCancel_ReadFailureAfterCancellationStoresNothing(t *testing.T) {
	active := discarded(pendingTrial())
	active.Status = domain.StatusActive
	prov := &scriptedProvider{mockProvider: newMockProvider(), reads: []*domain.SubscriptionSnapshot{active}, readErrs: []error{nil, errors.New("read failed")}}
	subs := &mockSubscriptionRepo{}
	bus := newMockBus()
	svc := NewSubscriptionService(prov, pendingCustomer(), bus).WithSubscriptions(subs)
	res, err := svc.Cancel(context.Background(), "u1", domain.CancelAtPeriodEnd)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if prov.cancelCalls != 1 || len(subs.writes) != 0 || res.Snapshot == nil || res.Snapshot.ProviderSubscriptionID != "sub_x" || len(bus.Published()) != 1 {
		t.Fatalf("cancel calls = %d, writes = %d, result = %+v", prov.cancelCalls, len(subs.writes), res)
	}
}

// Resume is refused while a payment is pending (the client offers no resume
// then; this is the server-side guard).
func TestReactivate_RefusesPendingPayment(t *testing.T) {
	s := canceledAtPeriodEnd(pendingTrial())
	s.PendingPayment = &domain.PendingPayment{AmountDue: 4900}
	prov := newMockProvider()
	prov.subSnapshot = s
	svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus())
	if _, err := svc.Reactivate(context.Background(), "u1"); !errors.Is(err, domain.ErrPendingSubscriptionChange) {
		t.Fatalf("err = %v, want ErrPendingSubscriptionChange", err)
	}
	if prov.reactivateCalls != 0 {
		t.Fatal("unexpected provider reactivation")
	}
}

// Resume stores the subscription read back too, so a cancellation stored by
// Cancel is replaced at once instead of waiting for (and possibly outranking)
// the resume webhook.
func TestReactivate_StoresSnapshot(t *testing.T) {
	prov := newMockProvider()
	prov.subSnapshot = canceledAtPeriodEnd(pendingTrial())
	subs := &mockSubscriptionRepo{}
	svc := NewSubscriptionService(prov, pendingCustomer(), newMockBus()).WithSubscriptions(subs)
	if _, err := svc.Reactivate(context.Background(), "u1"); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	if len(subs.writes) != 1 || subs.writes[0].snapshot.CancelAtPeriodEnd || subs.writes[0].providerEventID != "reactivate:sub_x" ||
		subs.writes[0].snapshot.ProductType != domain.ProductSubscription {
		t.Fatalf("writes = %+v", subs.writes)
	}
	subs.err = errors.New("db down")
	prov.subSnapshot = canceledAtPeriodEnd(pendingTrial())
	if _, err := svc.Reactivate(context.Background(), "u1"); !errors.Is(err, subs.err) {
		t.Fatalf("err = %v, want store error", err)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
