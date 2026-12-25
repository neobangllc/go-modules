package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	"github.com/brizenchi/go-modules/modules/billing/port"
)

// WebhookService is the entry point for provider webhook deliveries.
//
// Flow:
//  1. provider.VerifyAndParseWebhook  → verify signature, parse, derive events
//  2. repo.CreateIfAbsent             → idempotency: insert event row by unique
//     (provider, provider_event_id). On duplicate,
//     skip processing.
//  3. resolver.Resolve                → fill UserID for each envelope when missing
//  4. subs.UpsertSnapshot             → update the canonical read model only
//     when this snapshot is not stale
//  5. bus.Publish                     → dispatch every unprocessed domain event
//     to listeners, even when its snapshot was stale
//  6. repo.MarkProcessed              → mark the event row as handled
//
// On any error after a successful CreateIfAbsent insert we return the error
// without marking processed. A later provider retry finds the unprocessed row
// and runs it again. Every listener must therefore use an idempotency key for
// externally visible side effects. Stateful listeners must also use OccurredAt
// or query the canonical subscription because provider delivery order is not
// guaranteed.
type WebhookService struct {
	provider     port.Provider
	repo         port.BillingEventRepository
	subs         port.SubscriptionRepository
	resolver     port.UserResolver
	bus          port.EventBus
	reservations port.CheckoutReservationRepository
	customers    port.CustomerStore
}

// WithCustomers enables retirement of an existing recurring subscription after
// a verified Lifetime purchase. Configure before serving webhook requests.
func (s *WebhookService) WithCustomers(customers port.CustomerStore) *WebhookService {
	s.customers = customers
	return s
}

func NewWebhookService(p port.Provider, r port.BillingEventRepository, sr port.SubscriptionRepository, ur port.UserResolver, b port.EventBus, reservationRepos ...port.CheckoutReservationRepository) *WebhookService {
	var reservations port.CheckoutReservationRepository
	if len(reservationRepos) > 0 {
		reservations = reservationRepos[0]
	}
	return &WebhookService{provider: p, repo: r, subs: sr, resolver: ur, bus: b, reservations: reservations}
}

// ProcessResult summarizes what Process did. It's primarily for logging/responses.
type ProcessResult struct {
	ProviderEventID string
	Type            string
	Duplicate       bool
}

// Process verifies a webhook payload and dispatches the resulting events.
func (s *WebhookService) Process(ctx context.Context, payload []byte, signature string) (*ProcessResult, error) {
	var parsed *port.WebhookParseResult
	var err error
	if provider, ok := s.provider.(port.ContextWebhookParser); ok {
		parsed, err = provider.VerifyAndParseWebhookContext(ctx, payload, signature)
	} else {
		parsed, err = s.provider.VerifyAndParseWebhook(payload, signature)
	}
	if err != nil {
		return nil, err
	}

	return s.processParsed(ctx, parsed)
}

