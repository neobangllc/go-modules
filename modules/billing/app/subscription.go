package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	"github.com/brizenchi/go-modules/modules/billing/port"
)

// SubscriptionService handles user-initiated subscription mutations.
type SubscriptionService struct {
	provider   port.Provider
	customers  port.CustomerStore
	subs       port.SubscriptionRepository
	bus        port.EventBus
	returnURLs port.ReturnURLValidator
}

func NewSubscriptionService(p port.Provider, c port.CustomerStore, b port.EventBus, validators ...port.ReturnURLValidator) *SubscriptionService {
	var returnURLs port.ReturnURLValidator
	if len(validators) > 0 {
		returnURLs = validators[0]
	}
	return &SubscriptionService{provider: p, customers: c, bus: b, returnURLs: returnURLs}
}

// WithSubscriptions attaches the canonical subscription repository so
// synchronous mutations (such as EndTrial) persist updated snapshots
// immediately without waiting for asynchronous webhooks.
func (s *SubscriptionService) WithSubscriptions(subs port.SubscriptionRepository) *SubscriptionService {
	s.subs = subs
	return s
}

// CancelResult describes when a cancellation will take effect.
type CancelResult struct {
	ProviderSubscriptionID string
	// Mode is the requested mode, or domain.CancelImmediately when an unpaid
	// subscription was ended at once.
	Mode        domain.CancelMode
	EffectiveAt *time.Time
	// Snapshot is the subscription after the cancellation, when known.
	Snapshot *domain.SubscriptionSnapshot
}

// ChangeResult describes an in-place subscription mutation.
type ChangeResult struct {
	ProviderSubscriptionID string
	Snapshot               domain.SubscriptionSnapshot
	Mode                   domain.SubscriptionChangeMode
}

// Cancel schedules a cancellation. The subscription remains active until
// the effective time; a SubscriptionCanceling event is published so
// listeners can revoke benefits incrementally if desired.
//
// An unpaid subscription (past_due, or unpaid / payment_failed) has no paid
// period to keep, so it is ended at once instead: the provider cancels it and
// voids its open invoices so nothing more is charged, the canceled snapshot is
// stored, and SubscriptionCanceled is published. The requested mode is
// ignored in that case and the result's Mode is domain.CancelImmediately.
func (s *SubscriptionService) Cancel(ctx context.Context, userID string, mode domain.CancelMode) (*CancelResult, error) {
	userID = strings.TrimSpace(userID)
	if !mode.Valid() {
		return nil, domain.ErrInvalidCancelMode
	}

	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return nil, err
	}
	subID := strings.TrimSpace(cust.ProviderSubscriptionID)
	if subID == "" {
		return nil, domain.ErrNoActiveSubscription
	}

	current, err := s.provider.GetSubscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if current != nil && subscriptionUnpaid(current.Status) {
		if canceler, ok := s.provider.(port.ImmediateCanceler); ok {
			return s.cancelNow(ctx, userID, cust, subID, canceler)
		}
	}
	if current != nil && (current.ScheduledChange != nil || current.PendingPayment != nil) {
		return nil, domain.ErrPendingSubscriptionChange
	}
	if err := s.provider.CancelSubscription(ctx, subID, mode); err != nil {
		return nil, err
	}

	var effectiveAt *time.Time
	if mode == domain.CancelIn3Days {
		t := time.Now().Add(3 * 24 * time.Hour).UTC()
		effectiveAt = &t
	}

	snap, _ := s.provider.GetSubscription(ctx, subID)
	if snap == nil {
		snap = &domain.SubscriptionSnapshot{ProviderSubscriptionID: subID, ProviderCustomerID: cust.ProviderCustomerID}
	}
	if effectiveAt == nil {
		effectiveAt = snap.CancelEffectiveAt
	}

	if err := s.bus.Publish(ctx, event.Envelope{
		Kind:       event.KindSubscriptionCanceling,
		UserID:     userID,
		Provider:   s.provider.Name(),
		OccurredAt: time.Now().UTC(),
		Payload: event.SubscriptionCanceling{
			Snapshot:    *snap,
			Mode:        mode,
			EffectiveAt: effectiveAt,
		},
	}); err != nil {
		return nil, fmt.Errorf("billing: publish subscription canceling event: %w", err)
	}

	return &CancelResult{
		ProviderSubscriptionID: subID,
		Mode:                   mode,
		EffectiveAt:            effectiveAt,
		Snapshot:               snap,
	}, nil
}

