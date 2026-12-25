package stripe

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/port"
	stripesdk "github.com/stripe/stripe-go/v76"
	billingportalsession "github.com/stripe/stripe-go/v76/billingportal/session"
	"github.com/stripe/stripe-go/v76/checkout/session"
	"github.com/stripe/stripe-go/v76/customer"
	"github.com/stripe/stripe-go/v76/invoice"
	"github.com/stripe/stripe-go/v76/price"
	"github.com/stripe/stripe-go/v76/subscription"
	"github.com/stripe/stripe-go/v76/subscriptionschedule"
)

func stableIdempotencyKey(scope string, values ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return fmt.Sprintf("go-modules-%s-%x", scope, sum)
}

// Provider implements port.Provider for Stripe.
type Provider struct {
	cfg Config
}

// buildCheckoutMetadata merges caller-supplied metadata with billing's
// system fields. System fields are written last and therefore win on
// collision — this prevents request bodies that pass-through Metadata
// (e.g. for Rewardful) from spoofing user_id / email / plan.
func buildCheckoutMetadata(in domain.CheckoutInput, priceID string, quantity int64) map[string]string {
	m := make(map[string]string, len(in.Metadata)+9)
	for k, v := range in.Metadata {
		m[k] = v
	}
	m["user_id"] = in.UserID
	m["email"] = in.Email
	m["plan"] = string(in.Plan)
	m["interval"] = string(in.Interval)
	m["product_type"] = string(in.ProductType)
	m["price_id"] = priceID
	m["quantity"] = strconv.FormatInt(quantity, 10)
	m["trial_days"] = strconv.FormatInt(in.TrialDays, 10)
	m["checkout_reservation_id"] = in.CheckoutReservationID
	return m
}

// NewProvider builds a Stripe provider. If cfg.Enabled is true and
// cfg.SecretKey is set, the global stripesdk.Key is initialized, the
// SDK's own diagnostics are routed through slog instead of plain text on
// stderr, and — only when cfg.HTTPClient is set — the global API backend
// is replaced with one that uses that client.
func NewProvider(cfg Config) *Provider {
	if cfg.Enabled && cfg.SecretKey != "" {
		stripesdk.Key = cfg.SecretKey
		stripesdk.DefaultLeveledLogger = sdkLogger{}
		if cfg.HTTPClient != nil {
			stripesdk.SetBackend(stripesdk.APIBackend, stripesdk.GetBackendWithConfig(stripesdk.APIBackend, &stripesdk.BackendConfig{
				HTTPClient:    cfg.HTTPClient,
				LeveledLogger: sdkLogger{},
			}))
		}
	}
	return &Provider{cfg: cfg}
}

// sdkLogger adapts stripe-go's leveled logger to slog. Stripe reports
// failed API calls at error level, but the adapter already returns those
// errors to the caller (and HTTP client logging records each call), so
// they are demoted to WARN to avoid double-counting errors.
type sdkLogger struct{}

func (sdkLogger) Debugf(format string, v ...any) { sdkLog(slog.LevelDebug, format, v) }
func (sdkLogger) Infof(format string, v ...any)  { sdkLog(slog.LevelDebug, format, v) }
func (sdkLogger) Warnf(format string, v ...any)  { sdkLog(slog.LevelWarn, format, v) }
func (sdkLogger) Errorf(format string, v ...any) { sdkLog(slog.LevelWarn, format, v) }

func sdkLog(level slog.Level, format string, v []any) {
	slog.Log(context.Background(), level, fmt.Sprintf(format, v...), "component", "stripe_sdk")
}

func (p *Provider) Name() string            { return "stripe" }
func (p *Provider) Enabled() bool           { return p.cfg.Enabled }
func (p *Provider) LifetimePriceID() string { return p.cfg.LifetimePriceID }

func (p *Provider) MapPriceToPlan(priceID string) (domain.PlanType, domain.BillingInterval) {
	return p.cfg.PlanForPrice(priceID)
}

func (p *Provider) CreditsPerUnit() int64           { return p.cfg.CreditsPerUnit }
func (p *Provider) IsCreditsPriceID(id string) bool { return p.cfg.IsCreditsPriceID(id) }

// EnsureCustomer returns a Stripe customer ID, creating one if needed.
func (p *Provider) EnsureCustomer(ctx context.Context, userID, email, existingID string) (string, error) {
	if !p.cfg.Enabled {
		return "", domain.ErrProviderDisabled
	}
	if existingID != "" {
		cust, err := customer.Get(existingID, &stripesdk.CustomerParams{Params: stripesdk.Params{Context: ctx}})
		if err == nil && cust != nil && !cust.Deleted {
			return cust.ID, nil
		}
		if err != nil {
			var stripeErr *stripesdk.Error
			if !errors.As(err, &stripeErr) || stripeErr.Code != stripesdk.ErrorCodeResourceMissing {
				return "", fmt.Errorf("stripe: verify existing customer %q: %w", existingID, err)
			}
		} else if cust == nil {
			return "", fmt.Errorf("stripe: verify existing customer %q: empty response", existingID)
		}
		slog.WarnContext(ctx, "stripe: existing customer not found, creating new", "customer_id", existingID, "user_id", userID)
	}
	params := &stripesdk.CustomerParams{Email: stripesdk.String(email)}
	params.SetIdempotencyKey(stableIdempotencyKey("customer", strings.TrimSpace(userID)))
	params.AddMetadata("user_id", userID)
	params.Context = ctx
	cust, err := customer.New(params)
	if err != nil {
		return "", fmt.Errorf("stripe: create customer: %w", err)
	}
	slog.InfoContext(ctx, "stripe: customer created", "customer_id", cust.ID, "user_id", userID)
	return cust.ID, nil
}

