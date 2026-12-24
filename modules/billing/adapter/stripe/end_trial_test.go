package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
)

func TestEndTrialNow_DisabledProvider(t *testing.T) {
	p := NewProvider(Config{Enabled: false})
	if _, err := p.EndTrialNow(context.Background(), "sub_trial"); !errors.Is(err, domain.ErrProviderDisabled) {
		t.Fatalf("EndTrialNow err = %v, want ErrProviderDisabled", err)
	}
	if _, err := p.PreviewEndTrial(context.Background(), "cus_1", "sub_trial"); !errors.Is(err, domain.ErrProviderDisabled) {
		t.Fatalf("PreviewEndTrial err = %v, want ErrProviderDisabled", err)
	}
}

func TestEndTrialNow_PaidSuccessAndIdempotencyKey(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).Unix()
	periodStart := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Unix()
	periodEnd := time.Date(2027, 1, 18, 12, 0, 0, 0, time.UTC).Unix()

	var (
		updateForm     url.Values
		idempotencyKey string
		updateCalls    int
	)
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_trial":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_trial",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "trialing",
				"currency":             "usd",
				"trial_start":          periodStart - 86400,
				"trial_end":            trialEnd,
				"current_period_start": periodStart - 86400,
				"current_period_end":   trialEnd,
				"items": map[string]any{
					"data": []any{
						map[string]any{
							"id": "si_1",
							"price": map[string]any{
								"id":        "price_pro_m",
								"product":   "prod_pro",
								"recurring": map[string]any{"interval": "month"},
							},
						},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/subscriptions/sub_trial":
			updateCalls++
			updateForm = readForm(t, r)
			idempotencyKey = r.Header.Get("Idempotency-Key")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_trial",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "active",
				"currency":             "usd",
				"current_period_start": periodStart,
				"current_period_end":   periodEnd,
				"cancel_at_period_end": false,
				"items": map[string]any{
					"data": []any{
						map[string]any{
							"id": "si_1",
							"price": map[string]any{
								"id":        "price_pro_m",
								"product":   "prod_pro",
								"recurring": map[string]any{"interval": "month"},
							},
						},
					},
				},
				"latest_invoice": map[string]any{
					"id":                 "in_paid_1",
					"object":             "invoice",
					"status":             "paid",
					"amount_paid":        1900,
					"amount_due":         1900,
					"amount_remaining":   0,
					"currency":           "usd",
					"hosted_invoice_url": "https://invoice.stripe.test/paid_1",
					"payment_intent": map[string]any{
						"id":     "pi_paid_1",
						"status": "succeeded",
					},
				},
			})
		default:
			t.Fatalf("unexpected stripe request: %s %s", r.Method, r.URL.Path)
		}
	})

	res, err := p.EndTrialNow(context.Background(), "sub_trial")
	if err != nil {
		t.Fatalf("EndTrialNow: %v", err)
	}
	if updateCalls != 1 {
		t.Fatalf("update calls = %d, want 1", updateCalls)
	}
	if got := updateForm.Get("trial_end"); got != "now" {
		t.Fatalf("trial_end = %q, want now", got)
	}
	if got := updateForm.Get("payment_behavior"); got != "pending_if_incomplete" {
		t.Fatalf("payment_behavior = %q, want pending_if_incomplete", got)
	}
	if updateForm.Has("cancel_at_period_end") || updateForm.Has("cancel_at") {
		t.Fatalf("unexpected cancel fields on non-canceling trial: %v", updateForm)
	}
	expands := []string{updateForm.Get("expand[0]"), updateForm.Get("expand[1]")}
	if !slices.Contains(expands, "latest_invoice") || !slices.Contains(expands, "latest_invoice.payment_intent") {
		t.Fatalf("expand = %v, want latest_invoice and latest_invoice.payment_intent", expands)
	}
	wantKey := stableIdempotencyKey("end-trial", "sub_trial", "1798156800", "")
	if idempotencyKey != wantKey {
		t.Fatalf("Idempotency-Key = %q, want %q", idempotencyKey, wantKey)
	}
	if res.PaymentStatus != domain.EndTrialPaymentPaid {
		t.Fatalf("payment_status = %q, want paid", res.PaymentStatus)
	}
	if res.Snapshot.Status != domain.StatusActive || res.Snapshot.Plan != domain.PlanPro || res.Snapshot.Interval != domain.IntervalMonthly {
		t.Fatalf("unexpected snapshot: %+v", res.Snapshot)
	}
	if res.Snapshot.ProductType != domain.ProductSubscription {
		t.Fatalf("product_type = %q, want subscription", res.Snapshot.ProductType)
	}
	if res.Snapshot.PeriodStart == nil || res.Snapshot.PeriodStart.Unix() != periodStart {
		t.Fatalf("period_start = %v, want %d", res.Snapshot.PeriodStart, periodStart)
	}
	if res.Snapshot.PeriodEnd == nil || res.Snapshot.PeriodEnd.Unix() != periodEnd {
		t.Fatalf("period_end = %v, want %d", res.Snapshot.PeriodEnd, periodEnd)
	}
	if res.InvoiceID != "in_paid_1" || res.InvoiceStatus != "paid" || res.AmountPaid != 1900 || res.AmountDue != 1900 || res.Currency != "usd" {
		t.Fatalf("unexpected invoice fields: %+v", res)
	}

	// Deterministic idempotency key on concurrent/repeated call for same trial_end.
	firstKey := idempotencyKey
	if _, err := p.EndTrialNow(context.Background(), "sub_trial"); err != nil {
		t.Fatalf("second EndTrialNow: %v", err)
	}
	if idempotencyKey != firstKey {
		t.Fatalf("second Idempotency-Key = %q, want %q", idempotencyKey, firstKey)
	}
}

