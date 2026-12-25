package stripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	stripesdk "github.com/stripe/stripe-go/v76"
)

// A failed first payment when ending a trial early must not end the trial:
// with pending_if_incomplete Stripe keeps the subscription trialing (same
// trial end) and holds the change as a pending update.
func TestEndTrialNow_PaymentFailedKeepsTrialWithPendingUpdate(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).Unix()
	expiresAt := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC).Unix()
	latestInvoice := "in_trial_0"
	var (
		updateForm url.Values
		keys       []string
	)
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":               "sub_fail",
				"object":           "subscription",
				"payment_settings": map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":         "cus_1",
				"status":           "trialing",
				"trial_end":        trialEnd,
				"latest_invoice":   latestInvoice,
				"items":            map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_starter_m"}}}},
			})
		case http.MethodPost:
			updateForm = readForm(t, r)
			keys = append(keys, r.Header.Get("Idempotency-Key"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_fail",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "trialing",
				"currency":             "usd",
				"trial_end":            trialEnd,
				"current_period_start": trialEnd - 3*86400,
				"current_period_end":   trialEnd,
				"pending_update":       map[string]any{"expires_at": expiresAt, "trial_end": trialEnd - 86400},
				"items":                map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_starter_m", "recurring": map[string]any{"interval": "month"}}}}},
				"latest_invoice": map[string]any{
					"id":                 "in_open_1",
					"status":             "open",
					"amount_due":         4900,
					"amount_remaining":   4900,
					"currency":           "usd",
					"hosted_invoice_url": "https://invoice.example/in_open_1",
					"payment_intent":     map[string]any{"id": "pi_1", "status": "requires_payment_method"},
				},
			})
		}
	})

	res, err := p.EndTrialNow(context.Background(), "sub_fail")
	if err != nil {
		t.Fatalf("EndTrialNow: %v", err)
	}
	if got := updateForm.Get("payment_behavior"); got != "pending_if_incomplete" {
		t.Fatalf("payment_behavior = %q, want pending_if_incomplete", got)
	}
	if res.PaymentStatus != domain.EndTrialPaymentFailed {
		t.Fatalf("payment status = %s, want payment_failed", res.PaymentStatus)
	}
	if res.Snapshot.Status != domain.StatusTrialing {
		t.Fatalf("snapshot status = %s, want trialing (trial not ended)", res.Snapshot.Status)
	}
	if res.Snapshot.TrialEnd == nil || res.Snapshot.TrialEnd.Unix() != trialEnd {
		t.Fatalf("trial end = %v, want unchanged %d", res.Snapshot.TrialEnd, trialEnd)
	}
	pp := res.Snapshot.PendingPayment
	if pp == nil || pp.ExpiresAt == nil || pp.ExpiresAt.Unix() != expiresAt || pp.InvoiceURL != "https://invoice.example/in_open_1" || pp.AmountDue != 4900 {
		t.Fatalf("pending payment = %+v", pp)
	}
	if res.HostedInvoiceURL != "https://invoice.example/in_open_1" {
		t.Fatalf("hosted invoice url = %q", res.HostedInvoiceURL)
	}

	// Another attempt after the failed one (its invoice is now the latest)
	// must not replay the cached failure.
	latestInvoice = "in_open_1"
	if _, err := p.EndTrialNow(context.Background(), "sub_fail"); err != nil {
		t.Fatalf("second EndTrialNow: %v", err)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] == keys[1] {
		t.Fatalf("idempotency keys = %q, want two different keys", keys)
	}
}