// CreateCheckout creates a Stripe Checkout session.
func (p *Provider) CreateCheckout(ctx context.Context, in domain.CheckoutInput) (*domain.CheckoutResult, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}

	var (
		priceID string
		mode    stripesdk.CheckoutSessionMode
	)
	quantity := int64(1)

	switch in.ProductType {
	case domain.ProductCredits:
		if in.Quantity < 1 || in.Quantity > 100 {
			return nil, fmt.Errorf("%w: credits quantity must be between 1 and 100", domain.ErrInvalidInput)
		}
		quantity = in.Quantity
		// CreditsPerUnit is global, so accepting a client-selected SKU would let
		// callers choose a cheaper configured Price while receiving the same
		// credits. Always use the first valid server-configured offer so checkout
		// and the capabilities document agree even in non-production hosts.
		for _, configuredPriceID := range p.cfg.CreditsPriceIDs {
			if ValidPriceID(configuredPriceID) {
				priceID = configuredPriceID
				break
			}
		}
		if priceID == "" {
			return nil, fmt.Errorf("%w: no usable credits price configured", domain.ErrPriceNotFound)
		}
		mode = stripesdk.CheckoutSessionModePayment
	case domain.ProductLifetime:
		priceID = strings.TrimSpace(p.cfg.LifetimePriceID)
		if priceID == "" {
			return nil, fmt.Errorf("%w: lifetime price not configured", domain.ErrPriceNotFound)
		}
		if err := p.validateLifetimePrice(ctx, priceID); err != nil {
			return nil, err
		}
		in.Plan = domain.PlanLifetime
		in.Interval = ""
		quantity = 1
		mode = stripesdk.CheckoutSessionModePayment
	case domain.ProductSubscription:
		priceID = p.cfg.PriceFor(in.Plan, in.Interval)
		if priceID == "" {
			return nil, fmt.Errorf("%w: plan=%s interval=%s", domain.ErrPriceNotFound, in.Plan, in.Interval)
		}
		// TrialDays < 0 means "explicitly skip trial" (e.g. returning user).
		// TrialDays == 0 means "use config default".
		// TrialDays > 0 means "override with this value".
		if in.TrialDays == 0 {
			in.TrialDays = p.cfg.TrialDays
		}
		mode = stripesdk.CheckoutSessionModeSubscription
	default:
		return nil, fmt.Errorf("%w: unknown product_type", domain.ErrInvalidInput)
	}

	params := &stripesdk.CheckoutSessionParams{
		Mode: stripesdk.String(string(mode)),
		LineItems: []*stripesdk.CheckoutSessionLineItemParams{
			{Price: stripesdk.String(priceID), Quantity: stripesdk.Int64(quantity)},
		},
		SuccessURL:          stripesdk.String(in.SuccessURL),
		CancelURL:           stripesdk.String(in.CancelURL),
		ClientReferenceID:   stripesdk.String(in.UserID),
		AllowPromotionCodes: stripesdk.Bool(true),
	}
	if in.ProductType == domain.ProductSubscription || in.ProductType == domain.ProductLifetime {
		if in.CheckoutReservationID != "" {
			params.SetIdempotencyKey(stableIdempotencyKey("checkout-reservation", in.CheckoutReservationID))
		} else {
			params.SetIdempotencyKey(stableIdempotencyKey(
				"checkout",
				strings.TrimSpace(in.UserID),
				strings.TrimSpace(in.CustomerID),
				string(in.ProductType),
				string(in.Plan),
				string(in.Interval),
				priceID,
				strconv.FormatInt(quantity, 10),
				strconv.FormatInt(in.TrialDays, 10),
				strings.TrimSpace(in.SuccessURL),
				strings.TrimSpace(in.CancelURL),
			))
		}
		if !in.CheckoutExpiresAt.IsZero() {
			params.ExpiresAt = stripesdk.Int64(in.CheckoutExpiresAt.UTC().Unix())
		}
	}

	if mode == stripesdk.CheckoutSessionModePayment {
		params.InvoiceCreation = &stripesdk.CheckoutSessionInvoiceCreationParams{Enabled: stripesdk.Bool(true), InvoiceData: &stripesdk.CheckoutSessionInvoiceCreationInvoiceDataParams{Metadata: map[string]string{"user_id": in.UserID, "product_type": string(in.ProductType)}}}
	}
	if in.ProductType == domain.ProductSubscription {
		params.SubscriptionData = &stripesdk.CheckoutSessionSubscriptionDataParams{Metadata: map[string]string{"user_id": in.UserID}}
		if in.TrialDays > 0 {
			params.SubscriptionData = &stripesdk.CheckoutSessionSubscriptionDataParams{
				TrialPeriodDays: stripesdk.Int64(in.TrialDays),
				Metadata:        map[string]string{"user_id": in.UserID},
			}
			params.PaymentMethodCollection = stripesdk.String("always")
		}
		if params.PaymentMethodCollection == nil {
			params.PaymentMethodCollection = stripesdk.String("always")
		}
	}

	if in.ProductType == domain.ProductCredits {
		params.LineItems[0].AdjustableQuantity = &stripesdk.CheckoutSessionLineItemAdjustableQuantityParams{
			Enabled: stripesdk.Bool(true),
			Minimum: stripesdk.Int64(1),
			Maximum: stripesdk.Int64(100),
		}
	}

	if in.CustomerID != "" {
		params.Customer = stripesdk.String(in.CustomerID)
	} else if in.Email != "" {
		params.CustomerEmail = stripesdk.String(in.Email)
	}

	for k, v := range buildCheckoutMetadata(in, priceID, quantity) {
		params.AddMetadata(k, v)
	}

	params.Context = ctx
	sess, err := session.New(params)
	if err != nil {
		return nil, fmt.Errorf("stripe: create checkout: %w", err)
	}
	slog.InfoContext(ctx, "stripe: checkout created", "session_id", sess.ID, "user_id", in.UserID, "plan", in.Plan)
	result := &domain.CheckoutResult{SessionID: sess.ID, CheckoutURL: sess.URL, Currency: string(sess.Currency), Livemode: &sess.Livemode}
	if sess.Currency != "" && sess.AmountTotal >= 0 {
		result.AmountTotal = &sess.AmountTotal
	}
	if sess.Created > 0 {
		created := time.Unix(sess.Created, 0).UTC()
		result.CreatedAt = &created
	}
	if sess.ExpiresAt > 0 {
		expires := time.Unix(sess.ExpiresAt, 0).UTC()
		result.ExpiresAt = &expires
	}
	return result, nil
}

// Lifetime must remain a one-time purchase even when the catalog is misconfigured.
func (p *Provider) validateLifetimePrice(ctx context.Context, priceID string) error {
	configured, err := price.Get(priceID, &stripesdk.PriceParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		var providerErr *stripesdk.Error
		if errors.As(err, &providerErr) && providerErr.Code == stripesdk.ErrorCodeResourceMissing {
			return fmt.Errorf("%w: lifetime price lookup: %w", domain.ErrPriceConfiguration, err)
		}
		return fmt.Errorf("stripe: read lifetime price: %w", err)
	}
	if configured == nil || configured.ID != priceID || !configured.Active || configured.Type != stripesdk.PriceTypeOneTime || configured.Recurring != nil {
		return fmt.Errorf("%w: lifetime requires an active one-time price", domain.ErrPriceConfiguration)
	}
	return nil
}

func (p *Provider) GetCheckoutSession(ctx context.Context, providerSessionID string) (*domain.CheckoutSessionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	providerSessionID = strings.TrimSpace(providerSessionID)
	if providerSessionID == "" {
		return nil, fmt.Errorf("%w: checkout session id required", domain.ErrInvalidInput)
	}
	sess, err := session.Get(providerSessionID, &stripesdk.CheckoutSessionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return nil, fmt.Errorf("stripe: get checkout session: %w", err)
	}
	if sess == nil {
		return nil, fmt.Errorf("stripe: checkout session %q returned empty response", providerSessionID)
	}
	return checkoutSessionSnapshot(sess)
}

// ExpireCheckoutSession invalidates the old hosted checkout before replacement.
func (p *Provider) ExpireCheckoutSession(ctx context.Context, providerSessionID string) (*domain.CheckoutSessionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	providerSessionID = strings.TrimSpace(providerSessionID)
	if providerSessionID == "" {
		return nil, fmt.Errorf("%w: checkout session id required", domain.ErrInvalidInput)
	}
	params := &stripesdk.CheckoutSessionExpireParams{}
	params.Context = ctx
	params.SetIdempotencyKey(stableIdempotencyKey("expire-checkout", providerSessionID))
	sess, err := session.Expire(providerSessionID, params)
	if err != nil {
		// A concurrent checkout completion or expiration makes Expire fail. Read the
		// authoritative state; callers still reject open and completed sessions.
		snapshot, stateErr := p.GetCheckoutSession(ctx, providerSessionID)
		if stateErr == nil && snapshot != nil && (snapshot.State == domain.CheckoutSessionExpired || snapshot.State == domain.CheckoutSessionComplete) {
			return snapshot, nil
		}
		return nil, fmt.Errorf("stripe: expire checkout session: %w", err)
	}
	if sess == nil {
		return nil, fmt.Errorf("stripe: expiration returned empty checkout session")
	}
	if sess.ID != providerSessionID {
		return nil, fmt.Errorf("stripe: expiration returned mismatched checkout session")
	}
	return checkoutSessionSnapshot(sess)
}

func (p *Provider) FindCheckoutSession(ctx context.Context, providerCustomerID, reservationID string) (*domain.CheckoutSessionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	providerCustomerID = strings.TrimSpace(providerCustomerID)
	reservationID = strings.TrimSpace(reservationID)
	if providerCustomerID == "" || reservationID == "" {
		return nil, fmt.Errorf("%w: customer id and checkout reservation id required", domain.ErrInvalidInput)
	}
	params := &stripesdk.CheckoutSessionListParams{Customer: stripesdk.String(providerCustomerID)}
	params.Limit = stripesdk.Int64(100)
	params.Context = ctx
	iter := session.List(params)
	for iter.Next() {
		sess := iter.CheckoutSession()
		if sess == nil || sess.Metadata["checkout_reservation_id"] != reservationID {
			continue
		}
		return checkoutSessionSnapshot(sess)
	}
	if err := iter.Err(); err != nil {
		return nil, fmt.Errorf("stripe: find checkout session: %w", err)
	}
	return nil, nil
}

