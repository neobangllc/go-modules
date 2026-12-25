package stripe

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/brizenchi/go-modules/modules/billing/domain"
)

// fakeInvoiceStripe is a minimal Stripe stand-in that keeps invoice state, so
// the immediate cancellation and the subscription deleted webhook can race on
// the same invoices like they do against Stripe.
type fakeInvoiceStripe struct {
	t  *testing.T
	mu sync.Mutex
	// status by invoice id, all of subscription subID
	status map[string]string
	order  []string
	// listed overrides the status the list endpoint reports, to simulate a
	// list read before the other side voided the invoice.
	listed map[string]string
	// voidRejects makes Stripe reject the void without changing the invoice.
	voidRejects map[string]bool
	voidCalls   []string
	canceled    bool
}

func newFakeInvoiceStripe(t *testing.T) *fakeInvoiceStripe {
	return &fakeInvoiceStripe{t: t, status: map[string]string{}, listed: map[string]string{}, voidRejects: map[string]bool{}}
}

func (f *fakeInvoiceStripe) add(id, status string) {
	f.status[id] = status
	f.order = append(f.order, id)
}

func (f *fakeInvoiceStripe) subscription() map[string]any {
	status := "past_due"
	if f.canceled {
		status = "canceled"
	}
	return map[string]any{
		"id": "sub_pd", "object": "subscription", "customer": "cus_1", "status": status,
		"items": map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_starter_m"}}}},
	}
}

