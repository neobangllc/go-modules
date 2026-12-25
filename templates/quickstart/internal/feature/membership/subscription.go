package membership

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"gorm.io/gorm"
)

// Subscription is the subscription object of GET /account/membership: its
// state as every page shows it, what it gives now and what the customer can
// do. The web app (lib/billing-state.ts AccountSubscription) reads it
// instead of Stripe's raw status.
type Subscription struct {
	State SubscriptionState `json:"state"`
	// Plan is the subscribed billing plan (starter, pro, premium,
	// lifetime: the names checkout and GET /stripe/subscription use; still
	// the plan when past due); null when free.
	Plan *string `json:"plan"`
	// EntitledPlan is the billing plan in force now: free when past due;
	// an administrator's plan counts.
	EntitledPlan string     `json:"entitled_plan"`
	Interval     *string    `json:"interval"`
	TrialEnd     *time.Time `json:"trial_end"`
	// PeriodEnd is the end of the period: the trial end in a trial, the
	// last day of access when set to cancel.
	PeriodEnd *time.Time `json:"period_end"`
	// OverdueSince is when the unpaid invoice of a past-due subscription
	// was issued; AutoCancelAt about when Stripe stops retrying it and
	// cancels the subscription (PastDueRetryWindow later).
	OverdueSince *time.Time `json:"overdue_since"`
	AutoCancelAt *time.Time `json:"auto_cancel_at"`
	// HasSubscribed tells a first subscription from a new one.
	HasSubscribed bool `json:"has_subscribed"`
	// FirstPaymentFailed: past due on the first charge after the trial
	// (nothing was ever paid), not a renewal.
	FirstPaymentFailed bool `json:"first_payment_failed"`
	// PendingPayment is a change (ending the trial early, a plan change)
	// whose payment failed or needs authentication; the state is the one
	// before it.
	PendingPayment *PendingPayment `json:"pending_payment"`
	// PayURL is Stripe's page to pay the unpaid invoice: the past-due one,
	// or the pending change's.
	PayURL  *string  `json:"pay_url"`
	Actions []string `json:"actions"`
}