func checkoutSessionSnapshot(sess *stripesdk.CheckoutSession) (*domain.CheckoutSessionSnapshot, error) {
	var state domain.CheckoutSessionState
	switch sess.Status {
	case stripesdk.CheckoutSessionStatusOpen:
		state = domain.CheckoutSessionOpen
	case stripesdk.CheckoutSessionStatusComplete:
		state = domain.CheckoutSessionComplete
	case stripesdk.CheckoutSessionStatusExpired:
		state = domain.CheckoutSessionExpired
	default:
		return nil, fmt.Errorf("stripe: checkout session %q has unknown status %q", sess.ID, sess.Status)
	}
	snapshot := &domain.CheckoutSessionSnapshot{
		SessionID:     sess.ID,
		CheckoutURL:   sess.URL,
		State:         state,
		PaymentStatus: string(sess.PaymentStatus),
	}
	if sess.Subscription != nil {
		snapshot.ProviderSubscriptionID = sess.Subscription.ID
	}
	return snapshot, nil
}

// CancelSubscription schedules cancellation according to mode.
func (p *Provider) CancelSubscription(ctx context.Context, subID string, mode domain.CancelMode) error {
	if !p.cfg.Enabled {
		return domain.ErrProviderDisabled
	}
	if subID == "" {
		return fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}
	params := &stripesdk.SubscriptionParams{}
	switch mode {
	case domain.CancelIn3Days:
		cancelAt := time.Now().Add(3 * 24 * time.Hour).Unix()
		params.CancelAt = stripesdk.Int64(cancelAt)
	case domain.CancelAtPeriodEnd:
		params.CancelAtPeriodEnd = stripesdk.Bool(true)
	default:
		return domain.ErrInvalidCancelMode
	}
	readParams := &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}}
	readParams.AddExpand("schedule")
	current, err := subscription.Get(subID, readParams)
	if err != nil {
		return fmt.Errorf("stripe: read subscription before cancellation: %w", err)
	}
	if err := p.releaseCompletedSchedule(ctx, current); err != nil {
		return err
	}
	params.Context = ctx
	if _, err := subscription.Update(subID, params); err != nil {
		return fmt.Errorf("stripe: cancel subscription: %w", err)
	}
	slog.InfoContext(ctx, "stripe: subscription cancellation scheduled", "subscription_id", subID, "mode", mode)
	return nil
}

// CancelSubscriptionNow ends the subscription at once without a final
// invoice or proration, then voids its unpaid (open or uncollectible)
// invoices so the customer can no longer be charged for them. Stripe stops
// retrying an open invoice when the subscription is canceled but leaves it
// payable (verified in the Stripe sandbox, 2026-12-20). A draft invoice is
// left alone: Stripe turns its auto_advance off on cancellation, so it is
// never finalized, charged or payable (verified in the Stripe sandbox,
// 2026-12-23). Once Stripe has canceled the subscription a void failure is
// only logged; the customer.subscription.deleted webhook voids the invoices
// too and is retried until it succeeds.
func (p *Provider) CancelSubscriptionNow(ctx context.Context, subID string) (*domain.SubscriptionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return nil, fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}
	readParams := &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}}
	readParams.AddExpand("schedule")
	current, err := subscription.Get(subID, readParams)
	if err != nil {
		return nil, fmt.Errorf("stripe: read subscription before immediate cancellation: %w", err)
	}
	if current.Status != stripesdk.SubscriptionStatusCanceled {
		if current.Schedule != nil && current.Schedule.ID != "" && !isTerminalScheduleStatus(current.Schedule.Status) {
			// A schedule owns the subscription; release it so the
			// subscription itself can be canceled.
			if _, err := subscriptionschedule.Release(current.Schedule.ID, &stripesdk.SubscriptionScheduleReleaseParams{Params: stripesdk.Params{Context: ctx}}); err != nil {
				return nil, fmt.Errorf("stripe: release schedule before immediate cancellation: %w", err)
			}
		}
		cancelParams := &stripesdk.SubscriptionCancelParams{
			InvoiceNow: stripesdk.Bool(false),
			Prorate:    stripesdk.Bool(false),
		}
		cancelParams.Context = ctx
		current, err = subscription.Cancel(subID, cancelParams)
		if err != nil {
			return nil, fmt.Errorf("stripe: cancel subscription now: %w", err)
		}
	}
	// The subscription is canceled at this point, so a void failure must not
	// fail the cancellation: the customer.subscription.deleted webhook voids
	// the same invoices and is retried until it succeeds.
	voided, err := p.voidOpenInvoices(ctx, subID)
	if err != nil {
		slog.ErrorContext(ctx, "stripe: void unpaid invoices after immediate cancellation failed; left to the subscription deleted webhook",
			"subscription_id", subID, "error", err)
	}
	slog.InfoContext(ctx, "stripe: subscription canceled immediately", "subscription_id", subID, "voided_invoices", voided)
	snap := p.snapshotFromSubscription(current)
	snap.Status = domain.StatusCanceled
	snap.OpenInvoice = nil
	snap.PendingPayment = nil
	return snap, nil
}

// VoidOpenInvoices voids every unpaid (open or uncollectible) invoice of the
// subscription (port.InvoiceVoider). Stripe stops retrying the open invoice
// of a canceled subscription but leaves it payable. Invoices that are already
// void (for example voided by a concurrent immediate cancellation) count as
// done, so the call is safe to repeat.
func (p *Provider) VoidOpenInvoices(ctx context.Context, subID string) (int, error) {
	if !p.cfg.Enabled {
		return 0, domain.ErrProviderDisabled
	}
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return 0, nil
	}
	n, err := p.voidOpenInvoices(ctx, subID)
	if err == nil && n > 0 {
		slog.InfoContext(ctx, "stripe: voided open invoices", "subscription_id", subID, "voided_invoices", n)
	}
	return n, err
}

// VoidInvoice voids one invoice (port.SingleInvoiceVoider). An invoice that
// is already void or was paid meanwhile reports false without an error.
func (p *Provider) VoidInvoice(ctx context.Context, invoiceID string) (bool, error) {
	if !p.cfg.Enabled {
		return false, domain.ErrProviderDisabled
	}
	invoiceID = strings.TrimSpace(invoiceID)
	if invoiceID == "" {
		return false, fmt.Errorf("%w: invoice_id required", domain.ErrInvalidInput)
	}
	voided, err := p.voidInvoice(ctx, invoiceID)
	if err == nil && voided {
		slog.InfoContext(ctx, "stripe: voided invoice", "invoice_id", invoiceID)
	}
	return voided, err
}