func (f *fakeInvoiceStripe) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_pd":
		_ = enc.Encode(f.subscription())
	case r.Method == http.MethodDelete && r.URL.Path == "/v1/subscriptions/sub_pd":
		f.canceled = true
		_ = enc.Encode(f.subscription())
	case r.Method == http.MethodGet && r.URL.Path == "/v1/invoices":
		want := r.URL.Query().Get("status")
		data := []any{}
		for _, id := range f.order {
			st := f.status[id]
			if l, ok := f.listed[id]; ok {
				st = l
			}
			if st == want {
				data = append(data, map[string]any{"id": id, "object": "invoice", "status": st})
			}
		}
		_ = enc.Encode(map[string]any{"object": "list", "has_more": false, "url": "/v1/invoices", "data": data})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/invoices/") && strings.HasSuffix(r.URL.Path, "/void"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/invoices/"), "/void")
		f.voidCalls = append(f.voidCalls, id)
		st := f.status[id]
		if f.voidRejects[id] || (st != "open" && st != "uncollectible") {
			w.WriteHeader(http.StatusBadRequest)
			_ = enc.Encode(map[string]any{"error": map[string]any{
				"type": "invalid_request_error", "message": "You can only pass in open invoices. This invoice isn't open.",
			}})
			return
		}
		f.status[id] = "void"
		delete(f.listed, id)
		_ = enc.Encode(map[string]any{"id": id, "object": "invoice", "status": "void"})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/invoices/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/invoices/")
		_ = enc.Encode(map[string]any{"id": id, "object": "invoice", "status": f.status[id]})
	default:
		f.t.Errorf("unexpected stripe request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// The webhook voided the invoice between the cancellation's list and its void
// call (Orca #107): Stripe rejects the second void, the cancellation still
// succeeds.
func TestCancelSubscriptionNow_InvoiceAlreadyVoidedByWebhook(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_overdue", "void")
	f.listed["in_overdue"] = "open" // listed before the webhook voided it
	p := stripeMock(t, f.handler)

	snap, err := p.CancelSubscriptionNow(context.Background(), "sub_pd")
	if err != nil {
		t.Fatalf("CancelSubscriptionNow: %v", err)
	}
	if snap.Status != domain.StatusCanceled || snap.OpenInvoice != nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(f.voidCalls) != 1 || f.status["in_overdue"] != "void" {
		t.Fatalf("void calls = %v, status = %v", f.voidCalls, f.status)
	}
}

// Whichever side comes second, voiding the same invoices twice succeeds.
func TestVoidOpenInvoices_RepeatAfterCancellationSucceeds(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_overdue", "open")
	p := stripeMock(t, f.handler)

	if _, err := p.CancelSubscriptionNow(context.Background(), "sub_pd"); err != nil {
		t.Fatalf("CancelSubscriptionNow: %v", err)
	}
	f.listed["in_overdue"] = "open" // webhook listed it before the cancellation voided it
	n, err := p.VoidOpenInvoices(context.Background(), "sub_pd")
	if err != nil || n != 0 {
		t.Fatalf("VoidOpenInvoices = %d, %v; want 0, nil", n, err)
	}
	if f.status["in_overdue"] != "void" {
		t.Fatalf("status = %v", f.status)
	}
}

func TestVoidOpenInvoices_VoidsUncollectibleToo(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_open", "open")
	f.add("in_uncollectible", "uncollectible")
	f.add("in_paid", "paid")
	f.add("in_draft", "draft")
	p := stripeMock(t, f.handler)

	n, err := p.VoidOpenInvoices(context.Background(), "sub_pd")
	if err != nil || n != 2 {
		t.Fatalf("VoidOpenInvoices = %d, %v; want 2, nil", n, err)
	}
	want := map[string]string{"in_open": "void", "in_uncollectible": "void", "in_paid": "paid", "in_draft": "draft"}
	for id, st := range want {
		if f.status[id] != st {
			t.Fatalf("%s status = %s, want %s (all: %v)", id, f.status[id], st, f.status)
		}
	}
}

// A void rejected while the invoice is paid (paid between list and void) is
// not an error: nothing is owed.
func TestVoidOpenInvoices_PaidMeanwhileIsDone(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_paid_now", "paid")
	f.listed["in_paid_now"] = "open"
	p := stripeMock(t, f.handler)

	if n, err := p.VoidOpenInvoices(context.Background(), "sub_pd"); err != nil || n != 0 {
		t.Fatalf("VoidOpenInvoices = %d, %v; want 0, nil", n, err)
	}
}

// A void that fails while the invoice is still open is an error for the
// webhook (so it is retried) but does not fail an immediate cancellation that
// Stripe has already carried out.
func TestVoidFailure_StillOpen(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_stuck", "open")
	f.voidRejects["in_stuck"] = true
	p := stripeMock(t, f.handler)

	if _, err := p.VoidOpenInvoices(context.Background(), "sub_pd"); err == nil || !strings.Contains(err.Error(), "in_stuck") {
		t.Fatalf("VoidOpenInvoices err = %v, want error naming in_stuck", err)
	}
	snap, err := p.CancelSubscriptionNow(context.Background(), "sub_pd")
	if err != nil {
		t.Fatalf("CancelSubscriptionNow: %v, want success after Stripe canceled", err)
	}
	if !f.canceled || snap.Status != domain.StatusCanceled {
		t.Fatalf("canceled = %v, snapshot = %+v", f.canceled, snap)
	}
}

// One invoice that cannot be voided does not keep the others payable.
func TestVoidOpenInvoices_FailureDoesNotSkipOtherInvoices(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_stuck", "open")
	f.add("in_next", "open")
	f.voidRejects["in_stuck"] = true
	p := stripeMock(t, f.handler)

	n, err := p.VoidOpenInvoices(context.Background(), "sub_pd")
	if err == nil || !strings.Contains(err.Error(), "in_stuck") {
		t.Fatalf("VoidOpenInvoices err = %v, want error naming in_stuck", err)
	}
	if n != 1 || f.status["in_next"] != "void" {
		t.Fatalf("voided = %d, status = %v; want in_next voided", n, f.status)
	}
}

// VoidInvoice voids only the invoice it is given; an invoice paid or voided
// meanwhile is done, not an error.
func TestVoidInvoice_VoidsOnlyThatInvoice(t *testing.T) {
	f := newFakeInvoiceStripe(t)
	f.add("in_pending", "open")
	f.add("in_old", "uncollectible")
	f.add("in_paid", "paid")
	p := stripeMock(t, f.handler)

	if voided, err := p.VoidInvoice(context.Background(), "in_pending"); err != nil || !voided {
		t.Fatalf("VoidInvoice = %v, %v; want true, nil", voided, err)
	}
	if f.status["in_pending"] != "void" || f.status["in_old"] != "uncollectible" {
		t.Fatalf("status = %v", f.status)
	}
	if voided, err := p.VoidInvoice(context.Background(), "in_paid"); err != nil || voided {
		t.Fatalf("paid VoidInvoice = %v, %v; want false, nil", voided, err)
	}
	if voided, err := p.VoidInvoice(context.Background(), "in_pending"); err != nil || voided {
		t.Fatalf("repeat VoidInvoice = %v, %v; want false, nil", voided, err)
	}
	f.add("in_stuck", "open")
	f.voidRejects["in_stuck"] = true
	if _, err := p.VoidInvoice(context.Background(), "in_stuck"); err == nil {
		t.Fatal("VoidInvoice of a still-open invoice that Stripe rejected must fail")
	}
}
