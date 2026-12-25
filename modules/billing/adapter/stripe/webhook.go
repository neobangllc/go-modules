package stripe

import (
	"context"
	"encoding/json"
	"fmt"
	providerevent "github.com/stripe/stripe-go/v76/event"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	"github.com/brizenchi/go-modules/modules/billing/port"
	stripesdk "github.com/stripe/stripe-go/v76"
	"github.com/stripe/stripe-go/v76/checkout/session"
	"github.com/stripe/stripe-go/v76/webhook"
)

// VerifyAndParseWebhook validates the signature and produces domain events.
//
// Returns nil envelopes for events the adapter does not translate. The caller
// (application layer) is still responsible for persisting the raw event for
// idempotency and audit.
func (p *Provider) VerifyAndParseWebhook(payload []byte, signature string) (*port.WebhookParseResult, error) {
	return p.VerifyAndParseWebhookContext(context.Background(), payload, signature)
}

func (p *Provider) VerifyAndParseWebhookContext(ctx context.Context, payload []byte, signature string) (*port.WebhookParseResult, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}

	ev, err := webhook.ConstructEventWithOptions(payload, signature, p.cfg.WebhookSecret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrSignatureInvalid, err)
	}

	return p.parseProviderEvent(ctx, ev, payload)
}

// RetrieveEvent replays only events retrieved from the authenticated provider API.
func (p *Provider) RetrieveEvent(ctx context.Context, id string) (*port.WebhookParseResult, error) {
	if !p.Enabled() {
		return nil, domain.ErrProviderDisabled
	}
	ev, err := providerevent.Get(id, &stripesdk.EventParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return nil, fmt.Errorf("stripe: retrieve event: %w", err)
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	return p.parseProviderEvent(ctx, *ev, payload)
}

func (p *Provider) parseProviderEvent(ctx context.Context, ev stripesdk.Event, payload []byte) (*port.WebhookParseResult, error) {
	var data map[string]any
	if err := json.Unmarshal(ev.Data.Raw, &data); err != nil {
		return nil, fmt.Errorf("stripe: parse event data: %w", err)
	}

	occurredAt := time.Unix(ev.Created, 0).UTC()
	hint := extractUserHint(data, string(ev.Type))

	out := &port.WebhookParseResult{
		ProviderEventID: ev.ID,
		Type:            string(ev.Type),
		UserHint:        hint,
		RawPayload:      append([]byte(nil), payload...),
	}
	if strings.HasPrefix(string(ev.Type), "checkout.session.") {
		out.CheckoutSessionID = getString(data, "id")
		out.CheckoutReservationID = getString(getMap(data, "metadata"), "checkout_reservation_id")
		out.CheckoutSubscriptionID = invoiceSubscriptionID(data)
		out.ReleaseCheckoutReservation = string(ev.Type) == "checkout.session.async_payment_failed" || string(ev.Type) == "checkout.session.expired"
	}

	switch string(ev.Type) {
	case "customer.subscription.created":
		// Fires for every new subscription, Checkout ones included. Skip the
		// provider call when the payload already shows nothing to do.
		if p.subscriptionPayloadNeedsSaveDefault(data) {
			out.SavePaymentMethodSubscriptionID = strings.TrimSpace(getString(data, "id"))
		}
	case "invoice.payment_failed":
		out.SavePaymentMethodSubscriptionID = invoiceSubscriptionID(data)
	case "customer.updated":
		if customerDefaultPaymentMethodChanged(ev.Data.PreviousAttributes) {
			out.DefaultPaymentMethodChangedCustomerID = strings.TrimSpace(getString(data, "id"))
		}
	}

	envs, err := p.translateEventContext(ctx, string(ev.Type), data, ev.Data.PreviousAttributes, ev.ID, occurredAt, hint)
	if err != nil {
		return nil, err
	}
	out.Envelopes = envs
	return out, nil
}

func (p *Provider) translateEventContext(ctx context.Context, evtType string, data map[string]any, prevAttrs map[string]any, evtID string, occurredAt time.Time, hint port.UserHint) ([]event.Envelope, error) {
	mk := func(kind event.Kind, payload any) event.Envelope {
		return event.Envelope{
			Kind:            kind,
			UserID:          hint.UserID, // app layer fills this in if empty via UserResolver
			Provider:        "stripe",
			ProviderEventID: evtID,
			OccurredAt:      occurredAt,
			Payload:         payload,
		}
	}

	switch evtType {
	case "refund.created", "refund.updated", "refund.failed", "charge.refund.updated":
		return []event.Envelope{mk(event.KindRefundUpdated, event.RefundUpdated{
			ProviderEventType:       evtType,
			ProviderRefundID:        getString(data, "id"),
			ProviderChargeID:        stripeObjectID(data, "charge"),
			ProviderPaymentIntentID: stripeObjectID(data, "payment_intent"),
			Status:                  getString(data, "status"),
			Reason:                  getString(data, "reason"),
			FailureReason:           getString(data, "failure_reason"),
			Amount:                  getInt64(data, "amount"),
			Currency:                getString(data, "currency"),
		})}, nil
	case "charge.refunded":
		return []event.Envelope{mk(event.KindChargeRefunded, event.ChargeRefunded{
			ProviderChargeID:        getString(data, "id"),
			ProviderPaymentIntentID: stripeObjectID(data, "payment_intent"),
			ProviderCustomerID:      stripeObjectID(data, "customer"),
			Amount:                  getInt64(data, "amount"),
			AmountRefunded:          getInt64(data, "amount_refunded"),
			FullyRefunded:           getBool(data, "refunded"),
			Currency:                getString(data, "currency"),
		})}, nil
	case "charge.dispute.created", "charge.dispute.updated", "charge.dispute.closed",
		"charge.dispute.funds_withdrawn", "charge.dispute.funds_reinstated":
		return []event.Envelope{mk(event.KindDisputeUpdated, event.DisputeUpdated{
			ProviderEventType:       evtType,
			ProviderDisputeID:       getString(data, "id"),
			ProviderChargeID:        stripeObjectID(data, "charge"),
			ProviderPaymentIntentID: stripeObjectID(data, "payment_intent"),
			Status:                  getString(data, "status"),
			Reason:                  getString(data, "reason"),
			Amount:                  getInt64(data, "amount"),
			Currency:                getString(data, "currency"),
		})}, nil
	case "checkout.session.completed":
		return p.onCheckoutCompletedContext(ctx, data, false, mk)
	case "checkout.session.async_payment_succeeded":
		return p.onCheckoutCompletedContext(ctx, data, true, mk)
	case "checkout.session.async_payment_failed":
		// No durable entitlement has been granted while the Session was unpaid,
		// so an asynchronous failure has nothing to revoke.
		return nil, nil
	case "checkout.session.expired":
		return nil, nil
	case "invoice.paid":
		return p.onInvoicePaid(data, mk), nil
	case "invoice.payment_failed":
		return []event.Envelope{mk(event.KindPaymentFailed, event.PaymentFailed{
			ProviderSubscriptionID: invoiceSubscriptionID(data),
			ProviderCustomerID:     getString(data, "customer"),
		})}, nil
	case "customer.subscription.created":
		snap := p.snapshotFromMap(data)
		return []event.Envelope{mk(event.KindSubscriptionUpdated, event.SubscriptionUpdated{Snapshot: *snap})}, nil
	case "customer.subscription.updated",
		"customer.subscription.pending_update_applied",
		"customer.subscription.pending_update_expired":
		return p.onSubscriptionUpdated(data, prevAttrs, mk), nil
	case "customer.subscription.deleted":
		snap := p.snapshotFromMap(data)
		snap.Status = domain.StatusCanceled
		return []event.Envelope{mk(event.KindSubscriptionCanceled, event.SubscriptionCanceled{
			ProviderSubscriptionID: getString(data, "id"),
			ProviderCustomerID:     getString(data, "customer"),
			Snapshot:               *snap,
		})}, nil
	}
	return nil, nil
}

func (p *Provider) onCheckoutCompleted(data map[string]any, asyncPaymentSucceeded bool, mk func(event.Kind, any) event.Envelope) ([]event.Envelope, error) {
	return p.onCheckoutCompletedContext(context.Background(), data, asyncPaymentSucceeded, mk)
}

func (p *Provider) onCheckoutCompletedContext(ctx context.Context, data map[string]any, asyncPaymentSucceeded bool, mk func(event.Kind, any) event.Envelope) ([]event.Envelope, error) {
	mode := getString(data, "mode")
	metadata := getMap(data, "metadata")
	productType := getString(metadata, "product_type")
	paymentStatus := strings.ToLower(strings.TrimSpace(getString(data, "payment_status")))
	trialDays, _ := strconv.ParseInt(strings.TrimSpace(getString(metadata, "trial_days")), 10, 64)
	isUnpaidTrialStart := domain.ProductType(productType) == domain.ProductSubscription && trialDays > 0 && paymentStatus == "no_payment_required"
	if !asyncPaymentSucceeded && paymentStatus != "paid" && !isUnpaidTrialStart {
		// Checkout completion is not proof that funds settled. This applies to
		// one-time purchases and to the first invoice of non-trial subscriptions.
		// Trial Checkouts report no_payment_required and continue below as trialing.
		return nil, nil
	}

	priceID := strings.TrimSpace(getString(metadata, "price_id"))
	switch domain.ProductType(productType) {
	case domain.ProductLifetime:
		if mode != "payment" {
			return nil, fmt.Errorf("%w: lifetime checkout must use payment mode", domain.ErrInvalidInput)
		}
		if priceID == "" || priceID != strings.TrimSpace(p.cfg.LifetimePriceID) {
			return nil, fmt.Errorf("%w: unconfigured lifetime price", domain.ErrInvalidPriceID)
		}
		return []event.Envelope{mk(event.KindSubscriptionActivated, event.SubscriptionActivated{
			Snapshot: domain.SubscriptionSnapshot{
				ProviderCustomerID: getString(data, "customer"),
				ProviderPriceID:    priceID,
				ProductType:        domain.ProductLifetime,
				Plan:               domain.PlanLifetime,
				Status:             domain.StatusActive,
			},
		})}, nil
	case domain.ProductCredits:
		if mode != "payment" {
			return nil, fmt.Errorf("%w: credits checkout must use payment mode", domain.ErrInvalidInput)
		}
		if !p.cfg.IsCreditsPriceID(priceID) {
			return nil, fmt.Errorf("%w: unconfigured credits price", domain.ErrInvalidPriceID)
		}
		quantity, err := p.extractCheckoutQuantityContext(ctx, data, priceID)
		if err != nil {
			return nil, err
		}
		if quantity < 1 || quantity > 100 {
			return nil, fmt.Errorf("%w: credits quantity must be between 1 and 100", domain.ErrInvalidInput)
		}
		creditsPerUnit := p.cfg.CreditsPerUnit
		if creditsPerUnit <= 0 || creditsPerUnit > math.MaxInt64/quantity {
			return nil, fmt.Errorf("%w: invalid credits_per_unit", domain.ErrInvalidInput)
		}
		return []event.Envelope{mk(event.KindCreditsPurchased, event.CreditsPurchased{
			CheckoutSessionID: getString(data, "id"),
			Quantity:          quantity,
			CreditsPerUnit:    creditsPerUnit,
			TotalCredits:      quantity * creditsPerUnit,
			PriceID:           priceID,
		})}, nil
	case domain.ProductSubscription:
		if mode != "subscription" {
			return nil, fmt.Errorf("%w: subscription checkout must use subscription mode", domain.ErrInvalidInput)
		}
	default:
		// Other Checkout Sessions may legitimately share the Stripe account.
		// Without billing-owned product metadata they must never grant an
		// entitlement in this module.
		return nil, nil
	}

	// Subscription checkout — prefer a complete subscription snapshot (either
	// expanded on the session payload or fetched live via GetSubscription) so
	// PeriodStart, PeriodEnd, and cancellation flags are populated immediately.
	// Fall back to the payload-derived snapshot if fetching fails.
	snap := domain.SubscriptionSnapshot{
		ProviderSubscriptionID: invoiceSubscriptionID(data),
		ProviderCustomerID:     getString(data, "customer"),
		ProviderPriceID:        priceID,
		ProductType:            domain.ProductSubscription,
	}
	snap.Plan, snap.Interval = p.cfg.PlanForPrice(priceID)
	if priceID == "" || snap.Plan == domain.PlanFree || !snap.Interval.Valid() {
		return nil, fmt.Errorf("%w: unconfigured subscription price", domain.ErrInvalidPriceID)
	}
	snap.Status = domain.StatusActive
	if trialDays > 0 {
		snap.Status = domain.StatusTrialing
	}
	if expanded, ok := data["subscription"].(map[string]any); ok && len(expanded) > 0 {
		mergeCheckoutSubscriptionSnapshot(&snap, p.snapshotFromMap(expanded))
	} else if snap.ProviderSubscriptionID != "" && p.hasAPICredentials() {
		fetched, err := p.GetSubscription(ctx, snap.ProviderSubscriptionID)
		if err != nil {
			slog.WarnContext(ctx, "stripe: checkout subscription refresh failed, using session fallback",
				"subscription_id", snap.ProviderSubscriptionID,
				"error", err,
			)
		} else {
			mergeCheckoutSubscriptionSnapshot(&snap, fetched)
		}
	}
	return []event.Envelope{mk(event.KindSubscriptionActivated, event.SubscriptionActivated{Snapshot: snap})}, nil
}

func (p *Provider) hasAPICredentials() bool {
	return strings.TrimSpace(p.cfg.SecretKey) != "" || strings.TrimSpace(stripesdk.Key) != ""
}

func mergeCheckoutSubscriptionSnapshot(dst *domain.SubscriptionSnapshot, src *domain.SubscriptionSnapshot) {
	if dst == nil || src == nil {
		return
	}
	if src.ProviderSubscriptionID != "" {
		dst.ProviderSubscriptionID = src.ProviderSubscriptionID
	}
	if src.ProviderCustomerID != "" {
		dst.ProviderCustomerID = src.ProviderCustomerID
	}
	if src.ProviderPriceID != "" {
		dst.ProviderPriceID = src.ProviderPriceID
	}
	if src.ProviderProductID != "" {
		dst.ProviderProductID = src.ProviderProductID
	}
	if src.Plan != "" && src.Plan != domain.PlanFree {
		dst.Plan = src.Plan
	}
	if src.Interval.Valid() {
		dst.Interval = src.Interval
	}
	if src.Status != "" && src.Status != domain.StatusIncomplete {
		dst.Status = src.Status
	}
	if src.PeriodStart != nil {
		dst.PeriodStart = src.PeriodStart
	}
	if src.PeriodEnd != nil {
		dst.PeriodEnd = src.PeriodEnd
	}
	dst.CancelAtPeriodEnd = src.CancelAtPeriodEnd
	if src.CancelEffectiveAt != nil {
		dst.CancelEffectiveAt = src.CancelEffectiveAt
	}
	if src.ScheduledChange != nil {
		dst.ScheduledChange = src.ScheduledChange
	}
	if src.PendingPayment != nil {
		dst.PendingPayment = src.PendingPayment
	}
	dst.ProductType = domain.ProductSubscription
}

func (p *Provider) onInvoicePaid(data map[string]any, mk func(event.Kind, any) event.Envelope) []event.Envelope {
	subscriptionID := invoiceSubscriptionID(data)
	if subscriptionID == "" {
		return nil
	}
	billingReason := getString(data, "billing_reason")
	// Only a cycle invoice is a renewal. Checkout handles subscription_create;
	// prorations and manual subscription_update invoices must not replenish
	// renewal quotas or fire renewal notifications.
	if billingReason != "subscription_cycle" {
		return nil
	}

	snap := domain.SubscriptionSnapshot{
		ProviderSubscriptionID: subscriptionID,
		ProviderCustomerID:     getString(data, "customer"),
		Status:                 domain.StatusActive,
	}
	lines := getSlice(data, "lines", "data")
	if len(lines) == 0 {
		return nil
	}
	line, ok := lines[0].(map[string]any)
	if !ok {
		return nil
	}
	price := getMap(line, "price")
	snap.ProviderPriceID = getString(price, "id")
	snap.ProviderProductID = stripeObjectID(price, "product")
	if snap.ProviderPriceID == "" {
		details := getMap(getMap(line, "pricing"), "price_details")
		snap.ProviderPriceID = stripeObjectID(details, "price")
		snap.ProviderProductID = stripeObjectID(details, "product")
	}
	snap.Plan, snap.Interval = p.cfg.PlanForPrice(snap.ProviderPriceID)
	if snap.ProviderPriceID == "" || snap.Plan == domain.PlanFree || !snap.Interval.Valid() {
		// Invoice lines are not an authoritative subscription object. An unknown
		// or incomplete line must not publish/persist a snapshot that clears the
		// canonical paid plan and interval.
		return nil
	}
	period := getMap(line, "period")
	snap.PeriodStart = unixToTimePtr(getInt64(period, "start"))
	snap.PeriodEnd = unixToTimePtr(getInt64(period, "end"))
	return []event.Envelope{mk(event.KindSubscriptionRenewed, event.SubscriptionRenewed{
		Snapshot:   snap,
		AmountPaid: getInt64(data, "amount_paid"),
		Currency:   strings.ToLower(strings.TrimSpace(getString(data, "currency"))),
	})}
}

func (p *Provider) onSubscriptionUpdated(data map[string]any, prevAttrs map[string]any, mk func(event.Kind, any) event.Envelope) []event.Envelope {
	snap := p.snapshotFromMap(data)
	cancelAtPeriodEnd := getBool(data, "cancel_at_period_end")
	cancelAt := getInt64(data, "cancel_at")

	// A trial ended early whose first payment was held (pending update,
	// EndTrialNow) and is now paid: Stripe applies the pending update and the
	// subscription goes from trialing to active. That is the conversion
	// EndTrial reports when the payment succeeds at once.
	if snap.Status == domain.StatusActive && getString(prevAttrs, "status") == "trialing" && len(getMap(prevAttrs, "pending_update")) > 0 {
		return []event.Envelope{mk(event.KindTrialConverted, event.TrialConverted{
			Snapshot:  *snap,
			InvoiceID: stripeObjectID(data, "latest_invoice"),
			Currency:  strings.ToLower(strings.TrimSpace(getString(data, "currency"))),
		})}
	}

	if (cancelAtPeriodEnd || cancelAt > 0) && snap.Status != domain.StatusCanceled && snap.Status != domain.StatusIncompleteExpired {
		var mode domain.CancelMode
		if cancelAt > 0 {
			mode = domain.CancelIn3Days
		} else {
			mode = domain.CancelAtPeriodEnd
		}
		return []event.Envelope{mk(event.KindSubscriptionCanceling, event.SubscriptionCanceling{
			Snapshot:    *snap,
			Mode:        mode,
			EffectiveAt: snap.CancelEffectiveAt,
		})}
	}

	// Reactivation requires proof that a cancellation flag was cleared. An
	// ordinary active subscription update is not a reactivation.
	wasCanceling := getBool(prevAttrs, "cancel_at_period_end") || getInt64(prevAttrs, "cancel_at") > 0
	if snap.Status == domain.StatusActive && wasCanceling {
		return []event.Envelope{mk(event.KindSubscriptionReactivated, event.SubscriptionReactivated{Snapshot: *snap})}
	}
	return []event.Envelope{mk(event.KindSubscriptionUpdated, event.SubscriptionUpdated{Snapshot: *snap})}
}

// snapshotFromMap parses a customer.subscription.* payload.
func (p *Provider) snapshotFromMap(data map[string]any) *domain.SubscriptionSnapshot {
	cancelAtPeriodEnd := getBool(data, "cancel_at_period_end")
	cancelAt := getInt64(data, "cancel_at")
	snap := &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: getString(data, "id"),
		ProviderCustomerID:     getString(data, "customer"),
		Status:                 normalizeStripeStatus(getString(data, "status")),
		CancelAtPeriodEnd:      cancelAtPeriodEnd,
		PeriodStart:            unixToTimePtr(getInt64(data, "current_period_start")),
		PeriodEnd:              unixToTimePtr(getInt64(data, "current_period_end")),
	}
	if cancelAtTime := unixToTimePtr(cancelAt); cancelAtTime != nil {
		snap.CancelEffectiveAt = cancelAtTime
	} else if snap.CancelAtPeriodEnd && snap.PeriodEnd != nil {
		snap.CancelEffectiveAt = snap.PeriodEnd
	}
	items := getSlice(data, "items", "data")
	if len(items) > 0 {
		if item, ok := items[0].(map[string]any); ok {
			if snap.PeriodStart == nil {
				snap.PeriodStart = unixToTimePtr(getInt64(item, "current_period_start"))
			}
			if snap.PeriodEnd == nil {
				snap.PeriodEnd = unixToTimePtr(getInt64(item, "current_period_end"))
			}
			price := getMap(item, "price")
			snap.ProviderPriceID = getString(price, "id")
			snap.ProviderProductID = getString(price, "product")
			if snap.ProviderPriceID != "" {
				snap.Plan, snap.Interval = p.cfg.PlanForPrice(snap.ProviderPriceID)
			}
		}
	}
	if snap.PeriodStart == nil && snap.Status == domain.StatusTrialing {
		snap.PeriodStart = unixToTimePtr(getInt64(data, "trial_start"))
	}
	if snap.PeriodEnd == nil && snap.Status == domain.StatusTrialing {
		snap.PeriodEnd = unixToTimePtr(getInt64(data, "trial_end"))
	}
	if trialEnd := unixToTimePtr(getInt64(data, "trial_end")); trialEnd != nil {
		snap.TrialEnd = trialEnd
	}
	if snap.CancelEffectiveAt == nil && snap.CancelAtPeriodEnd {
		snap.CancelEffectiveAt = snap.PeriodEnd
	}
	// A change waiting for its payment (payment_behavior=pending_if_incomplete,
	// e.g. ending a trial early or an upgrade). The webhook carries the
	// latest invoice only as an id, so the amount and payment URL are filled
	// by provider reads (GetSubscription).
	if pending := getMap(data, "pending_update"); len(pending) > 0 {
		snap.PendingPayment = &domain.PendingPayment{ExpiresAt: unixToTimePtr(getInt64(pending, "expires_at"))}
	}
	return snap
}

