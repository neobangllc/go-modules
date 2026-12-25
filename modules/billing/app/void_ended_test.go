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

// voidingProvider adds port.InvoiceVoider to the mock provider.
type voidingProvider struct {
	*mockProvider
	voided []string
	n      *int
	err    error
}

func (p *voidingProvider) VoidOpenInvoices(_ context.Context, subID string) (int, error) {
	p.voided = append(p.voided, subID)
	if p.n != nil {
		return *p.n, p.err
	}
	return 1, p.err
}

func endedSubscriptionEvent(id, kind string) *port.WebhookParseResult {
	env := event.Envelope{Kind: event.KindSubscriptionCanceled, ProviderEventID: id, OccurredAt: time.Unix(100, 0).UTC(),
		Payload: event.SubscriptionCanceled{ProviderSubscriptionID: "sub_ended", Snapshot: domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_ended", Status: domain.StatusCanceled}}}
	if kind == "updated" {
		env = event.Envelope{Kind: event.KindSubscriptionUpdated, ProviderEventID: id, OccurredAt: time.Unix(100, 0).UTC(),
			Payload: event.SubscriptionUpdated{Snapshot: domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_ended", Status: domain.StatusPastDue}}}
	}
	return &port.WebhookParseResult{ProviderEventID: id, Type: "customer.subscription." + kind, UserHint: port.UserHint{UserID: "u1"}, Envelopes: []event.Envelope{env}}
}

// Stripe cancels a subscription after the last failed retry but leaves its
// unpaid invoice open; the webhook voids it so it can no longer be paid.
func TestWebhook_SubscriptionDeletedVoidsOpenInvoices(t *testing.T) {
	prov := &voidingProvider{mockProvider: newMockProvider()}
	prov.parseResult = endedSubscriptionEvent("evt_deleted", "deleted")
	repo := newMockRepo()
	svc := NewWebhookService(prov, repo, &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())
	if _, err := svc.Process(context.Background(), nil, "sig"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(prov.voided) != 1 || prov.voided[0] != "sub_ended" || !repo.rows["evt_deleted"].Processed {
		t.Fatalf("voided = %v processed = %v", prov.voided, repo.rows["evt_deleted"].Processed)
	}

	// Other subscription events void nothing.
	prov.voided = nil
	prov.parseResult = endedSubscriptionEvent("evt_updated", "updated")
	if _, err := svc.Process(context.Background(), nil, "sig"); err != nil {
		t.Fatalf("Process updated: %v", err)
	}
	if len(prov.voided) != 0 {
		t.Fatalf("voided on an update: %v", prov.voided)
	}
}

// A failure leaves the event unprocessed, so the provider's retry voids it.
func TestWebhook_VoidFailureLeavesEventForRetry(t *testing.T) {
	prov := &voidingProvider{mockProvider: newMockProvider(), err: errors.New("stripe down")}
	prov.parseResult = endedSubscriptionEvent("evt_deleted", "deleted")
	repo := newMockRepo()
	svc := NewWebhookService(prov, repo, &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())
	if _, err := svc.Process(context.Background(), nil, "sig"); err == nil {
		t.Fatal("Process succeeded although voiding failed")
	}
	if repo.rows["evt_deleted"].Processed {
		t.Fatal("event marked processed although voiding failed")
	}
}

// The immediate cancellation already voided the invoices (Orca #107): the
// provider voids nothing and reports no error, and the event is done instead
// of being left for retry.
func TestWebhook_SubscriptionDeletedAfterInvoicesAlreadyVoided(t *testing.T) {
	zero := 0
	prov := &voidingProvider{mockProvider: newMockProvider(), n: &zero}
	prov.parseResult = endedSubscriptionEvent("evt_deleted", "deleted")
	repo := newMockRepo()
	svc := NewWebhookService(prov, repo, &mockSubscriptionRepo{}, &mockResolver{}, newMockBus())
	if _, err := svc.Process(context.Background(), nil, "sig"); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(prov.voided) != 1 || !repo.rows["evt_deleted"].Processed {
		t.Fatalf("voided = %v processed = %v", prov.voided, repo.rows["evt_deleted"].Processed)
	}
}