// subscriptionUnpaid reports a subscription whose current period was never
// paid: Stripe is retrying (past_due) or has given up (unpaid).
func subscriptionUnpaid(status domain.SubscriptionStatus) bool {
	return status == domain.StatusPastDue || status == domain.StatusPaymentFailed
}

func (s *SubscriptionService) cancelNow(ctx context.Context, userID string, cust port.Customer, subID string, canceler port.ImmediateCanceler) (*CancelResult, error) {
	snap, err := canceler.CancelSubscriptionNow(ctx, subID)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		snap = &domain.SubscriptionSnapshot{ProviderSubscriptionID: subID, ProviderCustomerID: cust.ProviderCustomerID}
	}
	snap.Status = domain.StatusCanceled
	if snap.ProviderSubscriptionID == "" {
		snap.ProviderSubscriptionID = subID
	}
	if snap.ProviderCustomerID == "" {
		snap.ProviderCustomerID = cust.ProviderCustomerID
	}
	if snap.ProductType == "" {
		snap.ProductType = domain.ProductSubscription
	}
	now := time.Now().UTC()
	eventID := "cancel_now:" + subID
	if s.subs != nil {
		if _, err := s.subs.UpsertSnapshot(ctx, userID, s.provider.Name(), *snap, now, eventID); err != nil {
			return nil, fmt.Errorf("billing: persist canceled snapshot: %w", err)
		}
	}
	if err := s.bus.Publish(ctx, event.Envelope{
		Kind:            event.KindSubscriptionCanceled,
		UserID:          userID,
		Provider:        s.provider.Name(),
		ProviderEventID: eventID,
		OccurredAt:      now,
		Payload: event.SubscriptionCanceled{
			ProviderSubscriptionID: subID,
			ProviderCustomerID:     snap.ProviderCustomerID,
			Snapshot:               *snap,
		},
	}); err != nil {
		return nil, fmt.Errorf("billing: publish subscription canceled event: %w", err)
	}
	return &CancelResult{
		ProviderSubscriptionID: subID,
		Mode:                   domain.CancelImmediately,
		EffectiveAt:            &now,
		Snapshot:               snap,
	}, nil
}

// Change switches the user onto another paid subscription price.
//
// Policy:
//   - paid upgrades (same-interval or cross-interval) and monthly->yearly switches
//     apply immediately and reset the billing cycle, crediting unused time and
//     keeping the update pending if payment is incomplete
//   - trial changes apply immediately while preserving the original trial end
//   - downgrades and yearly->monthly switches take effect at period end
func (s *SubscriptionService) Change(ctx context.Context, userID string, in domain.SubscriptionChangeInput) (*ChangeResult, error) {
	userID = strings.TrimSpace(userID)
	if !in.Plan.Valid() || in.Plan == domain.PlanFree || in.Plan == domain.PlanLifetime {
		return nil, fmt.Errorf("%w: paid plan required", domain.ErrInvalidInput)
	}
	if !in.Interval.Valid() {
		return nil, fmt.Errorf("%w: billing interval required", domain.ErrInvalidInput)
	}

	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return nil, err
	}
	subID := strings.TrimSpace(cust.ProviderSubscriptionID)
	if subID == "" {
		return nil, domain.ErrNoActiveSubscription
	}

	current, err := s.provider.GetSubscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if current != nil && subscriptionStatusEnded(current.Status) {
		return nil, domain.ErrNoActiveSubscription
	}
	if current != nil && (current.PendingPayment != nil || current.ScheduledChange != nil || current.CancelAtPeriodEnd || current.CancelEffectiveAt != nil) {
		return nil, domain.ErrPendingSubscriptionChange
	}
	mode := resolveChangeMode(current, in)
	in.Mode = mode

	var snap *domain.SubscriptionSnapshot
	switch mode {
	case domain.ChangeModePeriodEnd:
		snap, err = s.provider.ScheduleSubscriptionChange(ctx, subID, in)
	default:
		snap, err = s.provider.ChangeSubscription(ctx, subID, in)
	}
	if err != nil {
		return nil, err
	}
	if snap == nil {
		snap = &domain.SubscriptionSnapshot{ProviderSubscriptionID: subID}
	}

	if err := s.bus.Publish(ctx, event.Envelope{
		Kind:       event.KindSubscriptionUpdated,
		UserID:     userID,
		Provider:   s.provider.Name(),
		OccurredAt: time.Now().UTC(),
		Payload:    event.SubscriptionUpdated{Snapshot: *snap},
	}); err != nil {
		return nil, fmt.Errorf("billing: publish subscription updated event: %w", err)
	}

	return &ChangeResult{
		ProviderSubscriptionID: subID,
		Snapshot:               *snap,
		Mode:                   mode,
	}, nil
}