func invoiceSubscriptionID(data map[string]any) string {
	if id := stripeObjectID(data, "subscription"); id != "" {
		return id
	}
	return stripeObjectID(getMap(getMap(data, "parent"), "subscription_details"), "subscription")
}

// extractCheckoutQuantity returns the authoritative quantity and price from
// Stripe's line items. Checkout metadata contains the quantity requested when
// the Session was created, but adjustable quantity can change it before
// payment, so metadata must never be used for fulfillment.
func (p *Provider) extractCheckoutQuantityContext(ctx context.Context, data map[string]any, expectedPriceID string) (int64, error) {
	if rawLineItems, expanded := data["line_items"]; expanded && rawLineItems != nil {
		lineItems, ok := rawLineItems.(map[string]any)
		if !ok {
			return 0, fmt.Errorf("stripe: checkout session has malformed line items")
		}
		items, ok := lineItems["data"].([]any)
		if !ok || len(items) != 1 {
			return 0, fmt.Errorf("stripe: checkout session must contain exactly one credits line item")
		}
		item, ok := items[0].(map[string]any)
		if !ok || item == nil {
			return 0, fmt.Errorf("stripe: checkout session has malformed credits line item")
		}
		return validateCheckoutLineItem(getInt64(item, "quantity"), checkoutLineItemPriceID(item), expectedPriceID)
	}

	sessionID := getString(data, "id")
	if sessionID == "" {
		return 0, fmt.Errorf("stripe: checkout session id required to resolve credits quantity")
	}
	params := &stripesdk.CheckoutSessionParams{Params: stripesdk.Params{Context: ctx}}
	params.AddExpand("line_items")
	sess, err := session.Get(sessionID, params)
	if err != nil {
		return 0, fmt.Errorf("stripe: get checkout session line items: %w", err)
	}
	return checkoutQuantityFromProviderSession(sess, expectedPriceID)
}