// voidOpenInvoices voids every open or uncollectible invoice of the
// subscription and returns how many it voided. The immediate cancellation and
// the customer.subscription.deleted webhook both void the same invoices, so
// an invoice voided by the other side in between is not an error: when Stripe
// rejects a void, the invoice is read again and a void (or paid) invoice
// counts as done.
func (p *Provider) voidOpenInvoices(ctx context.Context, subID string) (int, error) {
	var ids []string
	for _, status := range []stripesdk.InvoiceStatus{stripesdk.InvoiceStatusOpen, stripesdk.InvoiceStatusUncollectible} {
		params := &stripesdk.InvoiceListParams{
			Subscription: stripesdk.String(subID),
			Status:       stripesdk.String(string(status)),
		}
		params.Context = ctx
		params.Limit = stripesdk.Int64(100)
		iter := invoice.List(params)
		for iter.Next() {
			if inv := iter.Invoice(); inv != nil && inv.ID != "" {
				ids = append(ids, inv.ID)
			}
		}
		if err := iter.Err(); err != nil {
			return 0, fmt.Errorf("stripe: list %s invoices: %w", status, err)
		}
	}
	// One invoice that cannot be voided must not keep the others payable,
	// so every invoice is tried and the failures are returned together.
	voided := 0
	var errs []error
	for _, id := range ids {
		done, err := p.voidInvoice(ctx, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if done {
			voided++
		}
	}
	return voided, errors.Join(errs...)
}

// voidInvoice voids one invoice. It reports false without an error when the
// invoice was already void or paid by the time Stripe handled the request.
func (p *Provider) voidInvoice(ctx context.Context, id string) (bool, error) {
	_, voidErr := invoice.VoidInvoice(id, &stripesdk.InvoiceVoidInvoiceParams{Params: stripesdk.Params{Context: ctx}})
	if voidErr == nil {
		return true, nil
	}
	inv, err := invoice.Get(id, &stripesdk.InvoiceParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return false, fmt.Errorf("stripe: void invoice %s: %w (re-read failed: %v)", id, voidErr, err)
	}
	switch inv.Status {
	case stripesdk.InvoiceStatusVoid:
		return false, nil
	case stripesdk.InvoiceStatusPaid:
		slog.InfoContext(ctx, "stripe: invoice was paid before it could be voided", "invoice_id", id)
		return false, nil
	default:
		return false, fmt.Errorf("stripe: void invoice %s (status %s): %w", id, inv.Status, voidErr)
	}
}

func (p *Provider) ChangeSubscription(ctx context.Context, subID string, in domain.SubscriptionChangeInput) (*domain.SubscriptionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	if subID == "" {
		return nil, fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}
	if !in.Plan.Valid() || in.Plan == domain.PlanFree || in.Plan == domain.PlanLifetime {
		return nil, fmt.Errorf("%w: paid plan required", domain.ErrInvalidInput)
	}
	if !in.Interval.Valid() {
		return nil, fmt.Errorf("%w: billing interval required", domain.ErrInvalidInput)
	}

	priceID := p.cfg.PriceFor(in.Plan, in.Interval)
	if priceID == "" {
		return nil, fmt.Errorf("%w: plan=%s interval=%s", domain.ErrPriceNotFound, in.Plan, in.Interval)
	}

	readParams := &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}}
	readParams.AddExpand("schedule")
	current, err := subscription.Get(subID, readParams)
	if err != nil {
		return nil, fmt.Errorf("stripe: get current subscription: %w", err)
	}
	if err := p.releaseCompletedSchedule(ctx, current); err != nil {
		return nil, err
	}
	// If this change's invoice fails and the customer pays it with another
	// card, that card must become the subscription's card. Separate request:
	// Stripe rejects payment_settings with pending_if_incomplete.
	if err := p.ensureSaveDefaultPaymentMethod(ctx, current); err != nil {
		return nil, err
	}
	item, err := primarySubscriptionItem(current)
	if err != nil {
		return nil, err
	}

	params := &stripesdk.SubscriptionParams{
		Items: []*stripesdk.SubscriptionItemsParams{
			{
				ID:    stripesdk.String(item.ID),
				Price: stripesdk.String(priceID),
			},
		},
		ProrationBehavior: stripesdk.String("always_invoice"),
		PaymentBehavior:   stripesdk.String("pending_if_incomplete"),
	}
	if isTrialingSubscription(current) {
		// Keep the original trial deadline; the paid cycle starts there.
		// Never send billing_cycle_anchor while Stripe considers the
		// subscription trialing, and only pass an explicit trial_end when it
		// is still in the future to avoid past-timestamp errors under clock
		// skew or test clocks. No immediate payment is due, so a pending
		// payment update is unnecessary.
		if current.TrialEnd > time.Now().Unix() {
			params.TrialEnd = stripesdk.Int64(current.TrialEnd)
		}
		params.ProrationBehavior = stripesdk.String("none")
		params.PaymentBehavior = nil
	} else if in.Mode == domain.ChangeModeImmediateResetCycle {
		params.BillingCycleAnchorNow = stripesdk.Bool(true)
	} else {
		params.BillingCycleAnchorUnchanged = stripesdk.Bool(true)
	}

	params.AddExpand("latest_invoice")
	params.Context = ctx
	updated, err := subscription.Update(subID, params)
	if err != nil {
		return nil, fmt.Errorf("stripe: change subscription: %w", err)
	}
	if updated == nil {
		return nil, fmt.Errorf("%w: stripe returned an empty updated subscription", domain.ErrInvalidInput)
	}
	slog.InfoContext(
		ctx,
		"stripe: subscription changed",
		"subscription_id", subID,
		"plan", in.Plan,
		"interval", in.Interval,
		"change_mode", in.Mode,
	)
	return p.snapshotFromSubscription(updated), nil
}

func (p *Provider) ScheduleSubscriptionChange(ctx context.Context, subID string, in domain.SubscriptionChangeInput) (*domain.SubscriptionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	if subID == "" {
		return nil, fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}

	priceID := p.cfg.PriceFor(in.Plan, in.Interval)
	if priceID == "" {
		return nil, fmt.Errorf("%w: plan=%s interval=%s", domain.ErrPriceNotFound, in.Plan, in.Interval)
	}

	current, err := subscription.Get(subID, &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return nil, fmt.Errorf("stripe: get current subscription: %w", err)
	}
	item, err := scheduleSourceSubscriptionItem(current)
	if err != nil {
		return nil, err
	}

	scheduleID := ""
	if current.Schedule != nil {
		scheduleID = strings.TrimSpace(current.Schedule.ID)
	}
	if scheduleID == "" {
		schedule, err := subscriptionschedule.New(&stripesdk.SubscriptionScheduleParams{
			Params:           stripesdk.Params{Context: ctx},
			FromSubscription: stripesdk.String(subID),
		})
		if err != nil {
			return nil, fmt.Errorf("stripe: create subscription schedule: %w", err)
		}
		scheduleID, err = validSubscriptionScheduleID(schedule)
		if err != nil {
			return nil, err
		}
		current.Schedule = schedule
	}

	schedule, err := subscriptionschedule.Get(scheduleID, &stripesdk.SubscriptionScheduleParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return nil, fmt.Errorf("stripe: get subscription schedule: %w", err)
	}
	if schedule == nil || schedule.CurrentPhase == nil || schedule.Subscription == nil || strings.TrimSpace(schedule.Subscription.ID) == "" {
		return nil, fmt.Errorf("%w: active subscription schedule required", domain.ErrInvalidInput)
	}

	start := schedule.CurrentPhase.StartDate
	end := schedule.CurrentPhase.EndDate
	if start <= 0 || end <= start {
		return nil, fmt.Errorf("%w: valid current subscription schedule phase required", domain.ErrInvalidInput)
	}

	params := &stripesdk.SubscriptionScheduleParams{
		EndBehavior:       stripesdk.String(string(stripesdk.SubscriptionScheduleEndBehaviorRelease)),
		ProrationBehavior: stripesdk.String("none"),
		Phases: []*stripesdk.SubscriptionSchedulePhaseParams{
			{
				StartDate: stripesdk.Int64(start),
				EndDate:   stripesdk.Int64(end),
				Items: []*stripesdk.SubscriptionSchedulePhaseItemParams{
					{
						Price:    stripesdk.String(item.Price.ID),
						Quantity: stripesdk.Int64(item.Quantity),
					},
				},
			},
			{
				StartDate: stripesdk.Int64(end),
				Items: []*stripesdk.SubscriptionSchedulePhaseItemParams{
					{
						Price:    stripesdk.String(priceID),
						Quantity: stripesdk.Int64(item.Quantity),
					},
				},
				ProrationBehavior: stripesdk.String("none"),
			},
		},
	}

	if isTrialingSubscription(current) && current.TrialEnd > start && current.TrialEnd <= end {
		params.Phases[0].TrialEnd = stripesdk.Int64(current.TrialEnd)
	}

	params.Context = ctx
	updatedSchedule, err := subscriptionschedule.Update(scheduleID, params)
	if err != nil {
		return nil, fmt.Errorf("stripe: schedule subscription change: %w", err)
	}
	if _, err := validSubscriptionScheduleID(updatedSchedule); err != nil {
		return nil, err
	}

	snap := p.snapshotFromSubscription(current)
	if snap != nil {
		snap.CancelAtPeriodEnd = false
		snap.ScheduledChange = &domain.ScheduledChange{Plan: in.Plan, Interval: in.Interval, EffectiveAt: unixToTimePtr(end)}
	}
	return snap, nil
}