func TestEndTrialNow_ClearsCancelAtPeriodEndDuringTrial(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).Unix()
	var updateForm url.Values

	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_trial_canceling",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "trialing",
				"cancel_at_period_end": true,
				"trial_end":            trialEnd,
				"items":                map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_pro_m"}}}},
			})
		case http.MethodPost:
			updateForm = readForm(t, r)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_trial_canceling",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "active",
				"cancel_at_period_end": false,
				"current_period_start": trialEnd - 86400,
				"current_period_end":   trialEnd + 30*86400,
				"items":                map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_pro_m"}}}},
				"latest_invoice": map[string]any{
					"id":               "in_paid_2",
					"status":           "paid",
					"amount_paid":      1900,
					"amount_due":       1900,
					"amount_remaining": 0,
					"currency":         "usd",
				},
			})
		}
	})

	res, err := p.EndTrialNow(context.Background(), "sub_trial_canceling")
	if err != nil {
		t.Fatalf("EndTrialNow: %v", err)
	}
	if updateForm.Get("trial_end") != "now" {
		t.Fatalf("trial_end = %q, want now", updateForm.Get("trial_end"))
	}
	if updateForm.Get("cancel_at_period_end") != "false" {
		t.Fatalf("cancel_at_period_end = %q, want false", updateForm.Get("cancel_at_period_end"))
	}
	if updateForm.Has("cancel_at") {
		t.Fatalf("must not send cancel_at alongside cancel_at_period_end: %v", updateForm)
	}
	if res.Snapshot.CancelAtPeriodEnd || res.Snapshot.Status != domain.StatusActive {
		t.Fatalf("unexpected snapshot: %+v", res.Snapshot)
	}
}

func TestEndTrialNow_ClearsCancelAtTimestampDuringTrial(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).Unix()
	var updateForms []url.Values

	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":               "sub_trial_cancel_at",
				"object":           "subscription",
				"payment_settings": map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":         "cus_1",
				"status":           "trialing",
				"cancel_at":        trialEnd - 3600,
				"trial_end":        trialEnd,
				"items":            map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_pro_m"}}}},
			})
		case http.MethodPost:
			updateForms = append(updateForms, readForm(t, r))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_trial_cancel_at",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "active",
				"current_period_start": trialEnd - 86400,
				"current_period_end":   trialEnd + 30*86400,
				"items":                map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_pro_m"}}}},
				"latest_invoice": map[string]any{
					"id":               "in_paid_3",
					"status":           "paid",
					"amount_paid":      1900,
					"amount_due":       1900,
					"amount_remaining": 0,
					"currency":         "usd",
				},
			})
		}
	})

	if _, err := p.EndTrialNow(context.Background(), "sub_trial_cancel_at"); err != nil {
		t.Fatalf("EndTrialNow: %v", err)
	}
	// pending_if_incomplete rejects cancel_at, so it is cleared in its own
	// update before the trial is ended.
	if len(updateForms) != 2 {
		t.Fatalf("updates = %d, want 2 (clear cancel_at, then end trial)", len(updateForms))
	}
	clear, end := updateForms[0], updateForms[1]
	if !clear.Has("cancel_at") || clear.Get("cancel_at") != "" || clear.Has("trial_end") || clear.Has("payment_behavior") {
		t.Fatalf("clear update = %v, want only cancel_at=\"\"", clear)
	}
	if end.Has("cancel_at") || end.Has("cancel_at_period_end") || end.Get("trial_end") != "now" || end.Get("payment_behavior") != "pending_if_incomplete" {
		t.Fatalf("end-trial update = %v", end)
	}
}