func checkoutLineItemPriceID(item map[string]any) string {
	switch price := item["price"].(type) {
	case map[string]any:
		return strings.TrimSpace(getString(price, "id"))
	case string:
		return strings.TrimSpace(price)
	default:
		return ""
	}
}

func checkoutQuantityFromProviderSession(sess *stripesdk.CheckoutSession, expectedPriceID string) (int64, error) {
	if sess == nil || sess.LineItems == nil || len(sess.LineItems.Data) != 1 || sess.LineItems.Data[0] == nil {
		return 0, fmt.Errorf("stripe: checkout session missing authoritative credits line item")
	}
	item := sess.LineItems.Data[0]
	actualPriceID := ""
	if item.Price != nil {
		actualPriceID = item.Price.ID
	}
	return validateCheckoutLineItem(item.Quantity, actualPriceID, expectedPriceID)
}

func validateCheckoutLineItem(quantity int64, actualPriceID, expectedPriceID string) (int64, error) {
	actualPriceID = strings.TrimSpace(actualPriceID)
	expectedPriceID = strings.TrimSpace(expectedPriceID)
	if expectedPriceID == "" || actualPriceID == "" || actualPriceID != expectedPriceID {
		return 0, fmt.Errorf("%w: checkout line item price does not match credits offer", domain.ErrInvalidPriceID)
	}
	if quantity <= 0 {
		return 0, fmt.Errorf("%w: checkout line item quantity must be positive", domain.ErrInvalidInput)
	}
	return quantity, nil
}