func (p *Provider) ReactivateSubscription(ctx context.Context, subID string) error {
	if !p.cfg.Enabled {
		return domain.ErrProviderDisabled
	}
	if subID == "" {
		return fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}
	current, err := subscription.Get(subID, &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return fmt.Errorf("stripe: read cancellation state: %w", err)
	}
	params := &stripesdk.SubscriptionParams{}
	// Stripe rejects sending these two fields together, even with empty values.
	if current.CancelAtPeriodEnd {
		params.CancelAtPeriodEnd = stripesdk.Bool(false)
	} else {
		params.AddExtra("cancel_at", "")
	}

	params.Context = ctx
	if _, err := subscription.Update(subID, params); err != nil {
		return fmt.Errorf("stripe: reactivate subscription: %w", err)
	}
	slog.InfoContext(ctx, "stripe: subscription reactivated", "subscription_id", subID)
	return nil
}

func (p *Provider) GetSubscription(ctx context.Context, subID string) (*domain.SubscriptionSnapshot, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	if subID == "" {
		return nil, fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}
	params := &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}}
	params.AddExpand("schedule")
	params.AddExpand("latest_invoice")
	// The card on the subscription is the one Stripe charges first; expand it
	// so the snapshot can report it (domain.SubscriptionSnapshot.PaymentMethod).
	params.AddExpand("default_payment_method")
	params.AddExpand("default_source")
	sub, err := subscription.Get(subID, params)
	if err != nil {
		return nil, fmt.Errorf("stripe: get subscription: %w", err)
	}
	return p.snapshotFromSubscription(sub), nil
}

// GetDefaultPaymentMethod returns the customer's default card: the
// invoice_settings.default_payment_method, then the legacy default_source.
// A card set on a subscription overrides both; see
// domain.SubscriptionSnapshot.PaymentMethod from GetSubscription.
func (p *Provider) GetDefaultPaymentMethod(ctx context.Context, customerID string) (*domain.PaymentMethodCard, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	if customerID == "" {
		return nil, nil
	}
	params := &stripesdk.CustomerParams{}
	params.AddExpand("invoice_settings.default_payment_method")
	params.AddExpand("default_source")
	params.Context = ctx
	cust, err := customer.Get(customerID, params)
	if err != nil {
		return nil, fmt.Errorf("stripe: get customer: %w", err)
	}
	if cust == nil {
		return nil, nil
	}
	if cust.InvoiceSettings != nil {
		if card := paymentMethodCard(cust.InvoiceSettings.DefaultPaymentMethod); card != nil {
			return card, nil
		}
	}
	return sourceCard(cust.DefaultSource), nil
}

const (
	stripeInvoicePageLimit = 100
	maxInvoiceListScan     = 500
)

func (p *Provider) ListInvoices(ctx context.Context, customerID string, page, limit int) ([]domain.InvoiceItem, int, error) {
	if !p.cfg.Enabled {
		return nil, 0, domain.ErrProviderDisabled
	}
	if customerID == "" {
		return []domain.InvoiceItem{}, 0, nil
	}
	if page <= 0 {
		page = 1
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}

	offset := (page - 1) * limit
	scanCap := offset + limit
	if scanCap < stripeInvoicePageLimit {
		scanCap = stripeInvoicePageLimit
	}
	if scanCap > maxInvoiceListScan {
		scanCap = maxInvoiceListScan
	}

	total := 0
	hasMore := false
	items := make([]domain.InvoiceItem, 0, limit)

	params := &stripesdk.InvoiceListParams{Customer: stripesdk.String(customerID)}
	params.Limit = stripesdk.Int64(stripeInvoicePageLimit)
	params.Context = ctx
	iter := invoice.List(params)
	for iter.Next() {
		inv := iter.Invoice()
		if inv == nil {
			continue
		}
		if total >= offset && len(items) < limit {
			created := time.Unix(inv.Created, 0).UTC()
			items = append(items, domain.InvoiceItem{
				ID:               inv.ID,
				AmountUSD:        float64(invoiceDisplayAmount(inv)) / 100.0,
				AmountPaid:       inv.AmountPaid,
				AmountRemaining:  inv.AmountRemaining,
				Status:           string(inv.Status),
				Period:           created.Format("2006-01"),
				PDFURL:           inv.InvoicePDF,
				HostedInvoiceURL: inv.HostedInvoiceURL,
				CreatedAt:        created,
			})
		}
		total++
		if total >= scanCap {
			if meta := iter.Meta(); meta != nil && meta.HasMore {
				hasMore = true
			}
			break
		}
	}
	if err := iter.Err(); err != nil {
		return nil, 0, fmt.Errorf("stripe: list invoices: %w", err)
	}
	if hasMore && total <= offset+limit && total < maxInvoiceListScan {
		total++
	}
	return items, total, nil
}

// invoiceDisplayAmount picks the authoritative invoice amount in minor units so
// unpaid (open/uncollectible/void) invoices display their billed amount instead
// of $0 while keeping legacy paid-only fixtures backward compatible.
func invoiceDisplayAmount(inv *stripesdk.Invoice) int64 {
	if inv.AmountDue > 0 {
		return inv.AmountDue
	}
	if inv.Total != 0 {
		return inv.Total
	}
	return inv.AmountPaid
}

func (p *Provider) CreateBillingPortalSession(ctx context.Context, customerID, returnURL string) (*domain.PortalSessionResult, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	if customerID == "" {
		return nil, domain.ErrNoBillingCustomer
	}
	if returnURL == "" {
		return nil, fmt.Errorf("%w: return_url required", domain.ErrInvalidInput)
	}

	params := &stripesdk.BillingPortalSessionParams{
		Customer:  stripesdk.String(customerID),
		ReturnURL: stripesdk.String(returnURL),
	}
	params.Context = ctx
	sess, err := billingportalsession.New(params)
	if err != nil {
		return nil, fmt.Errorf("stripe: create billing portal session: %w", err)
	}
	return &domain.PortalSessionResult{URL: sess.URL}, nil
}

