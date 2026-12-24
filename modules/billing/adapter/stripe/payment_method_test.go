package stripe

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
)

type recordedRequest struct {
	method string
	path   string
	form   url.Values
	query  url.Values
}

type requestLog struct {
	mu   sync.Mutex
	reqs []recordedRequest
}

func (l *requestLog) add(t *testing.T, r *http.Request) recordedRequest {
	t.Helper()
	rec := recordedRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query()}
	if r.Method == http.MethodPost {
		rec.form = readForm(t, r)
	}
	l.mu.Lock()
	l.reqs = append(l.reqs, rec)
	l.mu.Unlock()
	return rec
}

func (l *requestLog) posts(path string) []url.Values {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []url.Values
	for _, r := range l.reqs {
		if r.method == http.MethodPost && r.path == path {
			out = append(out, r.form)
		}
	}
	return out
}

const offSettingsSubscription = `{"id":"sub_1","object":"subscription","customer":"cus_1","status":"%s","payment_settings":{"save_default_payment_method":"off"},"trial_end":%d,"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`

func TestEnsureSubscriptionSavesPaymentMethod(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantUpdate bool
	}{
		{"off", fmt.Sprintf(offSettingsSubscription, "active", 0), true},
		{"missing settings", `{"id":"sub_1","status":"trialing","items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`, true},
		{"already on", `{"id":"sub_1","status":"active","payment_settings":{"save_default_payment_method":"on_subscription"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`, false},
		{"other product's price", `{"id":"sub_1","status":"active","payment_settings":{"save_default_payment_method":"off"},"items":{"data":[{"id":"si_1","price":{"id":"price_other_product"}}]}}`, false},
		{"canceled", fmt.Sprintf(offSettingsSubscription, "canceled", 0), false},
		{"incomplete_expired", fmt.Sprintf(offSettingsSubscription, "incomplete_expired", 0), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log := &requestLog{}
			p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
				log.add(t, r)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			})
			if err := p.EnsureSubscriptionSavesPaymentMethod(context.Background(), "sub_1"); err != nil {
				t.Fatalf("EnsureSubscriptionSavesPaymentMethod: %v", err)
			}
			posts := log.posts("/v1/subscriptions/sub_1")
			if !tc.wantUpdate {
				if len(posts) != 0 {
					t.Fatalf("unexpected updates: %v", posts)
				}
				return
			}
			if len(posts) != 1 {
				t.Fatalf("updates = %d, want 1", len(posts))
			}
			want := url.Values{"payment_settings[save_default_payment_method]": {"on_subscription"}}
			if posts[0].Encode() != want.Encode() {
				t.Fatalf("update form = %v, want only %v (never with payment_behavior)", posts[0], want)
			}
		})
	}
}

func TestEnsureSubscriptionSavesPaymentMethod_EmptyIDAndDisabled(t *testing.T) {
	if err := NewProvider(newTestConfig()).EnsureSubscriptionSavesPaymentMethod(context.Background(), " "); err != nil {
		t.Fatalf("empty id: %v", err)
	}
	if err := NewProvider(Config{}).EnsureSubscriptionSavesPaymentMethod(context.Background(), "sub_1"); err != domain.ErrProviderDisabled {
		t.Fatalf("disabled: %v", err)
	}
}