// Replay retrieves the original event from the provider; never accepts unsigned payloads.
func (s *WebhookService) Replay(ctx context.Context, id string) (*ProcessResult, error) {
	provider, ok := s.provider.(port.EventRetriever)
	if !ok {
		return nil, domain.ErrInvalidInput
	}
	parsed, err := provider.RetrieveEvent(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.processParsed(ctx, parsed)
}

func (s *WebhookService) processParsed(ctx context.Context, parsed *port.WebhookParseResult) (*ProcessResult, error) {
	if parsed == nil || parsed.ProviderEventID == "" {
		return nil, domain.ErrInvalidInput
	}
	var err error

	resolvedUserID := parsed.UserHint.UserID
	if resolvedUserID == "" && s.resolver != nil {
		if uid, err := s.resolver.Resolve(ctx, parsed.UserHint); err == nil {
			resolvedUserID = uid
		}
	}

	row := &domain.BillingEvent{
		UserID:          resolvedUserID,
		Provider:        s.provider.Name(),
		ProviderEventID: parsed.ProviderEventID,
		EventType:       parsed.Type,
		Payload:         json.RawMessage(parsed.RawPayload),
	}
	stored, inserted, err := s.repo.CreateIfAbsent(ctx, row)
	if err != nil {
		return nil, err
	}
	if !inserted && stored.Processed {
		slog.InfoContext(ctx, "billing: skip duplicate webhook",
			"provider", s.provider.Name(),
			"event_id", parsed.ProviderEventID,
			"type", parsed.Type,
		)
		return &ProcessResult{
			ProviderEventID: parsed.ProviderEventID,
			Type:            parsed.Type,
			Duplicate:       true,
		}, nil
	}

	if parsed.ReleaseCheckoutReservation {
		if s.reservations == nil {
			return nil, fmt.Errorf("billing: checkout reservation repository required to release terminal session")
		}
		reservationID := strings.TrimSpace(parsed.CheckoutReservationID)
		sessionID := strings.TrimSpace(parsed.CheckoutSessionID)
		if reservationID == "" && sessionID == "" {
			return nil, fmt.Errorf("billing: terminal checkout event missing reservation and session ids")
		}
		var releaseErr error
		if reservationID != "" {
			_, releaseErr = s.reservations.ReleaseCheckoutReservationByReservationID(ctx, s.provider.Name(), reservationID)
		} else {
			_, releaseErr = s.reservations.ReleaseCheckoutReservation(ctx, s.provider.Name(), sessionID)
		}
		if releaseErr != nil {
			return nil, fmt.Errorf("billing: release terminal checkout reservation: %w", releaseErr)
		}
	} else if parsed.CheckoutSessionID != "" && parsed.CheckoutSubscriptionID != "" && s.reservations != nil {
		if err := s.reservations.LinkCheckoutSubscription(ctx, s.provider.Name(), parsed.CheckoutSessionID, parsed.CheckoutSubscriptionID); err != nil {
			return nil, fmt.Errorf("billing: link checkout reservation subscription: %w", err)
		}
	}

	for _, env := range parsed.Envelopes {
		if env.UserID == "" {
			env.UserID = resolvedUserID
		}
		if env.Provider == "" {
			env.Provider = s.provider.Name()
		}
		if env.ProviderEventID == "" {
			env.ProviderEventID = parsed.ProviderEventID
		}
		if err := s.retireRecurringForLifetime(ctx, env); err != nil {
			return nil, err
		}
		snapshotApplied, err := s.persistSubscriptionSnapshot(ctx, env)
		if err != nil {
			return nil, err
		}
		if !snapshotApplied {
			slog.InfoContext(ctx, "billing: ignore stale subscription snapshot",
				"provider", env.Provider,
				"event_id", env.ProviderEventID,
				"kind", env.Kind,
				"user_id", env.UserID,
			)
		}
		if snapshotApplied && s.reservations != nil {
			if subID := terminalSubscriptionID(env); subID != "" {
				if _, err := s.reservations.ReleaseCheckoutReservationBySubscription(ctx, env.Provider, subID); err != nil {
					return nil, fmt.Errorf("billing: release terminal checkout reservation: %w", err)
				}
			}
		}
		if err := s.bus.Publish(ctx, env); err != nil {
			return nil, fmt.Errorf("billing: publish %s: %w", env.Kind, err)
		}
		if err := s.voidEndedSubscriptionInvoices(ctx, env); err != nil {
			return nil, err
		}
	}

	if err := s.syncPaymentMethod(ctx, parsed); err != nil {
		return nil, err
	}

	if err := s.repo.MarkProcessed(ctx, s.provider.Name(), parsed.ProviderEventID); err != nil {
		return nil, err
	}

	return &ProcessResult{
		ProviderEventID: parsed.ProviderEventID,
		Type:            parsed.Type,
	}, nil
}

// voidEndedSubscriptionInvoices voids the open invoices of a subscription
// the provider reports as ended (customer.subscription.deleted). An unpaid
// invoice of an ended subscription must not stay payable: paying it would
// neither restore the subscription nor grant anything. Stripe cancels a
// subscription after the last failed retry without voiding its invoice.
// An immediate cancellation voids the same invoices; the provider treats an
// invoice that is already void as done. A failure leaves the event
// unprocessed, so the provider's retry voids them.
func (s *WebhookService) voidEndedSubscriptionInvoices(ctx context.Context, env event.Envelope) error {
	if env.Kind != event.KindSubscriptionCanceled {
		return nil
	}
	voider, ok := s.provider.(port.InvoiceVoider)
	if !ok {
		return nil
	}
	payload, ok := env.Payload.(event.SubscriptionCanceled)
	if !ok {
		return nil
	}
	subID := strings.TrimSpace(payload.ProviderSubscriptionID)
	if subID == "" {
		subID = strings.TrimSpace(payload.Snapshot.ProviderSubscriptionID)
	}
	if subID == "" {
		return nil
	}
	if _, err := voider.VoidOpenInvoices(ctx, subID); err != nil {
		return fmt.Errorf("billing: void open invoices of ended subscription: %w", err)
	}
	return nil
}

// syncPaymentMethod keeps the card a subscription is charged with equal to
// the card the customer last paid with or chose (port.PaymentMethodSyncer).
//
// Turning on "save the paying card" is best effort: these events
// (subscription created, failed invoice) carry the subscription state the
// host must record even while the provider API is unreachable, and the
// setting is applied again before every charge the module starts (end trial,
// plan change) and on the next failed invoice. Copying a changed customer
// card has no other trigger, so its failure leaves the event unprocessed for
// the provider's retry.
func (s *WebhookService) syncPaymentMethod(ctx context.Context, parsed *port.WebhookParseResult) error {
	syncer, ok := s.provider.(port.PaymentMethodSyncer)
	if !ok {
		return nil
	}
	if subID := strings.TrimSpace(parsed.SavePaymentMethodSubscriptionID); subID != "" {
		if err := syncer.EnsureSubscriptionSavesPaymentMethod(ctx, subID); err != nil {
			slog.WarnContext(ctx, "billing: could not make subscription save the paying card",
				"provider", s.provider.Name(),
				"event_id", parsed.ProviderEventID,
				"subscription_id", subID,
				"error", err,
			)
		}
	}
	if customerID := strings.TrimSpace(parsed.DefaultPaymentMethodChangedCustomerID); customerID != "" {
		if _, err := syncer.SyncCustomerDefaultPaymentMethod(ctx, customerID); err != nil {
			return fmt.Errorf("billing: copy customer default card to subscriptions: %w", err)
		}
	}
	return nil
}

func (s *WebhookService) retireRecurringForLifetime(ctx context.Context, env event.Envelope) error {
	activation, ok := env.Payload.(event.SubscriptionActivated)
	if !ok || env.Kind != event.KindSubscriptionActivated || activation.Snapshot.ProductType != domain.ProductLifetime ||
		activation.Snapshot.Plan != domain.PlanLifetime || activation.Snapshot.Status != domain.StatusActive || s.customers == nil {
		return nil
	}
	customer, err := s.customers.LoadCustomer(ctx, env.UserID)
	if err != nil {
		return fmt.Errorf("billing: load customer for lifetime replacement: %w", err)
	}
	if customerLifetimePlan(customer) || customer.ProviderSubscriptionID == "" || subscriptionStatusEnded(customer.SubscriptionStatus) {
		return nil
	}
	if customer.UserID != env.UserID || customer.ProviderCustomerID == "" || customer.ProviderCustomerID != activation.Snapshot.ProviderCustomerID {
		return fmt.Errorf("%w: lifetime customer mismatch", domain.ErrInvalidInput)
	}
	provider, ok := s.provider.(port.LifetimeSubscriptionRetirer)
	if !ok {
		return fmt.Errorf("billing: provider cannot retire recurring subscription for lifetime")
	}
	if err := provider.RetireSubscriptionForLifetime(ctx, customer.ProviderSubscriptionID, customer.ProviderCustomerID); err != nil {
		return fmt.Errorf("billing: retire recurring subscription for lifetime: %w", err)
	}
	return nil
}

func terminalSubscriptionID(env event.Envelope) string {
	var snapshot domain.SubscriptionSnapshot
	switch payload := env.Payload.(type) {
	case event.SubscriptionCanceled:
		snapshot = payload.Snapshot
		if snapshot.ProviderSubscriptionID == "" {
			snapshot.ProviderSubscriptionID = payload.ProviderSubscriptionID
		}
	case event.SubscriptionUpdated:
		snapshot = payload.Snapshot
	default:
		return ""
	}
	if snapshot.Status != domain.StatusCanceled && snapshot.Status != domain.StatusIncompleteExpired {
		return ""
	}
	return strings.TrimSpace(snapshot.ProviderSubscriptionID)
}

func (s *WebhookService) persistSubscriptionSnapshot(ctx context.Context, env event.Envelope) (bool, error) {
	if s.subs == nil {
		return true, nil
	}
	var snapshot *domain.SubscriptionSnapshot
	switch payload := env.Payload.(type) {
	case event.SubscriptionActivated:
		snapshot = &payload.Snapshot
	case event.SubscriptionRenewed:
		// Invoice payloads are payment facts, not authoritative subscription
		// snapshots (they do not carry cancellation flags and can omit fields).
		// customer.subscription.* events own the canonical read model.
		return true, nil
	case event.SubscriptionUpdated:
		snapshot = &payload.Snapshot
	case event.SubscriptionCanceling:
		snapshot = &payload.Snapshot
	case event.SubscriptionReactivated:
		snapshot = &payload.Snapshot
	case event.TrialConverted:
		snapshot = &payload.Snapshot
	case event.SubscriptionCanceled:
		if payload.Snapshot.ProviderSubscriptionID != "" {
			snapshot = &payload.Snapshot
		}
	}
	if snapshot == nil {
		return true, nil
	}
	if env.UserID == "" {
		return false, fmt.Errorf("billing: user_id required to persist %s snapshot", env.Kind)
	}
	if env.OccurredAt.IsZero() {
		return false, fmt.Errorf("billing: occurred_at required to persist %s snapshot", env.Kind)
	}
	applied, err := s.subs.UpsertSnapshot(ctx, env.UserID, env.Provider, *snapshot, env.OccurredAt, env.ProviderEventID)
	if err != nil {
		return false, fmt.Errorf("billing: persist %s snapshot: %w", env.Kind, err)
	}
	if !applied {
		repaired, repairErr := s.repairMissingPeriodEnd(ctx, env, *snapshot)
		if repairErr != nil {
			slog.WarnContext(ctx, "billing: repair incomplete subscription snapshot failed",
				"provider", env.Provider,
				"subscription_id", snapshot.ProviderSubscriptionID,
				"event_id", env.ProviderEventID,
				"error", repairErr,
			)
		} else if repaired {
			return true, nil
		}
	}
	return applied, nil
}

// repairMissingPeriodEnd fills missing period dates when a stale event arrives
// for a subscription whose stored snapshot lacks PeriodEnd (e.g. a checkout
// fallback was persisted before customer.subscription.* arrived). It refreshes
// live from the provider first, falling back to filling only missing dates from
// the incoming event without regressing newer status or plan fields.
func (s *WebhookService) repairMissingPeriodEnd(ctx context.Context, env event.Envelope, incoming domain.SubscriptionSnapshot) (bool, error) {
	subID := strings.TrimSpace(incoming.ProviderSubscriptionID)
	if subID == "" || incoming.ProductType == domain.ProductLifetime || incoming.Plan == domain.PlanLifetime {
		return false, nil
	}
	reader, ok := s.subs.(port.SubscriptionReader)
	if !ok {
		return false, nil
	}
	existing, err := reader.FindByProviderSubscriptionID(ctx, subID)
	if err != nil || existing == nil {
		return false, nil
	}
	if existing.UserID != env.UserID || existing.Provider != env.Provider {
		return false, nil
	}
	if existing.PeriodEnd != nil || strings.EqualFold(strings.TrimSpace(existing.Plan), string(domain.PlanLifetime)) {
		return false, nil
	}

	nextVersionTime := func(base time.Time) time.Time {
		t := base.UTC()
		if existing.SnapshotOccurredAt != nil && !t.After(*existing.SnapshotOccurredAt) {
			t = existing.SnapshotOccurredAt.UTC().Add(time.Second)
		}
		if !existing.UpdatedAt.IsZero() && !t.After(existing.UpdatedAt) {
			t = existing.UpdatedAt.UTC().Add(time.Second)
		}
		return t
	}

	if s.provider != nil && s.provider.Enabled() {
		if live, err := s.provider.GetSubscription(ctx, subID); err == nil && live != nil && live.PeriodEnd != nil {
			if live.ProductType == "" && existing.ProductType != "" {
				live.ProductType = domain.ProductType(existing.ProductType)
			}
			return s.subs.UpsertSnapshot(ctx, env.UserID, env.Provider, *live, nextVersionTime(time.Now()), "refresh:"+subID)
		}
	}

	if incoming.PeriodEnd == nil {
		return false, nil
	}
	repaired := snapshotFromBillingRow(existing)
	if repaired.PeriodStart == nil {
		repaired.PeriodStart = incoming.PeriodStart
	}
	repaired.PeriodEnd = incoming.PeriodEnd
	if repaired.ProviderProductID == "" {
		repaired.ProviderProductID = incoming.ProviderProductID
	}
	if repaired.ProviderPriceID == "" {
		repaired.ProviderPriceID = incoming.ProviderPriceID
	}
	if repaired.ProviderCustomerID == "" {
		repaired.ProviderCustomerID = incoming.ProviderCustomerID
	}
	if !repaired.Interval.Valid() {
		repaired.Interval = incoming.Interval
	}
	if repaired.CancelAtPeriodEnd && repaired.CancelEffectiveAt == nil {
		if incoming.CancelEffectiveAt != nil {
			repaired.CancelEffectiveAt = incoming.CancelEffectiveAt
		} else {
			repaired.CancelEffectiveAt = incoming.PeriodEnd
		}
	}
	return s.subs.UpsertSnapshot(ctx, env.UserID, env.Provider, repaired, nextVersionTime(env.OccurredAt), env.ProviderEventID)
}

func snapshotFromBillingRow(row *domain.BillingSubscription) domain.SubscriptionSnapshot {
	return domain.SubscriptionSnapshot{
		ProviderSubscriptionID: row.ProviderSubscriptionID,
		ProviderCustomerID:     row.ProviderCustomerID,
		ProviderPriceID:        row.ProviderPriceID,
		ProviderProductID:      row.ProviderProductID,
		ProductType:            domain.ProductType(row.ProductType),
		Plan:                   domain.PlanType(row.Plan),
		Interval:               domain.BillingInterval(row.BillingInterval),
		Status:                 domain.SubscriptionStatus(row.Status),
		CancelAtPeriodEnd:      row.CancelAtPeriodEnd,
		PeriodStart:            row.PeriodStart,
		PeriodEnd:              row.PeriodEnd,
		CancelEffectiveAt:      row.CancelEffectiveAt,
	}
}

// IsSignatureError reports whether err originates from webhook signature verification.
// Useful for HTTP handlers to return 400 vs 500.
func IsSignatureError(err error) bool {
	return errors.Is(err, domain.ErrSignatureInvalid)
}