func (p *Provider) PreviewSubscriptionChange(ctx context.Context, customerID, subID string, in domain.SubscriptionPreviewInput) (*domain.SubscriptionPreview, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	if subID == "" {
		return &domain.SubscriptionPreview{
			Currency:        "usd",
			AmountDueNow:    0,
			TargetPlan:      in.Plan,
			TargetInterval:  in.Interval,
			Mode:            in.Mode,
			ImmediateCharge: true,
			Message:         "new subscription will be created through checkout",
		}, nil
	}

	current, err := subscription.Get(subID, &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return nil, fmt.Errorf("stripe: get current subscription: %w", err)
	}
	item, err := primarySubscriptionItem(current)
	if err != nil {
		return nil, err
	}

	targetPriceID := p.cfg.PriceFor(in.Plan, in.Interval)
	if targetPriceID == "" {
		return nil, fmt.Errorf("%w: plan=%s interval=%s", domain.ErrPriceNotFound, in.Plan, in.Interval)
	}

	preview := &domain.SubscriptionPreview{
		Currency:       string(current.Currency),
		TargetPlan:     in.Plan,
		TargetInterval: in.Interval,
		Mode:           in.Mode,
	}
	if end := unixToTimePtr(current.CurrentPeriodEnd); end != nil {
		preview.CurrentPeriodEnd = end
	} else if trialEnd := unixToTimePtr(current.TrialEnd); trialEnd != nil {
		preview.CurrentPeriodEnd = trialEnd
	}

	if isTrialingSubscription(current) {
		if preview.Currency == "" {
			preview.Currency = "usd"
		}
		preview.Mode = domain.ChangeModeImmediateProrated
		preview.ImmediateCharge = false
		preview.EffectiveAtPeriodEnd = false
		if next := unixToTimePtr(current.TrialEnd); next != nil {
			preview.NextBillingAt = next
		} else {
			preview.NextBillingAt = unixToTimePtr(current.CurrentPeriodEnd)
		}
		if preview.CurrentPeriodEnd == nil {
			preview.CurrentPeriodEnd = preview.NextBillingAt
		}
		preview.Message = "billing for the selected plan will begin when the current trial ends"
		return preview, nil
	}

	if in.Mode == domain.ChangeModePeriodEnd {
		preview.ImmediateCharge = false
		preview.EffectiveAtPeriodEnd = true
		preview.NextBillingAt = unixToTimePtr(current.CurrentPeriodEnd)
		preview.Message = "change will take effect at the next renewal"
		return preview, nil
	}

	// Create Preview Invoice: the Upcoming Invoice API rejects
	// billing_mode=flexible subscriptions (see PreviewEndTrial).
	params := &stripesdk.Params{Context: ctx}
	params.AddExtra("customer", customerID)
	params.AddExtra("subscription", subID)
	params.AddExtra("subscription_details[items][0][id]", item.ID)
	params.AddExtra("subscription_details[items][0][price]", targetPriceID)
	params.AddExtra("subscription_details[proration_behavior]", "always_invoice")
	if in.Mode == domain.ChangeModeImmediateResetCycle {
		params.AddExtra("subscription_details[billing_cycle_anchor]", "now")
	} else {
		params.AddExtra("subscription_details[billing_cycle_anchor]", "unchanged")
	}
	upcoming, err := createPreviewInvoice(params)
	if err != nil {
		return nil, fmt.Errorf("stripe: preview subscription change: %w", err)
	}
	if upcoming == nil {
		return nil, fmt.Errorf("%w: stripe returned an empty invoice preview", domain.ErrInvalidInput)
	}

	if preview.Currency == "" && upcoming.Currency != "" {
		preview.Currency = string(upcoming.Currency)
	}
	if preview.Currency == "" {
		preview.Currency = "usd"
	}
	amountDue := upcoming.AmountDue
	if amountDue < 0 {
		amountDue = 0
	}
	preview.AmountDueNow = float64(amountDue) / 100.0
	preview.ImmediateCharge = amountDue > 0
	if upcoming.Lines != nil {
		var unusedCredit int64
		for _, line := range upcoming.Lines.Data {
			if line == nil || line.SubscriptionItem == nil || line.SubscriptionItem.ID != item.ID {
				continue
			}
			if line.Proration && line.Amount < 0 {
				unusedCredit -= line.Amount
			}
			// NextPaymentAttempt is collection of this invoice, not renewal.
			// The new recurring line supplies the end of the new billing cycle.
			if !line.Proration && line.Price != nil && line.Price.ID == targetPriceID && line.Period != nil {
				preview.NextBillingAt = unixToTimePtr(line.Period.End)
			}
		}
		if !upcoming.Lines.HasMore {
			preview.UnusedCreditAmount = &unusedCredit
		}
	}
	if preview.NextBillingAt == nil && in.Mode != domain.ChangeModeImmediateResetCycle {
		preview.NextBillingAt = unixToTimePtr(current.CurrentPeriodEnd)
	}
	if in.Mode == domain.ChangeModeImmediateResetCycle {
		preview.Message = "subscription will switch now and restart the billing cycle"
	} else {
		preview.Message = "subscription will switch now with prorated billing"
	}
	return preview, nil
}

// isTrialingSubscription identifies subscriptions Stripe still considers in a
// trial period so plan and interval changes never send conflicting billing
// cycle anchor or immediate-charge parameters.
func isTrialingSubscription(current *stripesdk.Subscription) bool {
	return current != nil && current.Status == stripesdk.SubscriptionStatusTrialing
}

// primarySubscriptionItem validates the minimum Stripe shape required by all
// subscription mutation paths. Provider responses are external input: a
// partial object must fail closed instead of panicking or issuing an update
// without a concrete subscription item.
func primarySubscriptionItem(current *stripesdk.Subscription) (*stripesdk.SubscriptionItem, error) {
	if current == nil || current.Items == nil || len(current.Items.Data) == 0 || current.Items.Data[0] == nil {
		return nil, fmt.Errorf("%w: missing subscription item", domain.ErrInvalidInput)
	}
	item := current.Items.Data[0]
	if strings.TrimSpace(item.ID) == "" {
		return nil, fmt.Errorf("%w: missing subscription item id", domain.ErrInvalidInput)
	}
	return item, nil
}

func scheduleSourceSubscriptionItem(current *stripesdk.Subscription) (*stripesdk.SubscriptionItem, error) {
	item, err := primarySubscriptionItem(current)
	if err != nil {
		return nil, err
	}
	if item.Price == nil || strings.TrimSpace(item.Price.ID) == "" {
		return nil, fmt.Errorf("%w: missing subscription item price", domain.ErrInvalidInput)
	}
	if item.Quantity <= 0 {
		return nil, fmt.Errorf("%w: invalid subscription item quantity", domain.ErrInvalidInput)
	}
	return item, nil
}

func validSubscriptionScheduleID(schedule *stripesdk.SubscriptionSchedule) (string, error) {
	if schedule == nil || strings.TrimSpace(schedule.ID) == "" {
		return "", fmt.Errorf("%w: stripe returned an empty subscription schedule", domain.ErrInvalidInput)
	}
	return strings.TrimSpace(schedule.ID), nil
}