// The setting must be on before the charge that may fail, and in its own
// request: Stripe rejects payment_settings with pending_if_incomplete.
func TestEndTrialNow_TurnsOnSaveDefaultPaymentMethodInSeparateRequestFirst(t *testing.T) {
	trialEnd := time.Now().Add(72 * time.Hour).Unix()
	log := &requestLog{}
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		rec := log.add(t, r)
		w.Header().Set("Content-Type", "application/json")
		if rec.method == http.MethodGet || rec.form.Get("payment_behavior") == "" {
			fmt.Fprintf(w, offSettingsSubscription, "trialing", trialEnd)
			return
		}
		fmt.Fprint(w, `{"id":"sub_1","customer":"cus_1","status":"active","latest_invoice":{"id":"in_1","status":"paid","amount_paid":2000,"currency":"usd"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`)
	})
	if _, err := p.EndTrialNow(context.Background(), "sub_1"); err != nil {
		t.Fatalf("EndTrialNow: %v", err)
	}
	posts := log.posts("/v1/subscriptions/sub_1")
	if len(posts) != 2 {
		t.Fatalf("updates = %d, want 2 (setting, then end trial): %v", len(posts), posts)
	}
	if posts[0].Get("payment_settings[save_default_payment_method]") != "on_subscription" || posts[0].Has("payment_behavior") || posts[0].Has("trial_end") {
		t.Fatalf("first update = %v, want only the setting", posts[0])
	}
	if posts[1].Get("payment_behavior") != "pending_if_incomplete" || posts[1].Get("trial_end") != "now" || hasPaymentSettings(posts[1]) {
		t.Fatalf("second update = %v, want end trial without payment_settings", posts[1])
	}
}

func TestChangeSubscription_TurnsOnSaveDefaultPaymentMethodInSeparateRequestFirst(t *testing.T) {
	log := &requestLog{}
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		rec := log.add(t, r)
		w.Header().Set("Content-Type", "application/json")
		if rec.method == http.MethodGet || rec.form.Get("payment_behavior") == "" {
			fmt.Fprintf(w, offSettingsSubscription, "active", 0)
			return
		}
		fmt.Fprint(w, `{"id":"sub_1","customer":"cus_1","status":"active","items":{"data":[{"id":"si_1","price":{"id":"price_pro_y","recurring":{"interval":"year"}}}]}}`)
	})
	p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"
	if _, err := p.ChangeSubscription(context.Background(), "sub_1", domain.SubscriptionChangeInput{Plan: domain.PlanPro, Interval: domain.IntervalYearly, Mode: domain.ChangeModeImmediateResetCycle}); err != nil {
		t.Fatalf("ChangeSubscription: %v", err)
	}
	posts := log.posts("/v1/subscriptions/sub_1")
	if len(posts) != 2 {
		t.Fatalf("updates = %d, want 2: %v", len(posts), posts)
	}
	if posts[0].Get("payment_settings[save_default_payment_method]") != "on_subscription" || posts[0].Has("payment_behavior") || posts[0].Has("items[0][price]") {
		t.Fatalf("first update = %v, want only the setting", posts[0])
	}
	if posts[1].Get("payment_behavior") != "pending_if_incomplete" || posts[1].Get("items[0][price]") != "price_pro_y" || hasPaymentSettings(posts[1]) {
		t.Fatalf("second update = %v, want plan change without payment_settings", posts[1])
	}
}

func hasPaymentSettings(form url.Values) bool {
	for k := range form {
		if strings.HasPrefix(k, "payment_settings") {
			return true
		}
	}
	return false
}