func TestEndTrialNow_PaymentFailedAndRequiresAction(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).Unix()
	cases := []struct {
		name           string
		stripeStatus   string
		piStatus       string
		wantPayStatus  domain.EndTrialPaymentStatus
		wantSnapStatus domain.SubscriptionStatus
	}{
		{
			name:           "card declined past_due",
			stripeStatus:   "past_due",
			piStatus:       "requires_payment_method",
			wantPayStatus:  domain.EndTrialPaymentFailed,
			wantSnapStatus: domain.StatusPastDue,
		},
		{
			name:           "3DS requires_action incomplete",
			stripeStatus:   "incomplete",
			piStatus:       "requires_action",
			wantPayStatus:  domain.EndTrialPaymentRequiresAction,
			wantSnapStatus: domain.StatusIncomplete,
		},
		{
			name:           "active with open unpaid invoice never stays active",
			stripeStatus:   "active",
			piStatus:       "requires_payment_method",
			wantPayStatus:  domain.EndTrialPaymentFailed,
			wantSnapStatus: domain.StatusPastDue,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
						"items":            map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_pro_m"}}}},
					})
				case http.MethodPost:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id":                   "sub_fail",
						"object":               "subscription",
						"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
						"customer":             "cus_1",
						"status":               tc.stripeStatus,
						"currency":             "usd",
						"current_period_start": trialEnd - 86400,
						"current_period_end":   trialEnd + 30*86400,
						"items":                map[string]any{"data": []any{map[string]any{"id": "si_1", "price": map[string]any{"id": "price_pro_m"}}}},
						"latest_invoice": map[string]any{
							"id":                 "in_open_1",
							"status":             "open",
							"amount_paid":        0,
							"amount_due":         1900,
							"amount_remaining":   1900,
							"currency":           "usd",
							"hosted_invoice_url": "https://invoice.stripe.test/pay_open_1",
							"payment_intent": map[string]any{
								"id":     "pi_open_1",
								"status": tc.piStatus,
							},
						},
					})
				}
			})

			res, err := p.EndTrialNow(context.Background(), "sub_fail")
			if err != nil {
				t.Fatalf("EndTrialNow: %v", err)
			}
			if res.PaymentStatus != tc.wantPayStatus {
				t.Fatalf("payment_status = %q, want %q", res.PaymentStatus, tc.wantPayStatus)
			}
			if res.Snapshot.Status != tc.wantSnapStatus {
				t.Fatalf("snapshot status = %q, want %q", res.Snapshot.Status, tc.wantSnapStatus)
			}
			if res.HostedInvoiceURL != "https://invoice.stripe.test/pay_open_1" {
				t.Fatalf("hosted_invoice_url = %q", res.HostedInvoiceURL)
			}
			if res.AmountPaid != 0 || res.AmountDue != 1900 || res.InvoiceStatus != "open" {
				t.Fatalf("unexpected invoice fields: %+v", res)
			}
		})
	}
}