func TestCancelSubscriptionNow_CancelsAndVoidsOpenInvoices(t *testing.T) {
	var (
		cancelForm url.Values
		listQuery  url.Values
		voided     []string
	)
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_pd":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "sub_pd", "object": "subscription", "payment_settings": map[string]any{"save_default_payment_method": "on_subscription"}, "customer": "cus_1", "status": "past_due",
				"items": map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_starter_m"}}}},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/subscriptions/sub_pd":
			cancelForm = readForm(t, r)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "sub_pd", "object": "subscription", "payment_settings": map[string]any{"save_default_payment_method": "on_subscription"}, "customer": "cus_1", "status": "canceled",
				"items": map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_starter_m"}}}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/invoices" && r.URL.Query().Get("status") == "uncollectible":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "has_more": false, "url": "/v1/invoices", "data": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/invoices":
			listQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list", "has_more": false, "url": "/v1/invoices",
				"data": []any{
					map[string]any{"id": "in_open_a", "object": "invoice", "status": "open"},
					map[string]any{"id": "in_open_b", "object": "invoice", "status": "open"},
				},
			})
		case r.Method == http.MethodPost && len(r.URL.Path) > len("/v1/invoices/") && r.URL.Path[len(r.URL.Path)-5:] == "/void":
			id := r.URL.Path[len("/v1/invoices/") : len(r.URL.Path)-len("/void")]
			voided = append(voided, id)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "object": "invoice", "status": "void"})
		default:
			t.Fatalf("unexpected stripe request: %s %s", r.Method, r.URL.Path)
		}
	})

	snap, err := p.CancelSubscriptionNow(context.Background(), "sub_pd")
	if err != nil {
		t.Fatalf("CancelSubscriptionNow: %v", err)
	}
	if cancelForm.Get("invoice_now") != "false" || cancelForm.Get("prorate") != "false" {
		t.Fatalf("cancel form = %v, want invoice_now=false prorate=false", cancelForm)
	}
	if listQuery.Get("subscription") != "sub_pd" || listQuery.Get("status") != "open" {
		t.Fatalf("invoice list query = %v", listQuery)
	}
	if len(voided) != 2 || voided[0] != "in_open_a" || voided[1] != "in_open_b" {
		t.Fatalf("voided = %v", voided)
	}
	if snap.Status != domain.StatusCanceled || snap.OpenInvoice != nil || snap.Plan != domain.PlanStarter {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestSnapshotFromSubscription_OpenInvoiceAndTrialCancel(t *testing.T) {
	p := NewProvider(newTestConfig())
	trialEnd := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	created := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	next := time.Now().Add(47 * time.Hour).UTC().Truncate(time.Second)
	snap := p.snapshotFromSubscription(&stripesdk.Subscription{
		ID:                "sub_1",
		Status:            stripesdk.SubscriptionStatusTrialing,
		CancelAtPeriodEnd: true,
		TrialEnd:          trialEnd.Unix(),
		CurrentPeriodEnd:  trialEnd.Unix(),
		LatestInvoice: &stripesdk.Invoice{
			ID: "in_1", Status: stripesdk.InvoiceStatusOpen, AmountDue: 4900, Currency: "usd",
			HostedInvoiceURL: "https://invoice.example/in_1", BillingReason: "subscription_cycle",
			Created: created.Unix(), NextPaymentAttempt: next.Unix(),
		},
	})
	if snap.Status != domain.StatusTrialing || !snap.CancelAtPeriodEnd {
		t.Fatalf("status = %s cancel=%v, want trialing + cancel_at_period_end", snap.Status, snap.CancelAtPeriodEnd)
	}
	if snap.CancelEffectiveAt == nil || !snap.CancelEffectiveAt.Equal(trialEnd) {
		t.Fatalf("cancel effective at = %v, want trial end", snap.CancelEffectiveAt)
	}
	inv := snap.OpenInvoice
	if inv == nil || inv.ID != "in_1" || inv.HostedURL != "https://invoice.example/in_1" || inv.AmountDue != 4900 ||
		inv.CreatedAt == nil || !inv.CreatedAt.Equal(created) || inv.NextPaymentAttempt == nil || !inv.NextPaymentAttempt.Equal(next) ||
		inv.BillingReason != "subscription_cycle" {
		t.Fatalf("open invoice = %+v", inv)
	}

	paid := p.snapshotFromSubscription(&stripesdk.Subscription{
		ID: "sub_2", Status: stripesdk.SubscriptionStatusActive,
		LatestInvoice: &stripesdk.Invoice{ID: "in_2", Status: stripesdk.InvoiceStatusPaid},
	})
	if paid.OpenInvoice != nil {
		t.Fatalf("paid invoice reported as open: %+v", paid.OpenInvoice)
	}
}

func TestVerifyAndParseWebhook_TrialCancelKeepsTrialingAndPendingUpdate(t *testing.T) {
	p := newWebhookTestProvider()
	for _, tc := range []struct {
		name, typ string
		wantKind  event.Kind
	}{
		{"trial set to cancel", "customer.subscription.updated", event.KindSubscriptionCanceling},
		{"pending update expired", "customer.subscription.pending_update_expired", event.KindSubscriptionCanceling},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(`{
				"id": "evt_` + tc.typ + `",
				"object": "event",
				"type": "` + tc.typ + `",
				"created": 1700000000,
				"data": {"object": {
					"id": "sub_trial", "customer": "cus_123", "status": "trialing",
					"cancel_at_period_end": true,
					"trial_end": 1700200000,
					"current_period_start": 1699900000,
					"current_period_end": 1700200000,
					"pending_update": {"expires_at": 1700080000, "trial_end": 1700000000},
					"items": {"data": [{"price": {"id": "price_starter_m", "product": "prod_starter"}}]}
				}}
			}`)
			res, err := p.VerifyAndParseWebhook(payload, signTestPayload(t, payload, testWebhookSecret))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(res.Envelopes) != 1 || res.Envelopes[0].Kind != tc.wantKind {
				t.Fatalf("envelopes = %+v", res.Envelopes)
			}
			snap := res.Envelopes[0].Payload.(event.SubscriptionCanceling).Snapshot
			if snap.Status != domain.StatusTrialing || !snap.CancelAtPeriodEnd {
				t.Fatalf("status = %s cancel = %v, want trialing + cancel_at_period_end", snap.Status, snap.CancelAtPeriodEnd)
			}
			if snap.TrialEnd == nil || snap.TrialEnd.Unix() != 1700200000 {
				t.Fatalf("trial end = %v", snap.TrialEnd)
			}
			if snap.PendingPayment == nil || snap.PendingPayment.ExpiresAt == nil || snap.PendingPayment.ExpiresAt.Unix() != 1700080000 {
				t.Fatalf("pending payment = %+v", snap.PendingPayment)
			}
		})
	}
}