func TestSyncCustomerDefaultPaymentMethod(t *testing.T) {
	log := &requestLog{}
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		rec := log.add(t, r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case rec.method == http.MethodGet && rec.path == "/v1/customers/cus_1":
			fmt.Fprint(w, `{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":"pm_new"}}`)
		case rec.method == http.MethodGet && rec.path == "/v1/subscriptions":
			if rec.query.Get("customer") != "cus_1" || rec.query.Get("status") != "all" {
				t.Errorf("list query = %v", rec.query)
			}
			fmt.Fprint(w, `{"object":"list","has_more":false,"data":[
				{"id":"sub_old_card","status":"active","default_payment_method":"pm_old","payment_settings":{"save_default_payment_method":"off"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}},
				{"id":"sub_trial_old","status":"trialing","default_payment_method":"pm_old","payment_settings":{"save_default_payment_method":"on_subscription"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}},
				{"id":"sub_no_card","status":"past_due","default_payment_method":null,"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}},
				{"id":"sub_current","status":"active","default_payment_method":"pm_new","payment_settings":{"save_default_payment_method":"on_subscription"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}},
				{"id":"sub_ended","status":"canceled","default_payment_method":"pm_old","items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}},
				{"id":"sub_other_product","status":"active","default_payment_method":"pm_old","items":{"data":[{"id":"si_9","price":{"id":"price_other_product"}}]}},
				{"id":"sub_expired","status":"incomplete_expired","default_payment_method":"pm_old","items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}
			]}`)
		case rec.method == http.MethodPost:
			fmt.Fprintf(w, `{"id":%q,"status":"active"}`, strings.TrimPrefix(rec.path, "/v1/subscriptions/"))
		default:
			t.Errorf("unexpected request %s %s", rec.method, rec.path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	n, err := p.SyncCustomerDefaultPaymentMethod(context.Background(), "cus_1")
	if err != nil {
		t.Fatalf("SyncCustomerDefaultPaymentMethod: %v", err)
	}
	if n != 3 {
		t.Fatalf("changed = %d, want 3", n)
	}
	var updated []string
	for _, r := range log.reqs {
		if r.method != http.MethodPost {
			continue
		}
		updated = append(updated, r.path)
		if r.form.Get("default_payment_method") != "pm_new" {
			t.Errorf("%s default_payment_method = %q, want pm_new", r.path, r.form.Get("default_payment_method"))
		}
		if r.form.Has("payment_behavior") {
			t.Errorf("%s must not send payment_behavior: %v", r.path, r.form)
		}
	}
	want := []string{"/v1/subscriptions/sub_old_card", "/v1/subscriptions/sub_trial_old", "/v1/subscriptions/sub_no_card"}
	if !slices.Equal(updated, want) {
		t.Fatalf("updated = %v, want %v (ended, other-product and already-current subscriptions untouched)", updated, want)
	}
	// The setting is backfilled in the same request where it is still off.
	if got := log.posts("/v1/subscriptions/sub_old_card")[0].Get("payment_settings[save_default_payment_method]"); got != "on_subscription" {
		t.Fatalf("sub_old_card setting = %q, want on_subscription", got)
	}
	if hasPaymentSettings(log.posts("/v1/subscriptions/sub_trial_old")[0]) {
		t.Fatal("sub_trial_old already saves the card; do not resend the setting")
	}
}

func TestSyncCustomerDefaultPaymentMethod_OneFailureDoesNotStopOthers(t *testing.T) {
	log := &requestLog{}
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		rec := log.add(t, r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case rec.method == http.MethodGet && rec.path == "/v1/customers/cus_1":
			fmt.Fprint(w, `{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":"pm_new"}}`)
		case rec.method == http.MethodGet && rec.path == "/v1/subscriptions":
			fmt.Fprint(w, `{"object":"list","has_more":false,"data":[
				{"id":"sub_a","status":"active","default_payment_method":"pm_old",`+testItems+`},
				{"id":"sub_b","status":"active","default_payment_method":"pm_old",`+testItems+`}
			]}`)
		case rec.method == http.MethodPost && rec.path == "/v1/subscriptions/sub_a":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"nope"}}`)
		case rec.method == http.MethodPost && rec.path == "/v1/subscriptions/sub_b":
			fmt.Fprint(w, `{"id":"sub_b","status":"active"}`)
		default:
			t.Errorf("unexpected request %s %s", rec.method, rec.path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	n, err := p.SyncCustomerDefaultPaymentMethod(context.Background(), "cus_1")
	if err == nil || !strings.Contains(err.Error(), "sub_a") {
		t.Fatalf("err = %v, want the sub_a failure", err)
	}
	if n != 1 || len(log.posts("/v1/subscriptions/sub_b")) != 1 {
		t.Fatalf("changed = %d, sub_b updates = %d; sub_b must still be updated", n, len(log.posts("/v1/subscriptions/sub_b")))
	}
}

const testItems = `"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}`

func TestSyncCustomerDefaultPaymentMethod_NoCustomerDefault(t *testing.T) {
	log := &requestLog{}
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		rec := log.add(t, r)
		if rec.path != "/v1/customers/cus_1" {
			t.Errorf("unexpected request %s %s", rec.method, rec.path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":null}}`)
	})
	n, err := p.SyncCustomerDefaultPaymentMethod(context.Background(), "cus_1")
	if err != nil || n != 0 {
		t.Fatalf("got (%d, %v), want (0, nil)", n, err)
	}
	if len(log.reqs) != 1 {
		t.Fatalf("requests = %d, want only the customer read", len(log.reqs))
	}
}

func TestGetSubscription_ReportsSubscriptionCard(t *testing.T) {
	cases := []struct {
		name      string
		extra     string
		wantLast4 string
	}{
		{"default_payment_method", `"default_payment_method":{"id":"pm_1","object":"payment_method","card":{"brand":"visa","last4":"0341","exp_month":1,"exp_year":2031}},"default_source":{"id":"card_1","object":"card","brand":"Visa","last4":"1111"}`, "0341"},
		{"default_source fallback", `"default_payment_method":null,"default_source":{"id":"card_1","object":"card","brand":"Visa","last4":"1111","exp_month":2,"exp_year":2032}`, "1111"},
		{"none", `"default_payment_method":null,"default_source":null`, ""},
		{"non-card default_payment_method wins over default_source", `"default_payment_method":{"id":"pm_link","object":"payment_method","type":"link"},"default_source":{"id":"card_1","object":"card","brand":"Visa","last4":"1111"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
				expand := expandValues(r.URL.Query())
				if !slices.Contains(expand, "default_payment_method") || !slices.Contains(expand, "default_source") {
					t.Errorf("expand = %v, want default_payment_method and default_source", expand)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"sub_1","object":"subscription","customer":"cus_1","status":"active",%s,"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`, tc.extra)
			})
			snap, err := p.GetSubscription(context.Background(), "sub_1")
			if err != nil {
				t.Fatalf("GetSubscription: %v", err)
			}
			if tc.wantLast4 == "" {
				if snap.PaymentMethod != nil {
					t.Fatalf("payment method = %+v, want nil", snap.PaymentMethod)
				}
				return
			}
			if snap.PaymentMethod == nil || snap.PaymentMethod.Last4 != tc.wantLast4 {
				t.Fatalf("payment method = %+v, want last4 %s", snap.PaymentMethod, tc.wantLast4)
			}
		})
	}
}