// PendingPayment is a change waiting for its payment.
type PendingPayment struct {
	// Reason is end_trial or change_plan.
	Reason    string     `json:"reason"`
	ExpiresAt *time.Time `json:"expires_at"`
	// Amount is in the currency's minor units (cents).
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// The actions of Subscription.Actions.
const (
	ActionSubscribe           = "subscribe"
	ActionStartPaidNow        = "start_paid_now"
	ActionChangePlan          = "change_plan"
	ActionCancel              = "cancel"
	ActionResume              = "resume"
	ActionManagePaymentMethod = "manage_payment_method"
	ActionUpdatePaymentAndPay = "update_payment_and_pay"
	ActionCancelNow           = "cancel_now"
	ActionCompletePayment     = "complete_payment"
	PendingReasonEndTrial     = "end_trial"
	PendingReasonChangePlan   = "change_plan"
)

// PastDueRetryWindow is how long Stripe retries a failed invoice before it
// cancels the subscription: its default Smart Retries policy (up to 8
// tries within 2 weeks). Change it if the Stripe settings differ.
const PastDueRetryWindow = 14 * 24 * time.Hour

// LiveReader reads a subscription from the billing provider (go-modules'
// port.Provider): the unpaid invoice's payment page and amount, which the
// stored row does not keep.
type LiveReader interface {
	GetSubscription(ctx context.Context, providerSubscriptionID string) (*domain.SubscriptionSnapshot, error)
}

// SubscriptionOf is userID's Subscription at now. live (may be nil) is
// asked only for a past-due subscription or a pending payment; without it
// those fields that need it are null.
func SubscriptionOf(ctx context.Context, db *gorm.DB, live LiveReader, userID string, now time.Time) (Subscription, error) {
	out := Subscription{State: StateFree, EntitledPlan: "free"}
	userID = strings.TrimSpace(userID)
	if db == nil || userID == "" {
		out.Actions = actionsOf(out, Standing{State: StateFree})
		return out, nil
	}
	billing := db.WithContext(ctx).Migrator().HasTable(&domain.BillingSubscription{})
	states, err := LoadStates(ctx, db, []string{userID}, now, billing)
	if err != nil {
		return out, err
	}
	state := states[userID]
	if state.Membership.Active && state.Membership.Plan != "" {
		out.EntitledPlan = strings.ToLower(state.Membership.Plan)
	}
	st := StandingOf(state.Subscription, now)
	out.State, out.HasSubscribed = st.State, st.HasSubscribed
	if st.State != StateFree {
		out.Plan = strPtr(st.Plan)
		if st.Interval != "" {
			out.Interval = strPtr(st.Interval)
		}
	}
	switch st.State {
	case StateTrialing, StateTrialCanceled:
		out.TrialEnd, out.PeriodEnd = st.TrialEnd, st.TrialEnd
	case StateActiveCanceled:
		out.PeriodEnd = st.Until
	case StateActive, StatePastDue:
		out.PeriodEnd = st.PeriodEnd
	}
	if st.Plan == string(domain.PlanLifetime) {
		out.Interval, out.PeriodEnd = nil, nil
	}

	var snap *domain.SubscriptionSnapshot
	if (st.State == StatePastDue || st.PendingPayment != nil) && live != nil && state.Subscription != nil && state.Subscription.ProviderSubscriptionID != "" {
		snap, err = live.GetSubscription(ctx, state.Subscription.ProviderSubscriptionID)
		if err != nil {
			slog.WarnContext(ctx, "subscription: read from billing provider", "user_id", userID, "error", err)
			snap = nil
		}
	}

	if st.State == StatePastDue {
		if snap != nil && snap.OpenInvoice != nil {
			out.OverdueSince = snap.OpenInvoice.CreatedAt
			out.PayURL = nonEmpty(snap.OpenInvoice.HostedURL)
		}
		if out.OverdueSince == nil {
			out.OverdueSince = overdueSince(ctx, db, state.Subscription.ProviderSubscriptionID)
		}
		if out.OverdueSince != nil {
			at := out.OverdueSince.Add(PastDueRetryWindow)
			out.AutoCancelAt = &at
		}
		out.FirstPaymentFailed = !everPaid(ctx, db, state.Subscription.ProviderSubscriptionID)
	} else if pending := st.PendingPayment; pending != nil {
		// A fresh read wins: the payment may have gone through or expired.
		if snap != nil {
			pending = snap.PendingPayment
		}
		if pending != nil {
			reason := PendingReasonChangePlan
			if st.InTrial() {
				reason = PendingReasonEndTrial
			}
			out.PendingPayment = &PendingPayment{Reason: reason, ExpiresAt: pending.ExpiresAt, Amount: pending.AmountDue, Currency: strings.ToLower(pending.Currency)}
			out.PayURL = nonEmpty(pending.InvoiceURL)
			if out.PayURL == nil && snap != nil && snap.OpenInvoice != nil {
				out.PayURL = nonEmpty(snap.OpenInvoice.HostedURL)
			}
		}
	}
	out.Actions = actionsOf(out, st)
	return out, nil
}

// actionsOf is what the customer can do in s (#94's table).
func actionsOf(s Subscription, st Standing) []string {
	if s.PendingPayment != nil {
		// Other changes wait until the payment is completed or expires.
		// Canceling stays available: the billing module voids the pending
		// invoice first and refuses (409 subscription_change_pending) if
		// it was paid in the meantime.
		if s.State == StateTrialing || s.State == StateActive {
			return []string{ActionCompletePayment, ActionCancel, ActionManagePaymentMethod}
		}
		return []string{ActionCompletePayment, ActionManagePaymentMethod}
	}
	if st.Plan == string(domain.PlanLifetime) {
		return []string{}
	}
	switch s.State {
	case StateTrialing:
		return []string{ActionStartPaidNow, ActionChangePlan, ActionCancel}
	case StateTrialCanceled:
		return []string{ActionResume, ActionStartPaidNow}
	case StateActive:
		return []string{ActionChangePlan, ActionCancel, ActionManagePaymentMethod}
	case StateActiveCanceled:
		return []string{ActionResume, ActionManagePaymentMethod}
	case StatePastDue:
		return []string{ActionUpdatePaymentAndPay, ActionCancelNow}
	}
	return []string{ActionSubscribe}
}

// overdueSince is when the subscription's first failed payment since its
// last paid invoice was received (a webhook), when the provider could not
// be read. PostgreSQL only.
func overdueSince(ctx context.Context, db *gorm.DB, sub string) *time.Time {
	sub = strings.TrimSpace(sub)
	if sub == "" || db.Dialector.Name() != "postgres" || !db.WithContext(ctx).Migrator().HasTable(&domain.BillingEvent{}) {
		return nil
	}
	var at *time.Time
	err := db.WithContext(ctx).Raw(`SELECT MIN(f.created_at) FROM billing_events f
WHERE f.event_type = 'invoice.payment_failed' AND `+eventSubscription("f")+` = @sub
  AND f.created_at > COALESCE((SELECT MAX(p.created_at) FROM billing_events p WHERE p.event_type IN @paid AND `+eventSubscription("p")+` = @sub), 'epoch'::timestamptz)`,
		map[string]any{"sub": sub, "paid": paidEvents}).Scan(&at).Error
	if err != nil {
		slog.WarnContext(ctx, "subscription: overdue since", "error", err)
		return nil
	}
	return at
}

// everPaid reports whether any invoice of the subscription was paid with a
// positive amount. Unknown (not PostgreSQL, an error) counts as paid, so a
// renewal is never called the first payment.
func everPaid(ctx context.Context, db *gorm.DB, sub string) bool {
	sub = strings.TrimSpace(sub)
	if sub == "" || db.Dialector.Name() != "postgres" || !db.WithContext(ctx).Migrator().HasTable(&domain.BillingEvent{}) {
		return true
	}
	var n int64
	err := db.WithContext(ctx).Raw(`SELECT COUNT(1) FROM billing_events e
WHERE e.event_type IN @paid AND `+eventSubscription("e")+` = @sub
  AND COALESCE(NULLIF(e.payload->'data'->'object'->>'amount_paid', '')::bigint, 0) > 0`,
		map[string]any{"sub": sub, "paid": paidEvents}).Scan(&n).Error
	if err != nil {
		slog.WarnContext(ctx, "subscription: paid invoices", "error", err)
		return true
	}
	return n > 0
}

// eventSubscription is the subscription id of an invoice webhook (both
// Stripe API shapes).
func eventSubscription(alias string) string {
	return `COALESCE(` + alias + `.payload->'data'->'object'->>'subscription', ` + alias + `.payload->'data'->'object'->'parent'->'subscription_details'->>'subscription')`
}

// paidEvents are the webhooks of a paid invoice.
var paidEvents = []string{"invoice.paid", "invoice.payment_succeeded"}

func strPtr(s string) *string { return &s }

func nonEmpty(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

// CachedLive reads through to a LiveReader at most once per ttl for each
// subscription: GET /usage is read often, and a past-due or pending state
// changes when the customer pays, which a webhook then stores anyway.
type CachedLive struct {
	reader LiveReader
	ttl    time.Duration
	now    func() time.Time
	mu     sync.Mutex
	items  map[string]cachedSnapshot
}

type cachedSnapshot struct {
	snap *domain.SubscriptionSnapshot
	at   time.Time
}

// NewCachedLive caches reader's answers for ttl; nil reader gives nil.
func NewCachedLive(reader LiveReader, ttl time.Duration) *CachedLive {
	if reader == nil {
		return nil
	}
	return &CachedLive{reader: reader, ttl: ttl, now: time.Now, items: map[string]cachedSnapshot{}}
}

func (c *CachedLive) GetSubscription(ctx context.Context, id string) (*domain.SubscriptionSnapshot, error) {
	if c == nil {
		return nil, nil
	}
	now := c.now()
	c.mu.Lock()
	if item, ok := c.items[id]; ok && now.Sub(item.at) < c.ttl {
		c.mu.Unlock()
		return item.snap, nil
	}
	c.mu.Unlock()
	snap, err := c.reader.GetSubscription(ctx, id)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, item := range c.items {
		if now.Sub(item.at) >= c.ttl {
			delete(c.items, k)
		}
	}
	c.items[id] = cachedSnapshot{snap: snap, at: now}
	return snap, nil
}