func TestEndTrialNow_RejectsNonTrialingStatuses(t *testing.T) {
	for _, status := range []string{"active", "canceled", "past_due", "incomplete", "unpaid"} {
		t.Run(status, func(t *testing.T) {
			updateCalls := 0
			p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost {
					updateCalls++
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":               "sub_non_trial",
					"object":           "subscription",
					"payment_settings": map[string]any{"save_default_payment_method": "on_subscription"},
					"customer":         "cus_1",
					"status":           status,
				})
			})
			_, err := p.EndTrialNow(context.Background(), "sub_non_trial")
			if !errors.Is(err, domain.ErrSubscriptionNotTrialing) {
				t.Fatalf("status=%s err=%v, want ErrSubscriptionNotTrialing", status, err)
			}
			if updateCalls != 0 {
				t.Fatalf("update calls = %d, want 0", updateCalls)
			}
		})
	}
}

func TestPreviewEndTrial_SuccessAndClearsCancelFlag(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC).Unix()
	periodStart := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Unix()
	nextBilling := time.Date(2027, 1, 18, 12, 0, 0, 0, time.UTC).Unix()
	var upcomingQuery url.Values

	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_trial":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                   "sub_trial",
				"object":               "subscription",
				"payment_settings":     map[string]any{"save_default_payment_method": "on_subscription"},
				"customer":             "cus_1",
				"status":               "trialing",
				"currency":             "usd",
				"cancel_at_period_end": true,
				"trial_end":            trialEnd,
				"items": map[string]any{
					"data": []any{
						map[string]any{
							"id": "si_1",
							"price": map[string]any{
								"id":        "price_pro_m",
								"recurring": map[string]any{"interval": "month"},
							},
						},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/invoices/create_preview":
			upcomingQuery = readForm(t, r)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object":       "invoice",
				"currency":     "usd",
				"amount_due":   1900,
				"period_start": periodStart,
				"period_end":   periodStart,
				"lines": map[string]any{
					"data": []any{
						map[string]any{
							"proration":         false,
							"subscription_item": "si_1",
							"price":             map[string]any{"id": "price_pro_m"},
							"period": map[string]any{
								"start": periodStart,
								"end":   nextBilling,
							},
						},
					},
				},
			})
		default:
			t.Fatalf("unexpected stripe request: %s %s", r.Method, r.URL.Path)
		}
	})

	preview, err := p.PreviewEndTrial(context.Background(), "cus_1", "sub_trial")
	if err != nil {
		t.Fatalf("PreviewEndTrial: %v", err)
	}
	if upcomingQuery.Get("subscription_details[trial_end]") != "now" || upcomingQuery.Get("subscription") != "sub_trial" {
		t.Fatalf("preview form = %v, want subscription and subscription_details[trial_end]=now", upcomingQuery)
	}
	if upcomingQuery.Get("subscription_details[cancel_at_period_end]") != "false" {
		t.Fatalf("subscription_details[cancel_at_period_end] = %q, want false", upcomingQuery.Get("subscription_details[cancel_at_period_end]"))
	}
	if preview.Plan != domain.PlanPro || preview.Interval != domain.IntervalMonthly {
		t.Fatalf("plan/interval = %s/%s, want pro/monthly", preview.Plan, preview.Interval)
	}
	if preview.AmountDue != 1900 || preview.Currency != "usd" {
		t.Fatalf("amount/currency = %d %s, want 1900 usd", preview.AmountDue, preview.Currency)
	}
	if preview.CurrentTrialEnd == nil || preview.CurrentTrialEnd.Unix() != trialEnd {
		t.Fatalf("current_trial_end = %v, want %d", preview.CurrentTrialEnd, trialEnd)
	}
	if preview.NextBillingAt == nil || preview.NextBillingAt.Unix() != nextBilling {
		t.Fatalf("next_billing_at = %v, want %d", preview.NextBillingAt, nextBilling)
	}
	if preview.PeriodEnd == nil || preview.PeriodEnd.Unix() != nextBilling {
		t.Fatalf("period_end = %v, want %d", preview.PeriodEnd, nextBilling)
	}
}

func TestPreviewEndTrial_RejectsNonTrialing(t *testing.T) {
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":               "sub_active",
			"object":           "subscription",
			"payment_settings": map[string]any{"save_default_payment_method": "on_subscription"},
			"customer":         "cus_1",
			"status":           "active",
		})
	})

	_, err := p.PreviewEndTrial(context.Background(), "cus_1", "sub_active")
	if !errors.Is(err, domain.ErrSubscriptionNotTrialing) {
		t.Fatalf("err = %v, want ErrSubscriptionNotTrialing", err)
	}
}