// extractUserHint pulls every identifier we might use to resolve a user.
func extractUserHint(data map[string]any, evtType string) port.UserHint {
	hint := port.UserHint{}
	metadata := getMap(data, "metadata")
	hint.UserID = strings.TrimSpace(getString(metadata, "user_id"))
	if hint.UserID == "" {
		hint.UserID = strings.TrimSpace(getString(data, "client_reference_id"))
	}
	hint.Email = strings.TrimSpace(getString(metadata, "email"))
	if hint.Email == "" {
		hint.Email = strings.TrimSpace(getString(getMap(data, "customer_details"), "email"))
	}
	if hint.Email == "" {
		hint.Email = strings.TrimSpace(getString(data, "receipt_email"))
	}
	hint.ProviderCustomerID = stripeObjectID(data, "customer")
	if hint.ProviderCustomerID == "" && strings.HasPrefix(evtType, "customer.") && getString(data, "object") == "customer" {
		hint.ProviderCustomerID = strings.TrimSpace(getString(data, "id"))
	}
	hint.ProviderSubscriptionID = invoiceSubscriptionID(data)
	if hint.ProviderSubscriptionID == "" && strings.HasPrefix(evtType, "customer.subscription.") {
		hint.ProviderSubscriptionID = strings.TrimSpace(getString(data, "id"))
	}
	return hint
}