// snapshotFromSubscription maps a stripe.Subscription to a domain snapshot.
func (p *Provider) snapshotFromSubscription(sub *stripesdk.Subscription) *domain.SubscriptionSnapshot {
	snap := &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: sub.ID,
		Status:                 normalizeStripeStatus(string(sub.Status)),
		CancelAtPeriodEnd:      sub.CancelAtPeriodEnd,
	}
	if sub.Customer != nil {
		snap.ProviderCustomerID = sub.Customer.ID
	}
	if start := unixToTimePtr(sub.CurrentPeriodStart); start != nil {
		snap.PeriodStart = start
	} else if sub.Status == stripesdk.SubscriptionStatusTrialing {
		snap.PeriodStart = unixToTimePtr(sub.TrialStart)
	}
	if end := unixToTimePtr(sub.CurrentPeriodEnd); end != nil {
		snap.PeriodEnd = end
	} else if sub.Status == stripesdk.SubscriptionStatusTrialing {
		snap.PeriodEnd = unixToTimePtr(sub.TrialEnd)
	}
	if trialEnd := unixToTimePtr(sub.TrialEnd); trialEnd != nil {
		snap.TrialEnd = trialEnd
	}
	if cancelAt := unixToTimePtr(sub.CancelAt); cancelAt != nil {
		snap.CancelEffectiveAt = cancelAt
	} else if sub.CancelAtPeriodEnd && snap.PeriodEnd != nil {
		snap.CancelEffectiveAt = snap.PeriodEnd
	}
	if sub.Items != nil && len(sub.Items.Data) > 0 && sub.Items.Data[0] != nil && sub.Items.Data[0].Price != nil {
		price := sub.Items.Data[0].Price
		snap.ProviderPriceID = price.ID
		if price.Product != nil {
			snap.ProviderProductID = price.Product.ID
		}
		if price.Recurring != nil {
			switch price.Recurring.Interval {
			case stripesdk.PriceRecurringIntervalMonth:
				snap.Interval = domain.IntervalMonthly
			case stripesdk.PriceRecurringIntervalYear:
				snap.Interval = domain.IntervalYearly
			}
		}
		plan, _ := p.cfg.PlanForPrice(price.ID)
		snap.Plan = plan
	}
	if sub.PendingUpdate != nil {
		snap.PendingPayment = &domain.PendingPayment{ExpiresAt: unixToTimePtr(sub.PendingUpdate.ExpiresAt)}
		if sub.LatestInvoice != nil {
			snap.PendingPayment.InvoiceURL = sub.LatestInvoice.HostedInvoiceURL
			snap.PendingPayment.AmountDue = sub.LatestInvoice.AmountDue
			snap.PendingPayment.Currency = string(sub.LatestInvoice.Currency)
		}
	}
	if inv := sub.LatestInvoice; inv != nil && inv.Status == stripesdk.InvoiceStatusOpen {
		snap.OpenInvoice = &domain.OpenInvoice{
			ID:                 inv.ID,
			HostedURL:          inv.HostedInvoiceURL,
			AmountDue:          inv.AmountDue,
			Currency:           strings.ToLower(string(inv.Currency)),
			BillingReason:      string(inv.BillingReason),
			CreatedAt:          unixToTimePtr(inv.Created),
			NextPaymentAttempt: unixToTimePtr(inv.NextPaymentAttempt),
		}
	}
	snap.PaymentMethod = subscriptionCard(sub)
	if sub.Schedule != nil && !isTerminalScheduleStatus(sub.Schedule.Status) && sub.Schedule.CurrentPhase != nil {
		for _, phase := range sub.Schedule.Phases {
			if phase.StartDate >= sub.Schedule.CurrentPhase.EndDate && len(phase.Items) > 0 && phase.Items[0].Price != nil {
				plan, interval := p.cfg.PlanForPrice(phase.Items[0].Price.ID)
				snap.ScheduledChange = &domain.ScheduledChange{Plan: plan, Interval: interval, EffectiveAt: unixToTimePtr(phase.StartDate)}
				break
			}
		}
	}
	return snap
}

// CancelScheduledChange releases the schedule without cancelling the subscription.
func (p *Provider) CancelScheduledChange(ctx context.Context, subID string) error {
	if !p.Enabled() {
		return domain.ErrProviderDisabled
	}
	sub, err := subscription.Get(subID, &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return fmt.Errorf("stripe: get scheduled subscription: %w", err)
	}
	if sub.Schedule == nil || sub.Schedule.ID == "" {
		return nil
	}
	_, err = subscriptionschedule.Release(sub.Schedule.ID, &stripesdk.SubscriptionScheduleReleaseParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return fmt.Errorf("stripe: release schedule: %w", err)
	}
	return nil
}

// EndTrialNow ends a trialing subscription immediately, clears any pending
// cancellation scheduled during the trial, and attempts immediate invoicing.
func (p *Provider) EndTrialNow(ctx context.Context, subID string) (*domain.EndTrialResult, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return nil, fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}

	readParams := &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}}
	readParams.AddExpand("schedule")
	current, err := subscription.Get(subID, readParams)
	if err != nil {
		return nil, fmt.Errorf("stripe: get current subscription: %w", err)
	}
	if !isTrialingSubscription(current) {
		return nil, domain.ErrSubscriptionNotTrialing
	}
	if err := p.releaseCompletedSchedule(ctx, current); err != nil {
		return nil, err
	}
	// If the first payment fails and the customer pays the invoice with
	// another card, that card must become the subscription's card. Separate
	// request: Stripe rejects payment_settings with pending_if_incomplete.
	if err := p.ensureSaveDefaultPaymentMethod(ctx, current); err != nil {
		return nil, err
	}

	// pending_if_incomplete: if the first payment fails or needs
	// authentication, Stripe keeps the subscription as it is (still trialing,
	// same trial end, same pending cancellation) and holds the change as a
	// pending update until the invoice is paid or the update expires
	// (verified in the Stripe sandbox, 2026-12-20). allow_incomplete would end
	// the trial and leave the subscription past_due instead.
	params := &stripesdk.SubscriptionParams{
		TrialEndNow:     stripesdk.Bool(true),
		PaymentBehavior: stripesdk.String("pending_if_incomplete"),
	}
	// Clear pending cancellation if the user scheduled cancel while trialing.
	// Stripe rejects sending cancel_at_period_end and cancel_at together.
	// cancel_at_period_end=false joins the pending update (it applies only
	// once the payment succeeds); pending_if_incomplete rejects cancel_at
	// (sandbox, 2026-12-20), so an explicit cancel_at is cleared first in an
	// update of its own: the user asked to start paying. It is not set again
	// when that payment fails: the invoice can still be paid later, and a
	// restored cancel_at would then end the subscription just paid for.
	if current.CancelAtPeriodEnd {
		params.CancelAtPeriodEnd = stripesdk.Bool(false)
	} else if current.CancelAt > 0 {
		clearParams := &stripesdk.SubscriptionParams{}
		clearParams.AddExtra("cancel_at", "")
		clearParams.Context = ctx
		if _, err := subscription.Update(subID, clearParams); err != nil {
			return nil, fmt.Errorf("stripe: clear cancel_at before ending trial: %w", err)
		}
	}
	params.AddExpand("latest_invoice")
	params.AddExpand("latest_invoice.payment_intent")
	// A failed attempt leaves trial_end unchanged, so the latest invoice
	// (the failed one) keeps a later attempt from replaying its response.
	latestInvoiceID := ""
	if current.LatestInvoice != nil {
		latestInvoiceID = current.LatestInvoice.ID
	}
	params.SetIdempotencyKey(stableIdempotencyKey("end-trial", subID, strconv.FormatInt(current.TrialEnd, 10), latestInvoiceID))
	params.Context = ctx

	updated, err := subscription.Update(subID, params)
	if err != nil {
		return nil, fmt.Errorf("stripe: end trial: %w", err)
	}
	if updated == nil {
		return nil, fmt.Errorf("%w: stripe returned an empty updated subscription", domain.ErrInvalidInput)
	}

	snap := p.snapshotFromSubscription(updated)
	snap.ProductType = domain.ProductSubscription
	if updated.LatestInvoice != nil && updated.LatestInvoice.Lines != nil {
		if snap.PeriodStart == nil || snap.PeriodEnd == nil {
			if start, end := recurringLinePeriod(updated.LatestInvoice.Lines.Data, "", ""); end != nil {
				if snap.PeriodStart == nil {
					snap.PeriodStart = start
				}
				if snap.PeriodEnd == nil {
					snap.PeriodEnd = end
				}
			}
		}
	}

	paymentStatus := classifyEndTrialPayment(updated)
	if paymentStatus != domain.EndTrialPaymentPaid && snap.Status == domain.StatusActive {
		// Never report an unpaid subscription as active.
		snap.Status = domain.StatusPastDue
	}

	res := &domain.EndTrialResult{
		ProviderSubscriptionID: updated.ID,
		Snapshot:               *snap,
		PaymentStatus:          paymentStatus,
		Currency:               strings.ToLower(strings.TrimSpace(string(updated.Currency))),
	}
	if inv := updated.LatestInvoice; inv != nil {
		res.InvoiceID = inv.ID
		res.InvoiceStatus = string(inv.Status)
		res.HostedInvoiceURL = inv.HostedInvoiceURL
		res.AmountPaid = inv.AmountPaid
		res.AmountDue = inv.AmountDue
		if inv.Currency != "" {
			res.Currency = strings.ToLower(strings.TrimSpace(string(inv.Currency)))
		}
	}
	if res.Currency == "" {
		res.Currency = "usd"
	}

	slog.InfoContext(
		ctx,
		"stripe: trial ended early",
		"subscription_id", subID,
		"status", res.Snapshot.Status,
		"payment_status", res.PaymentStatus,
		"invoice_id", res.InvoiceID,
	)
	return res, nil
}