// Reactivate clears a pending cancellation.
func (s *SubscriptionService) Reactivate(ctx context.Context, userID string) (string, error) {
	userID = strings.TrimSpace(userID)
	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return "", err
	}
	subID := strings.TrimSpace(cust.ProviderSubscriptionID)
	if subID == "" {
		return "", domain.ErrNoSubscriptionToReactive
	}
	current, err := s.provider.GetSubscription(ctx, subID)
	if err != nil {
		return "", err
	}
	if current == nil || !subscriptionCanReactivate(*current, time.Now().UTC()) {
		return "", domain.ErrNoSubscriptionToReactive
	}
	if err := s.provider.ReactivateSubscription(ctx, subID); err != nil {
		return "", err
	}

	snap, _ := s.provider.GetSubscription(ctx, subID)
	if snap == nil {
		snap = &domain.SubscriptionSnapshot{ProviderSubscriptionID: subID, ProviderCustomerID: cust.ProviderCustomerID, Status: domain.StatusActive}
	}

	if err := s.bus.Publish(ctx, event.Envelope{
		Kind:       event.KindSubscriptionReactivated,
		UserID:     userID,
		Provider:   s.provider.Name(),
		OccurredAt: time.Now().UTC(),
		Payload:    event.SubscriptionReactivated{Snapshot: *snap},
	}); err != nil {
		return "", fmt.Errorf("billing: publish subscription reactivated event: %w", err)
	}

	return subID, nil
}

func subscriptionCanReactivate(snapshot domain.SubscriptionSnapshot, now time.Time) bool {
	if snapshot.Status == domain.StatusCanceling {
		// Legacy snapshot value.
		return true
	}
	if snapshot.CancelAtPeriodEnd && (snapshot.Status == domain.StatusActive || snapshot.Status == domain.StatusTrialing) {
		return true
	}
	if snapshot.CancelEffectiveAt == nil || !snapshot.CancelEffectiveAt.After(now) {
		return false
	}
	switch snapshot.Status {
	case domain.StatusActive, domain.StatusTrialing, domain.StatusPastDue:
		// Stripe represents an explicit cancel_at timestamp as an otherwise
		// ongoing status plus a future cancellation deadline.
		return true
	default:
		return false
	}
}

// OpenBillingPortal returns a hosted self-serve billing management URL.
func (s *SubscriptionService) OpenBillingPortal(ctx context.Context, userID, returnURL string) (*domain.PortalSessionResult, error) {
	userID = strings.TrimSpace(userID)
	returnURL = strings.TrimSpace(returnURL)
	if returnURL == "" {
		return nil, fmt.Errorf("%w: return_url required", domain.ErrInvalidInput)
	}
	if err := validateReturnURL(s.returnURLs, returnURL); err != nil {
		return nil, err
	}

	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return nil, err
	}
	customerID := strings.TrimSpace(cust.ProviderCustomerID)
	if customerID == "" {
		return nil, domain.ErrNoBillingCustomer
	}
	return s.provider.CreateBillingPortalSession(ctx, customerID, returnURL)
}