// A held first payment paid later: Stripe applies the pending update and
// sends customer.subscription.updated from trialing to active.
func TestVerifyAndParseWebhook_PendingTrialEndPaidIsTrialConverted(t *testing.T) {
	p := newWebhookTestProvider()
	payload := []byte(`{
		"id": "evt_pending_applied",
		"object": "event",
		"type": "customer.subscription.updated",
		"created": 1700000000,
		"data": {
			"object": {
				"id": "sub_trial", "customer": "cus_123", "status": "active", "currency": "usd",
				"latest_invoice": "in_paid_later",
				"trial_end": 1700000000,
				"current_period_start": 1700000000,
				"current_period_end": 1702592000,
				"pending_update": null,
				"items": {"data": [{"price": {"id": "price_starter_m", "product": "prod_starter"}}]}
			},
			"previous_attributes": {"status": "trialing", "trial_end": 1700200000, "pending_update": {"expires_at": 1700080000, "trial_end": 1700000000}}
		}
	}`)
	res, err := p.VerifyAndParseWebhook(payload, signTestPayload(t, payload, testWebhookSecret))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(res.Envelopes) != 1 || res.Envelopes[0].Kind != event.KindTrialConverted {
		t.Fatalf("envelopes = %+v, want TrialConverted", res.Envelopes)
	}
	conv := res.Envelopes[0].Payload.(event.TrialConverted)
	if conv.Snapshot.Status != domain.StatusActive || conv.InvoiceID != "in_paid_later" || conv.Snapshot.PendingPayment != nil || conv.Snapshot.Plan != domain.PlanStarter {
		t.Fatalf("payload = %+v", conv)
	}

	// The natural end of a trial (no pending update) stays an ordinary update.
	natural := []byte(strings.Replace(string(payload), `"pending_update": {"expires_at": 1700080000, "trial_end": 1700000000}`, `"latest_invoice": "in_trial"`, 1))
	natural = []byte(strings.Replace(string(natural), "evt_pending_applied", "evt_natural", 1))
	res, err = p.VerifyAndParseWebhook(natural, signTestPayload(t, natural, testWebhookSecret))
	if err != nil {
		t.Fatalf("parse natural: %v", err)
	}
	if len(res.Envelopes) != 1 || res.Envelopes[0].Kind != event.KindSubscriptionUpdated {
		t.Fatalf("natural trial end envelopes = %+v, want SubscriptionUpdated", res.Envelopes)
	}
}

func TestVoidOpenInvoices_VoidsTheSubscriptionsOpenInvoices(t *testing.T) {
	var (
		listQuery url.Values
		voided    []string
	)
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/invoices" && r.URL.Query().Get("status") == "uncollectible":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "has_more": false, "url": "/v1/invoices", "data": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/invoices":
			listQuery = r.URL.Query()
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "has_more": false, "url": "/v1/invoices",
				"data": []any{map[string]any{"id": "in_unpaid", "object": "invoice", "status": "open"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/invoices/in_unpaid/void":
			voided = append(voided, "in_unpaid")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "in_unpaid", "object": "invoice", "status": "void"})
		default:
			t.Fatalf("unexpected stripe request: %s %s", r.Method, r.URL.Path)
		}
	})
	n, err := p.VoidOpenInvoices(context.Background(), "sub_gone")
	if err != nil || n != 1 || len(voided) != 1 {
		t.Fatalf("VoidOpenInvoices = %d, %v; voided %v", n, err, voided)
	}
	if listQuery.Get("subscription") != "sub_gone" || listQuery.Get("status") != "open" {
		t.Fatalf("list query = %v", listQuery)
	}
	if n, err := p.VoidOpenInvoices(context.Background(), " "); n != 0 || err != nil {
		t.Fatalf("empty subscription id = %d, %v", n, err)
	}
}