// normalizeStripeStatus maps Stripe's subscription status to our enum.
//
// A pending cancellation does not change the status: a trialing or active
// subscription set to cancel stays trialing or active, and the cancellation is
// carried by CancelAtPeriodEnd / CancelEffectiveAt. (Earlier versions folded
// both into StatusCanceling, which lost whether the subscription was still in
// its trial.)
func normalizeStripeStatus(stripeStatus string) domain.SubscriptionStatus {
	normalized := strings.ToLower(strings.TrimSpace(stripeStatus))
	// Terminal provider states always win over a stale/historical cancel_at.
	switch normalized {
	case "canceled":
		return domain.StatusCanceled
	case "incomplete_expired":
		return domain.StatusIncompleteExpired
	}
	switch normalized {
	case "active":
		return domain.StatusActive
	case "trialing":
		return domain.StatusTrialing
	case "past_due":
		return domain.StatusPastDue
	case "incomplete":
		return domain.StatusIncomplete
	case "unpaid":
		return domain.StatusPaymentFailed
	case "":
		return domain.StatusActive
	default:
		return domain.SubscriptionStatus(stripeStatus)
	}
}

// customerDefaultPaymentMethodChanged reports whether a customer.updated
// event changed invoice_settings.default_payment_method. Stripe lists only
// the changed fields in previous_attributes, so the key being present (even
// with a null old value) means it changed.
func customerDefaultPaymentMethodChanged(prev map[string]any) bool {
	settings, ok := prev["invoice_settings"].(map[string]any)
	if !ok {
		return false
	}
	_, changed := settings["default_payment_method"]
	return changed
}

// subscriptionPayloadNeedsSaveDefault reports whether a subscription object
// from a webhook may still need save_default_payment_method turned on: it is
// on a configured plan price, has not ended, and the setting is not on yet.
func (p *Provider) subscriptionPayloadNeedsSaveDefault(sub map[string]any) bool {
	switch getString(sub, "status") {
	case "canceled", "incomplete_expired":
		return false
	}
	if getString(getMap(sub, "payment_settings"), "save_default_payment_method") == "on_subscription" {
		return false
	}
	items, _ := getMap(sub, "items")["data"].([]any)
	if len(items) == 0 {
		return false
	}
	item, _ := items[0].(map[string]any)
	plan, _ := p.cfg.PlanForPrice(stripeObjectID(item, "price"))
	return plan != domain.PlanFree && plan != ""
}
