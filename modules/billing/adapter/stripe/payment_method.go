package stripe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	stripesdk "github.com/stripe/stripe-go/v76"
	"github.com/stripe/stripe-go/v76/customer"
	"github.com/stripe/stripe-go/v76/subscription"
)

// Stripe keeps two default cards: one on the subscription
// (subscription.default_payment_method) and one on the customer
// (customer.invoice_settings.default_payment_method). A subscription invoice
// is charged with the subscription's card first. Paying an invoice on the
// hosted invoice page only changes the customer's default card unless the
// subscription has payment_settings.save_default_payment_method=on_subscription,
// and the customer portal only changes the customer's default card. Without
// the two syncs below, renewals and plan changes keep charging the old card
// while the billing page shows the new one (sandbox, 2026-12-24).

// EnsureSubscriptionSavesPaymentMethod makes Stripe set the card that pays any
// of the subscription's invoices as the subscription's default card
// (port.PaymentMethodSyncer). It is a no-op when the setting is already on or
// the subscription has ended.
func (p *Provider) EnsureSubscriptionSavesPaymentMethod(ctx context.Context, subID string) error {
	if !p.cfg.Enabled {
		return domain.ErrProviderDisabled
	}
	subID = strings.TrimSpace(subID)
	if subID == "" {
		return nil
	}
	current, err := subscription.Get(subID, &stripesdk.SubscriptionParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return fmt.Errorf("stripe: read subscription payment settings: %w", err)
	}
	if !p.isConfiguredPlanSubscription(current) {
		// The Stripe account may be shared with other products; leave
		// their subscriptions alone.
		return nil
	}
	return p.ensureSaveDefaultPaymentMethod(ctx, current)
}

// ensureSaveDefaultPaymentMethod turns on save_default_payment_method for an
// already loaded subscription. Stripe rejects payment_settings together with
// payment_behavior=pending_if_incomplete (sandbox, 2026-12-24), so callers
// that change the subscription with pending_if_incomplete call this first, in
// a request of its own.
func (p *Provider) ensureSaveDefaultPaymentMethod(ctx context.Context, sub *stripesdk.Subscription) error {
	if sub == nil || sub.ID == "" || subscriptionEnded(sub.Status) || savesDefaultPaymentMethod(sub) {
		return nil
	}
	params := &stripesdk.SubscriptionParams{
		PaymentSettings: &stripesdk.SubscriptionPaymentSettingsParams{
			SaveDefaultPaymentMethod: stripesdk.String(string(stripesdk.SubscriptionPaymentSettingsSaveDefaultPaymentMethodOnSubscription)),
		},
	}
	params.Context = ctx
	if _, err := subscription.Update(sub.ID, params); err != nil {
		return fmt.Errorf("stripe: enable save_default_payment_method: %w", err)
	}
	slog.InfoContext(ctx, "stripe: subscription saves paying card as default", "subscription_id", sub.ID)
	return nil
}