// PreviewEndTrial previews the immediate invoice and next billing date when
// ending a trialing subscription now.
func (p *Provider) PreviewEndTrial(ctx context.Context, customerID, subID string) (*domain.EndTrialPreview, error) {
	if !p.cfg.Enabled {
		return nil, domain.ErrProviderDisabled
	}
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return nil, fmt.Errorf("%w: subscription_id required", domain.ErrInvalidInput)
	}

	current, err := subscription.Get(subID, &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return nil, fmt.Errorf("stripe: get current subscription: %w", err)
	}
	if !isTrialingSubscription(current) {
		return nil, domain.ErrSubscriptionNotTrialing
	}

	customerID = strings.TrimSpace(customerID)
	if customerID == "" && current.Customer != nil {
		customerID = strings.TrimSpace(current.Customer.ID)
	}

	snap := p.snapshotFromSubscription(current)
	var itemID, priceID string
	if item, err := primarySubscriptionItem(current); err == nil {
		itemID = item.ID
		if item.Price != nil {
			priceID = item.Price.ID
		}
	}

	// Create Preview Invoice (POST /v1/invoices/create_preview), not the
	// Upcoming Invoice API: Stripe rejects the latter for subscriptions with
	// billing_mode=flexible (verified in the sandbox, 2026-12-20; both modes
	// work here). stripe-go v76 has no helper for it, so it goes through the
	// SDK backend with the same key and API version.
	params := &stripesdk.Params{Context: ctx}
	params.AddExtra("subscription", subID)
	params.AddExtra("subscription_details[trial_end]", "now")
	if customerID != "" {
		params.AddExtra("customer", customerID)
	}
	if current.CancelAtPeriodEnd {
		params.AddExtra("subscription_details[cancel_at_period_end]", "false")
	} else if current.CancelAt > 0 {
		params.AddExtra("subscription_details[cancel_at]", "")
	}
	upcoming, err := createPreviewInvoice(params)
	if err != nil {
		return nil, fmt.Errorf("stripe: preview end trial: %w", err)
	}
	if upcoming == nil {
		return nil, fmt.Errorf("%w: stripe returned an empty invoice preview", domain.ErrInvalidInput)
	}

	currency := strings.ToLower(strings.TrimSpace(string(upcoming.Currency)))
	if currency == "" {
		currency = strings.ToLower(strings.TrimSpace(string(current.Currency)))
	}
	if currency == "" {
		currency = "usd"
	}
	amountDue := upcoming.AmountDue
	if amountDue < 0 {
		amountDue = 0
	}

	currentTrialEnd := unixToTimePtr(current.TrialEnd)
	if currentTrialEnd == nil {
		currentTrialEnd = unixToTimePtr(current.CurrentPeriodEnd)
	}

	var nextBillingAt *time.Time
	if upcoming.Lines != nil {
		_, nextBillingAt = recurringLinePeriod(upcoming.Lines.Data, itemID, priceID)
	}
	if nextBillingAt == nil && upcoming.PeriodEnd > upcoming.PeriodStart {
		nextBillingAt = unixToTimePtr(upcoming.PeriodEnd)
	}

	return &domain.EndTrialPreview{
		Plan:            snap.Plan,
		Interval:        snap.Interval,
		Currency:        currency,
		AmountDue:       amountDue,
		CurrentTrialEnd: currentTrialEnd,
		NextBillingAt:   nextBillingAt,
		PeriodEnd:       nextBillingAt,
		Message:         "ending the trial now will charge the subscription immediately and start the paid billing period",
	}, nil
}

// createPreviewInvoice calls Create Preview Invoice
// (POST /v1/invoices/create_preview) through the SDK backend.
func createPreviewInvoice(params *stripesdk.Params) (*stripesdk.Invoice, error) {
	inv := &stripesdk.Invoice{}
	if err := stripesdk.GetBackend(stripesdk.APIBackend).Call(http.MethodPost, "/v1/invoices/create_preview", stripesdk.Key, params, inv); err != nil {
		return nil, err
	}
	return inv, nil
}

func classifyEndTrialPayment(sub *stripesdk.Subscription) domain.EndTrialPaymentStatus {
	var (
		inv      *stripesdk.Invoice
		piStatus stripesdk.PaymentIntentStatus
	)
	if sub != nil && sub.LatestInvoice != nil {
		inv = sub.LatestInvoice
		if inv.PaymentIntent != nil {
			piStatus = inv.PaymentIntent.Status
		}
	}
	if piStatus == stripesdk.PaymentIntentStatusRequiresAction {
		return domain.EndTrialPaymentRequiresAction
	}
	if sub != nil && sub.Status == stripesdk.SubscriptionStatusActive {
		if inv == nil || inv.Status == stripesdk.InvoiceStatusPaid {
			return domain.EndTrialPaymentPaid
		}
		if inv.Status != stripesdk.InvoiceStatusOpen && inv.Status != stripesdk.InvoiceStatusUncollectible && inv.AmountRemaining == 0 {
			return domain.EndTrialPaymentPaid
		}
	}
	return domain.EndTrialPaymentFailed
}

func recurringLinePeriod(lines []*stripesdk.InvoiceLineItem, itemID, priceID string) (*time.Time, *time.Time) {
	var fallbackStart, fallbackEnd *time.Time
	for _, line := range lines {
		if line == nil || line.Proration || line.Period == nil || line.Period.End <= 0 {
			continue
		}
		start := unixToTimePtr(line.Period.Start)
		end := unixToTimePtr(line.Period.End)
		if fallbackEnd == nil {
			fallbackStart, fallbackEnd = start, end
		}
		if itemID != "" && line.SubscriptionItem != nil && line.SubscriptionItem.ID == itemID {
			return start, end
		}
		if priceID != "" && line.Price != nil && line.Price.ID == priceID {
			return start, end
		}
	}
	return fallbackStart, fallbackEnd
}

// Compile-time check that Provider satisfies port.Provider and optional capabilities.
var _ port.Provider = (*Provider)(nil)
var _ port.TrialEnder = (*Provider)(nil)

func unixToTimePtr(ts int64) *time.Time {
	if ts <= 0 {
		return nil
	}
	t := time.Unix(ts, 0).UTC()
	return &t
}

// releaseCompletedSchedule detaches a schedule only after all future phases
// have become current. Otherwise conflicting mutations require explicit removal.
func (p *Provider) releaseCompletedSchedule(ctx context.Context, sub *stripesdk.Subscription) error {
	if sub.PendingUpdate != nil {
		return domain.ErrPendingSubscriptionChange
	}
	schedule := sub.Schedule
	if schedule == nil || schedule.ID == "" || isTerminalScheduleStatus(schedule.Status) {
		return nil
	}
	if schedule.CurrentPhase == nil || len(schedule.Phases) == 0 {
		return domain.ErrPendingSubscriptionChange
	}
	for _, phase := range schedule.Phases {
		if phase.StartDate > schedule.CurrentPhase.StartDate {
			return domain.ErrPendingSubscriptionChange
		}
	}
	if _, err := subscriptionschedule.Release(schedule.ID, &stripesdk.SubscriptionScheduleReleaseParams{Params: stripesdk.Params{Context: ctx}}); err != nil {
		return fmt.Errorf("stripe: release completed schedule: %w", err)
	}
	return nil
}

func isTerminalScheduleStatus(status stripesdk.SubscriptionScheduleStatus) bool {
	switch status {
	case stripesdk.SubscriptionScheduleStatusReleased,
		stripesdk.SubscriptionScheduleStatusCompleted,
		stripesdk.SubscriptionScheduleStatusCanceled:
		return true
	default:
		return false
	}
}

var _ port.CheckoutSessionExpirer = (*Provider)(nil)
