package domain

import "time"

// CheckoutInput is the provider-agnostic input for opening a hosted checkout.
type CheckoutInput struct {
	UserID      string
	Email       string
	CustomerID  string // optional, providers may require this
	ProductType ProductType
	Plan        PlanType
	Interval    BillingInterval
	PriceID     string // required for credits, optional for subscription
	Quantity    int64
	SuccessURL  string
	CancelURL   string
	TrialDays   int64 // 0 = no trial
	Metadata    map[string]string

	// CheckoutReservationID and CheckoutExpiresAt are assigned by the app
	// service for entitlement-bearing purchases. Providers use them to make a
	// reserved Checkout Session both idempotent and no longer lived than the
	// repository reservation.
	CheckoutReservationID string
	CheckoutExpiresAt     time.Time
}

// CheckoutResult is the result of CreateCheckout.
type CheckoutResult struct {
	SessionID   string
	CheckoutURL string
	// Optional read-only checkout facts for host analytics. These are not proof
	// of payment and must never grant entitlements.
	AmountTotal *int64
	Currency    string
	Livemode    *bool
	CreatedAt   *time.Time
	ExpiresAt   *time.Time
}

// CheckoutSessionState is the provider-side lifecycle state used to decide
// whether an entitlement checkout reservation can be safely replaced.
type CheckoutSessionState string

const (
	CheckoutSessionOpen     CheckoutSessionState = "open"
	CheckoutSessionComplete CheckoutSessionState = "complete"
	CheckoutSessionExpired  CheckoutSessionState = "expired"
	CheckoutSessionFailed   CheckoutSessionState = "failed"
)

type CheckoutSessionSnapshot struct {
	SessionID              string
	CheckoutURL            string
	ProviderSubscriptionID string
	State                  CheckoutSessionState
	PaymentStatus          string
}

// SubscriptionChangeInput describes a professional in-place plan change.
//
// Providers should keep the billing cycle unchanged by default and use
// prorated charging unless the host explicitly asks to reset the cycle.
type SubscriptionChangeInput struct {
	Plan     PlanType
	Interval BillingInterval
	Mode     SubscriptionChangeMode
}

// SubscriptionPreviewInput previews a subscription mutation before applying it.
type SubscriptionPreviewInput struct {
	Plan     PlanType
	Interval BillingInterval
	Mode     SubscriptionChangeMode
}

// SubscriptionPreview summarizes the expected commercial effect.
type SubscriptionPreview struct {
	Currency     string
	AmountDueNow float64
	// UnusedCreditAmount is the unused-time credit in currency minor units.
	// Nil means the provider did not supply a complete credit breakdown.
	UnusedCreditAmount   *int64
	CurrentPeriodEnd     *time.Time
	NextBillingAt        *time.Time
	TargetPlan           PlanType
	TargetInterval       BillingInterval
	Mode                 SubscriptionChangeMode
	ImmediateCharge      bool
	EffectiveAtPeriodEnd bool
	Message              string
}

// SubscriptionSnapshot is a provider-agnostic view of a subscription.
type SubscriptionSnapshot struct {
	ProviderSubscriptionID string
	ProviderCustomerID     string
	ProviderPriceID        string
	ProviderProductID      string
	ProductType            ProductType
	Plan                   PlanType
	Interval               BillingInterval
	Status                 SubscriptionStatus
	CancelAtPeriodEnd      bool
	PeriodStart            *time.Time
	PeriodEnd              *time.Time
	TrialEnd               *time.Time
	CancelEffectiveAt      *time.Time
	ScheduledChange        *ScheduledChange
	PendingPayment         *PendingPayment
	// OpenInvoice is the subscription's latest invoice while it is still
	// unpaid (open), for example the failed renewal of a past_due
	// subscription. Only provider reads that load the invoice set it.
	OpenInvoice *OpenInvoice `json:",omitempty"`
	// PaymentMethod is the card set on the subscription itself (Stripe
	// subscription default_payment_method, then default_source). The
	// provider charges it before the customer's default card. Only provider
	// reads that load it set it; nil means "not loaded or none on the
	// subscription", so callers fall back to the customer's default card.
	PaymentMethod *PaymentMethodCard `json:",omitempty"`
}

// OpenInvoice is an unpaid invoice the customer can still pay.
type OpenInvoice struct {
	ID            string `json:"id"`
	HostedURL     string `json:"hosted_invoice_url,omitempty"`
	AmountDue     int64  `json:"amount_due"`
	Currency      string `json:"currency"`
	BillingReason string `json:"billing_reason,omitempty"`
	// CreatedAt is when the invoice was issued (when the payment became due).
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// NextPaymentAttempt is the provider's next automatic retry, if any.
	NextPaymentAttempt *time.Time `json:"next_payment_attempt,omitempty"`
}

// PaymentMethodCard summarizes a default card on file.
type PaymentMethodCard struct {
	Brand    string
	Last4    string
	ExpMonth int64
	ExpYear  int64
}

// PortalSessionResult is the result of opening a hosted billing portal.
type PortalSessionResult struct {
	URL string
}

// InvoiceItem is a provider-agnostic invoice line.
type InvoiceItem struct {
	ID               string    `json:"ID"`
	AmountUSD        float64   `json:"AmountUSD"`
	AmountPaid       int64     `json:"AmountPaid"`
	AmountRemaining  int64     `json:"AmountRemaining"`
	Status           string    `json:"Status"`
	Period           string    `json:"Period"` // YYYY-MM
	PDFURL           string    `json:"PDFURL"`
	HostedInvoiceURL string    `json:"HostedInvoiceURL,omitempty"`
	CreatedAt        time.Time `json:"CreatedAt"`
}

// ScheduledChange describes the next scheduled billing phase.
type ScheduledChange struct {
	Plan        PlanType        `json:"plan"`
	Interval    BillingInterval `json:"billing_cycle"`
	EffectiveAt *time.Time      `json:"effective_at,omitempty"`
}

// PendingPayment means the requested change has not granted new entitlements.
type PendingPayment struct {
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	InvoiceURL string     `json:"invoice_url,omitempty"`
	AmountDue  int64      `json:"amount_due"`
	Currency   string     `json:"currency"`
}

// EndTrialPaymentStatus describes the immediate payment outcome when ending a
// subscription trial early.
type EndTrialPaymentStatus string

const (
	EndTrialPaymentPaid           EndTrialPaymentStatus = "paid"
	EndTrialPaymentRequiresAction EndTrialPaymentStatus = "requires_action"
	EndTrialPaymentFailed         EndTrialPaymentStatus = "payment_failed"
)

// EndTrialResult summarizes the provider outcome of ending a trial immediately.
type EndTrialResult struct {
	ProviderSubscriptionID string
	Snapshot               SubscriptionSnapshot
	PaymentStatus          EndTrialPaymentStatus
	InvoiceID              string
	InvoiceStatus          string
	HostedInvoiceURL       string
	AmountPaid             int64
	AmountDue              int64
	Currency               string
}

// EndTrialPreview summarizes the expected charge and next billing date when
// ending a trial immediately.
type EndTrialPreview struct {
	Plan            PlanType
	Interval        BillingInterval
	Currency        string
	AmountDue       int64
	CurrentTrialEnd *time.Time
	NextBillingAt   *time.Time
	PeriodEnd       *time.Time
	Message         string
}