// PreviewChange returns a user-facing preview of a plan or interval switch.
func (s *SubscriptionService) PreviewChange(ctx context.Context, userID string, in domain.SubscriptionPreviewInput) (*domain.SubscriptionPreview, error) {
	userID = strings.TrimSpace(userID)
	if !in.Plan.Valid() || in.Plan == domain.PlanFree || in.Plan == domain.PlanLifetime {
		return nil, fmt.Errorf("%w: paid plan required", domain.ErrInvalidInput)
	}
	if !in.Interval.Valid() {
		return nil, fmt.Errorf("%w: billing interval required", domain.ErrInvalidInput)
	}

	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cust.ProviderSubscriptionID) == "" {
		return &domain.SubscriptionPreview{
			Currency:        "usd",
			AmountDueNow:    0,
			TargetPlan:      in.Plan,
			TargetInterval:  in.Interval,
			Mode:            domain.ChangeModeImmediateResetCycle,
			ImmediateCharge: true,
			Message:         "new subscription will be created through checkout",
		}, nil
	}

	current, err := s.provider.GetSubscription(ctx, cust.ProviderSubscriptionID)
	if err != nil {
		return nil, err
	}
	in.Mode = resolvePreviewMode(current, in)
	return s.provider.PreviewSubscriptionChange(ctx, cust.ProviderCustomerID, cust.ProviderSubscriptionID, in)
}

func resolvePreviewMode(current *domain.SubscriptionSnapshot, in domain.SubscriptionPreviewInput) domain.SubscriptionChangeMode {
	return resolveChangeMode(current, domain.SubscriptionChangeInput(in))
}

func resolveChangeMode(current *domain.SubscriptionSnapshot, in domain.SubscriptionChangeInput) domain.SubscriptionChangeMode {
	if current == nil {
		return domain.ChangeModeImmediateProrated
	}
	// Trial selections apply now, but paid billing starts at the original trial end.
	if current.Status == domain.StatusTrialing {
		return domain.ChangeModeImmediateProrated
	}

	if rankPlan(in.Plan) < rankPlan(current.Plan) {
		return domain.ChangeModePeriodEnd
	}
	if rankPlan(in.Plan) > rankPlan(current.Plan) {
		return domain.ChangeModeImmediateResetCycle
	}
	// Monthly -> yearly should apply the annual commitment immediately.
	if current.Interval == domain.IntervalMonthly && in.Interval == domain.IntervalYearly {
		return domain.ChangeModeImmediateResetCycle
	}
	// Yearly -> monthly should not create partial-year refunds by default.
	if current.Interval == domain.IntervalYearly && in.Interval == domain.IntervalMonthly {
		return domain.ChangeModePeriodEnd
	}
	return domain.ChangeModeImmediateProrated
}

func rankPlan(plan domain.PlanType) int {
	switch plan {
	case domain.PlanStarter:
		return 1
	case domain.PlanPro:
		return 2
	case domain.PlanPremium:
		return 3
	default:
		return 0
	}
}

// CancelScheduledChange removes a future change, retaining the current plan.
func (s *SubscriptionService) CancelScheduledChange(ctx context.Context, userID string) error {
	customer, err := s.customers.LoadCustomer(ctx, strings.TrimSpace(userID))
	if err != nil {
		return err
	}
	if customer.ProviderSubscriptionID == "" {
		return domain.ErrInvalidInput
	}
	provider, ok := s.provider.(port.ScheduledChangeCanceler)
	if !ok {
		return domain.ErrInvalidInput
	}
	return provider.CancelScheduledChange(ctx, customer.ProviderSubscriptionID)
}