func TestGetDefaultPaymentMethod_FallsBackToDefaultSource(t *testing.T) {
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		expand := expandValues(r.URL.Query())
		if !slices.Contains(expand, "default_source") || !slices.Contains(expand, "invoice_settings.default_payment_method") {
			t.Errorf("expand = %v", expand)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":null},"default_source":{"id":"card_1","object":"card","brand":"MasterCard","last4":"4444","exp_month":3,"exp_year":2033}}`)
	})
	card, err := p.GetDefaultPaymentMethod(context.Background(), "cus_1")
	if err != nil {
		t.Fatal(err)
	}
	if card == nil || card.Last4 != "4444" || card.ExpMonth != 3 || card.ExpYear != 2033 {
		t.Fatalf("card = %+v, want the default_source card", card)
	}
}

func TestParseWebhook_PaymentMethodSyncHints(t *testing.T) {
	p := newWebhookTestProvider()
	cases := []struct {
		name         string
		payload      string
		wantSub      string
		wantCustomer string
	}{
		{
			name:         "customer default card changed",
			payload:      `{"id":"evt_cu1","object":"event","type":"customer.updated","created":1700000000,"data":{"object":{"id":"cus_1","object":"customer","metadata":{"user_id":"u1"},"invoice_settings":{"default_payment_method":"pm_new"}},"previous_attributes":{"invoice_settings":{"default_payment_method":"pm_old"}}}}`,
			wantCustomer: "cus_1",
		},
		{
			name:         "customer default card set for the first time",
			payload:      `{"id":"evt_cu2","object":"event","type":"customer.updated","created":1700000000,"data":{"object":{"id":"cus_1","object":"customer","invoice_settings":{"default_payment_method":"pm_new"}},"previous_attributes":{"invoice_settings":{"default_payment_method":null}}}}`,
			wantCustomer: "cus_1",
		},
		{
			name:    "customer updated without card change",
			payload: `{"id":"evt_cu3","object":"event","type":"customer.updated","created":1700000000,"data":{"object":{"id":"cus_1","object":"customer","email":"new@example.com"},"previous_attributes":{"email":"old@example.com"}}}`,
		},
		{
			name:    "subscription created",
			payload: `{"id":"evt_sc","object":"event","type":"customer.subscription.created","created":1700000000,"data":{"object":{"id":"sub_new","object":"subscription","customer":"cus_1","status":"trialing","payment_settings":{"save_default_payment_method":"off"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m"}}]}}}}`,
			wantSub: "sub_new",
		},
		{
			name:    "subscription created already saving the card",
			payload: `{"id":"evt_sc2","object":"event","type":"customer.subscription.created","created":1700000000,"data":{"object":{"id":"sub_new","object":"subscription","customer":"cus_1","status":"trialing","payment_settings":{"save_default_payment_method":"on_subscription"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m"}}]}}}}`,
		},
		{
			name:    "subscription created for another product",
			payload: `{"id":"evt_sc3","object":"event","type":"customer.subscription.created","created":1700000000,"data":{"object":{"id":"sub_other","object":"subscription","customer":"cus_1","status":"active","items":{"data":[{"id":"si_1","price":{"id":"price_other_product"}}]}}}}`,
		},
		{
			name:    "subscription created already ended",
			payload: `{"id":"evt_sc4","object":"event","type":"customer.subscription.created","created":1700000000,"data":{"object":{"id":"sub_gone","object":"subscription","customer":"cus_1","status":"incomplete_expired","items":{"data":[{"id":"si_1","price":{"id":"price_pro_m"}}]}}}}`,
		},
		{
			name:    "invoice payment failed",
			payload: `{"id":"evt_pf","object":"event","type":"invoice.payment_failed","created":1700000000,"data":{"object":{"id":"in_1","object":"invoice","customer":"cus_1","subscription":"sub_renew"}}}`,
			wantSub: "sub_renew",
		},
		{
			name:    "invoice paid has no hint",
			payload: `{"id":"evt_ip","object":"event","type":"invoice.paid","created":1700000000,"data":{"object":{"id":"in_1","object":"invoice","customer":"cus_1","subscription":"sub_renew","billing_reason":"subscription_create"}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(tc.payload)
			res, err := p.VerifyAndParseWebhook(payload, signTestPayload(t, payload, testWebhookSecret))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if res.SavePaymentMethodSubscriptionID != tc.wantSub {
				t.Errorf("SavePaymentMethodSubscriptionID = %q, want %q", res.SavePaymentMethodSubscriptionID, tc.wantSub)
			}
			if res.DefaultPaymentMethodChangedCustomerID != tc.wantCustomer {
				t.Errorf("DefaultPaymentMethodChangedCustomerID = %q, want %q", res.DefaultPaymentMethodChangedCustomerID, tc.wantCustomer)
			}
			if tc.wantCustomer != "" && res.UserHint.ProviderCustomerID != tc.wantCustomer {
				t.Errorf("customer hint = %q, want %q", res.UserHint.ProviderCustomerID, tc.wantCustomer)
			}
		})
	}
}

// expandValues collects expand[0], expand[1], ... from a GET query.
func expandValues(q url.Values) []string {
	var out []string
	for k, v := range q {
		if strings.HasPrefix(k, "expand") {
			out = append(out, v...)
		}
	}
	return out
}
