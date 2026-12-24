package app

import (
	"context"
	"errors"
	"testing"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/port"
)

// syncingProvider records PaymentMethodSyncer calls.
type syncingProvider struct {
	*mockProvider
	ensured []string
	synced  []string
	err     error
}

func (p *syncingProvider) EnsureSubscriptionSavesPaymentMethod(_ context.Context, subID string) error {
	p.ensured = append(p.ensured, subID)
	return p.err
}

func (p *syncingProvider) SyncCustomerDefaultPaymentMethod(_ context.Context, customerID string) (int, error) {
	p.synced = append(p.synced, customerID)
	return 1, p.err
}

var _ port.PaymentMethodSyncer = (*syncingProvider)(nil)

func TestWebhook_SyncsSubscriptionCardFromParseResult(t *testing.T) {
	prov := &syncingProvider{mockProvider: newMockProvider()}
	prov.parseResult = &port.WebhookParseResult{
		ProviderEventID:                       "evt_card",
		Type:                                  "customer.updated",
		UserHint:                              port.UserHint{UserID: "u1"},
		RawPayload:                            []byte(`{"id":"evt_card"}`),
		SavePaymentMethodSubscriptionID:       " sub_1 ",
		DefaultPaymentMethodChangedCustomerID: "cus_1",
	}
	repo := newMockRepo()
	svc := NewWebhookService(prov, repo, &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())

	if _, err := svc.Process(context.Background(), []byte(`{}`), "sig"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(prov.ensured) != 1 || prov.ensured[0] != "sub_1" {
		t.Fatalf("ensured = %v, want [sub_1]", prov.ensured)
	}
	if len(prov.synced) != 1 || prov.synced[0] != "cus_1" {
		t.Fatalf("synced = %v, want [cus_1]", prov.synced)
	}
	if !repo.rows["evt_card"].Processed {
		t.Fatal("event must be marked processed after the sync")
	}
}

func TestWebhook_CardSyncFailureLeavesEventForRetry(t *testing.T) {
	prov := &syncingProvider{mockProvider: newMockProvider(), err: errors.New("stripe down")}
	prov.parseResult = &port.WebhookParseResult{
		ProviderEventID:                       "evt_card_fail",
		Type:                                  "customer.updated",
		RawPayload:                            []byte(`{}`),
		DefaultPaymentMethodChangedCustomerID: "cus_1",
	}
	repo := newMockRepo()
	svc := NewWebhookService(prov, repo, &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())

	if _, err := svc.Process(context.Background(), []byte(`{}`), "sig"); err == nil {
		t.Fatal("Process must fail when the card sync fails")
	}
	if repo.rows["evt_card_fail"].Processed {
		t.Fatal("failed sync must leave the event unprocessed for the provider retry")
	}
}

func TestWebhook_SaveCardSettingFailureDoesNotBlockEvent(t *testing.T) {
	prov := &syncingProvider{mockProvider: newMockProvider(), err: errors.New("stripe down")}
	prov.parseResult = &port.WebhookParseResult{
		ProviderEventID:                 "evt_created",
		Type:                            "customer.subscription.created",
		RawPayload:                      []byte(`{}`),
		SavePaymentMethodSubscriptionID: "sub_1",
	}
	repo := newMockRepo()
	svc := NewWebhookService(prov, repo, &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())
	if _, err := svc.Process(context.Background(), []byte(`{}`), "sig"); err != nil {
		t.Fatalf("Process: %v (the setting is best effort)", err)
	}
	if len(prov.ensured) != 1 || !repo.rows["evt_created"].Processed {
		t.Fatalf("ensured=%v processed=%v", prov.ensured, repo.rows["evt_created"].Processed)
	}
}

func TestWebhook_NoCardSyncWithoutParseHints(t *testing.T) {
	prov := &syncingProvider{mockProvider: newMockProvider()}
	prov.parseResult = &port.WebhookParseResult{ProviderEventID: "evt_other", Type: "invoice.paid", RawPayload: []byte(`{}`)}
	svc := NewWebhookService(prov, newMockRepo(), &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())
	if _, err := svc.Process(context.Background(), []byte(`{}`), "sig"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(prov.ensured)+len(prov.synced) != 0 {
		t.Fatalf("unexpected sync calls: ensured=%v synced=%v", prov.ensured, prov.synced)
	}
}

func TestGetSubscription_ShowsSubscriptionCardBeforeCustomerCard(t *testing.T) {
	subCard := &domain.PaymentMethodCard{Brand: "visa", Last4: "0341"}
	custCard := &domain.PaymentMethodCard{Brand: "visa", Last4: "4242"}
	store := func() *mockCustomerStore {
		return newMockCustomerStore(port.Customer{
			UserID: "u1", ProviderCustomerID: "cus_1", ProviderSubscriptionID: "sub_1", SubscriptionStatus: domain.StatusActive,
		})
	}

	prov := newMockProvider()
	prov.defaultCard = custCard
	prov.subSnapshot = &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_1", Status: domain.StatusActive, PaymentMethod: subCard}
	view, err := NewQueryService(prov, store()).GetSubscription(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetSubscription: %v", err)
	}
	if view.PaymentMethod == nil || view.PaymentMethod.Last4 != "0341" {
		t.Fatalf("payment_method = %+v, want the subscription card 0341 (charged first)", view.PaymentMethod)
	}

	prov.subSnapshot = &domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_1", Status: domain.StatusActive}
	view, err = NewQueryService(prov, store()).GetSubscription(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetSubscription: %v", err)
	}
	if view.PaymentMethod == nil || view.PaymentMethod.Last4 != "4242" {
		t.Fatalf("payment_method = %+v, want the customer card 4242 when the subscription has none", view.PaymentMethod)
	}
}

func TestGetSubscription_EndedSubscriptionShowsCustomerCard(t *testing.T) {
	prov := newMockProvider()
	prov.defaultCard = &domain.PaymentMethodCard{Brand: "visa", Last4: "4242"}
	store := newMockCustomerStore(port.Customer{
		UserID: "u1", ProviderCustomerID: "cus_1", ProviderSubscriptionID: "sub_old", SubscriptionStatus: domain.StatusCanceled, Plan: "pro",
	})
	view, err := NewQueryService(prov, store).GetSubscription(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetSubscription: %v", err)
	}
	if view.PaymentMethod == nil || view.PaymentMethod.Last4 != "4242" {
		t.Fatalf("payment_method = %+v, want customer card", view.PaymentMethod)
	}
}