// EndTrial ends an active free trial immediately, triggers the first paid
// invoice, persists the resulting subscription snapshot, and emits either
// TrialConverted (on paid activation) or SubscriptionUpdated (on payment
// failure / authentication required).
func (s *SubscriptionService) EndTrial(ctx context.Context, userID string) (*domain.EndTrialResult, error) {
	userID = strings.TrimSpace(userID)
	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return nil, err
	}
	if customerLifetimePlan(cust) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	subID := strings.TrimSpace(cust.ProviderSubscriptionID)
	if subID == "" || subscriptionStatusEnded(cust.SubscriptionStatus) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	ender, ok := s.provider.(port.TrialEnder)
	if !ok {
		return nil, domain.ErrProviderDisabled
	}

	current, err := s.provider.GetSubscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if !isSnapshotTrialing(current, time.Now().UTC()) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	if current.ScheduledChange != nil || current.PendingPayment != nil {
		return nil, domain.ErrPendingSubscriptionChange
	}

	res, err := ender.EndTrialNow(ctx, subID)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("billing: provider returned empty end-trial result")
	}
	if res.ProviderSubscriptionID == "" {
		res.ProviderSubscriptionID = subID
	}
	if res.Snapshot.ProviderSubscriptionID == "" {
		res.Snapshot.ProviderSubscriptionID = res.ProviderSubscriptionID
	}
	if res.Snapshot.ProviderCustomerID == "" {
		res.Snapshot.ProviderCustomerID = cust.ProviderCustomerID
	}
	if res.Snapshot.ProductType == "" {
		res.Snapshot.ProductType = domain.ProductSubscription
	}

	now := time.Now().UTC()
	eventID := "end_trial:" + res.ProviderSubscriptionID
	if invoiceID := strings.TrimSpace(res.InvoiceID); invoiceID != "" {
		eventID = "end_trial:" + invoiceID
	}

	if s.subs != nil {
		if _, err := s.subs.UpsertSnapshot(ctx, userID, s.provider.Name(), res.Snapshot, now, eventID); err != nil {
			return nil, fmt.Errorf("billing: persist end-trial snapshot: %w", err)
		}
	}

	if res.PaymentStatus == domain.EndTrialPaymentPaid {
		if err := s.bus.Publish(ctx, event.Envelope{
			Kind:            event.KindTrialConverted,
			UserID:          userID,
			Provider:        s.provider.Name(),
			ProviderEventID: eventID,
			OccurredAt:      now,
			Payload: event.TrialConverted{
				Snapshot:   res.Snapshot,
				InvoiceID:  res.InvoiceID,
				AmountPaid: res.AmountPaid,
				Currency:   res.Currency,
			},
		}); err != nil {
			return nil, fmt.Errorf("billing: publish trial converted event: %w", err)
		}
	} else {
		if err := s.bus.Publish(ctx, event.Envelope{
			Kind:            event.KindSubscriptionUpdated,
			UserID:          userID,
			Provider:        s.provider.Name(),
			ProviderEventID: eventID,
			OccurredAt:      now,
			Payload:         event.SubscriptionUpdated{Snapshot: res.Snapshot},
		}); err != nil {
			return nil, fmt.Errorf("billing: publish subscription updated event: %w", err)
		}
	}

	return res, nil
}

// PreviewEndTrial returns the immediate invoice amount and next billing date
// if the user ends their active trial now.
func (s *SubscriptionService) PreviewEndTrial(ctx context.Context, userID string) (*domain.EndTrialPreview, error) {
	userID = strings.TrimSpace(userID)
	cust, err := s.customers.LoadCustomer(ctx, userID)
	if err != nil {
		return nil, err
	}
	if customerLifetimePlan(cust) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	subID := strings.TrimSpace(cust.ProviderSubscriptionID)
	if subID == "" || subscriptionStatusEnded(cust.SubscriptionStatus) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	ender, ok := s.provider.(port.TrialEnder)
	if !ok {
		return nil, domain.ErrProviderDisabled
	}

	current, err := s.provider.GetSubscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if !isSnapshotTrialing(current, time.Now().UTC()) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	if current.ScheduledChange != nil || current.PendingPayment != nil {
		return nil, domain.ErrPendingSubscriptionChange
	}

	preview, err := ender.PreviewEndTrial(ctx, cust.ProviderCustomerID, subID)
	if err != nil {
		return nil, err
	}
	if preview == nil {
		return nil, fmt.Errorf("billing: provider returned empty end-trial preview")
	}
	if preview.Plan == "" {
		preview.Plan = current.Plan
	}
	if !preview.Interval.Valid() {
		preview.Interval = current.Interval
	}
	if preview.CurrentTrialEnd == nil {
		if current.TrialEnd != nil {
			preview.CurrentTrialEnd = current.TrialEnd
		} else {
			preview.CurrentTrialEnd = current.PeriodEnd
		}
	}
	if preview.PeriodEnd == nil {
		preview.PeriodEnd = preview.NextBillingAt
	}
	if preview.NextBillingAt == nil {
		preview.NextBillingAt = preview.PeriodEnd
	}
	return preview, nil
}

func isSnapshotTrialing(snapshot *domain.SubscriptionSnapshot, now time.Time) bool {
	if snapshot == nil {
		return false
	}
	if snapshot.Status == domain.StatusTrialing {
		return true
	}
	// Legacy snapshots folded a trial with a pending cancellation into
	// StatusCanceling, so check its remaining trial end timestamp.
	return snapshot.Status == domain.StatusCanceling && snapshot.TrialEnd != nil && snapshot.TrialEnd.After(now)
}