// SyncCustomerDefaultPaymentMethod sets the customer's current default card
// (invoice_settings.default_payment_method) as the default card of each of the
// customer's subscriptions on a configured plan price that has not ended
// (port.PaymentMethodSyncer). It reads the customer instead of trusting the
// webhook payload, so a late or repeated event applies the customer's card as
// it is now rather than the one in the event. It returns how many
// subscriptions it changed; one failing subscription does not stop the
// others, and the failures are returned together.
func (p *Provider) SyncCustomerDefaultPaymentMethod(ctx context.Context, customerID string) (int, error) {
	if !p.cfg.Enabled {
		return 0, domain.ErrProviderDisabled
	}
	customerID = strings.TrimSpace(customerID)
	if customerID == "" {
		return 0, nil
	}
	cust, err := customer.Get(customerID, &stripesdk.CustomerParams{Params: stripesdk.Params{Context: ctx}})
	if err != nil {
		return 0, fmt.Errorf("stripe: read customer default payment method: %w", err)
	}
	if cust == nil || cust.Deleted || cust.InvoiceSettings == nil || cust.InvoiceSettings.DefaultPaymentMethod == nil {
		return 0, nil
	}
	pmID := strings.TrimSpace(cust.InvoiceSettings.DefaultPaymentMethod.ID)
	if pmID == "" {
		return 0, nil
	}

	listParams := &stripesdk.SubscriptionListParams{
		Customer: stripesdk.String(customerID),
		Status:   stripesdk.String("all"),
	}
	listParams.Context = ctx
	listParams.Limit = stripesdk.Int64(100)
	var targets []*stripesdk.Subscription
	iter := subscription.List(listParams)
	for iter.Next() {
		sub := iter.Subscription()
		if sub == nil || sub.ID == "" || subscriptionEnded(sub.Status) || !p.isConfiguredPlanSubscription(sub) {
			continue
		}
		if sub.DefaultPaymentMethod != nil && sub.DefaultPaymentMethod.ID == pmID && savesDefaultPaymentMethod(sub) {
			continue
		}
		targets = append(targets, sub)
	}
	if err := iter.Err(); err != nil {
		return 0, fmt.Errorf("stripe: list customer subscriptions: %w", err)
	}

	changed := 0
	var errs []error
	for _, sub := range targets {
		params := &stripesdk.SubscriptionParams{DefaultPaymentMethod: stripesdk.String(pmID)}
		if !savesDefaultPaymentMethod(sub) {
			// Same request: no pending_if_incomplete here, so Stripe accepts it
			// (also on incomplete subscriptions; sandbox, 2026-12-24).
			params.PaymentSettings = &stripesdk.SubscriptionPaymentSettingsParams{
				SaveDefaultPaymentMethod: stripesdk.String(string(stripesdk.SubscriptionPaymentSettingsSaveDefaultPaymentMethodOnSubscription)),
			}
		}
		params.Context = ctx
		if _, err := subscription.Update(sub.ID, params); err != nil {
			errs = append(errs, fmt.Errorf("stripe: set subscription %s default payment method: %w", sub.ID, err))
			continue
		}
		changed++
	}
	if changed > 0 {
		slog.InfoContext(ctx, "stripe: customer default card copied to subscriptions",
			"customer_id", customerID, "payment_method_id", pmID, "subscriptions", changed)
	}
	return changed, errors.Join(errs...)
}

// isConfiguredPlanSubscription reports whether the subscription's first item
// uses one of the configured plan prices, i.e. it belongs to this host.
func (p *Provider) isConfiguredPlanSubscription(sub *stripesdk.Subscription) bool {
	if sub == nil || sub.Items == nil || len(sub.Items.Data) == 0 || sub.Items.Data[0] == nil || sub.Items.Data[0].Price == nil {
		return false
	}
	plan, _ := p.cfg.PlanForPrice(sub.Items.Data[0].Price.ID)
	return plan != domain.PlanFree && plan != ""
}

func savesDefaultPaymentMethod(sub *stripesdk.Subscription) bool {
	return sub.PaymentSettings != nil &&
		sub.PaymentSettings.SaveDefaultPaymentMethod == stripesdk.SubscriptionPaymentSettingsSaveDefaultPaymentMethodOnSubscription
}

func subscriptionEnded(status stripesdk.SubscriptionStatus) bool {
	return status == stripesdk.SubscriptionStatusCanceled || status == stripesdk.SubscriptionStatusIncompleteExpired
}

// subscriptionCard returns the card set on the subscription itself, in the
// order Stripe charges: default_payment_method, then default_source. Both
// must be expanded; an unexpanded reference has no card details. A
// default_payment_method that is not a card (Link, a bank debit) is what
// Stripe charges, so default_source is not used in its place.
func subscriptionCard(sub *stripesdk.Subscription) *domain.PaymentMethodCard {
	if sub == nil {
		return nil
	}
	if sub.DefaultPaymentMethod != nil && sub.DefaultPaymentMethod.ID != "" {
		return paymentMethodCard(sub.DefaultPaymentMethod)
	}
	return sourceCard(sub.DefaultSource)
}

func paymentMethodCard(pm *stripesdk.PaymentMethod) *domain.PaymentMethodCard {
	if pm == nil || pm.Card == nil {
		return nil
	}
	return &domain.PaymentMethodCard{
		Brand:    string(pm.Card.Brand),
		Last4:    pm.Card.Last4,
		ExpMonth: pm.Card.ExpMonth,
		ExpYear:  pm.Card.ExpYear,
	}
}

// sourceCard reads a legacy default_source when it is a card.
func sourceCard(src *stripesdk.PaymentSource) *domain.PaymentMethodCard {
	if src == nil || src.Deleted || src.Card == nil {
		return nil
	}
	return &domain.PaymentMethodCard{
		Brand:    string(src.Card.Brand),
		Last4:    src.Card.Last4,
		ExpMonth: int64(src.Card.ExpMonth),
		ExpYear:  int64(src.Card.ExpYear),
	}
}
