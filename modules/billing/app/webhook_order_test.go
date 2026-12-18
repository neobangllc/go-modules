package app_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/adapter/eventbus"
	"github.com/brizenchi/go-modules/modules/billing/adapter/repo"
	stripeadapter "github.com/brizenchi/go-modules/modules/billing/adapter/stripe"
	"github.com/brizenchi/go-modules/modules/billing/app"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	stripesdk "github.com/stripe/stripe-go/v76"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const testOrderWebhookSecret = "whsec_not-a-real-secret-for-order-tests"

func signOrderWebhook(t *testing.T, payload []byte) string {
	t.Helper()
	ts := time.Now().Unix()
	mac := hmac.New(sha256.New, []byte(testOrderWebhookSecret))
	fmt.Fprintf(mac, "%d.%s", ts, payload)
	return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

// TestWebhookService_CheckoutAndSubscriptionEventsAllSixOrders verifies issue #46:
// customer.subscription.created (T-3, incomplete), customer.subscription.updated
// (T-1, active with period_end), and checkout.session.completed (T) must always
// produce an active subscription with non-null period_start/period_end across all
// 6 arrival permutations — both when Stripe GetSubscription succeeds and when it
// fails and falls back to the incomplete session payload.
func TestWebhookService_CheckoutAndSubscriptionEventsAllSixOrders(t *testing.T) {
	const (
		baseTS      int64 = 1765000000
		periodStart int64 = 1765000000
		periodEnd   int64 = 1767592000
	)

	type rawEvent struct {
		name    string
		payload []byte
	}
	evCreated := rawEvent{
		name: "created",
		payload: []byte(fmt.Sprintf(`{
			"id": "evt_sub_created",
			"object": "event",
			"type": "customer.subscription.created",
			"created": %d,
			"data": {
				"object": {
					"id": "sub_order_46",
					"customer": "cus_order_46",
					"status": "incomplete",
					"cancel_at_period_end": false,
					"current_period_start": %d,
					"current_period_end": %d,
					"metadata": {"user_id": "u_order_46"},
					"items": {"data": [{"price": {"id": "price_pro_m", "product": "prod_pro"}}]}
				}
			}
		}`, baseTS-3, periodStart, periodEnd)),
	}
	evUpdated := rawEvent{
		name: "updated",
		payload: []byte(fmt.Sprintf(`{
			"id": "evt_sub_updated",
			"object": "event",
			"type": "customer.subscription.updated",
			"created": %d,
			"data": {
				"object": {
					"id": "sub_order_46",
					"customer": "cus_order_46",
					"status": "active",
					"cancel_at_period_end": false,
					"current_period_start": %d,
					"current_period_end": %d,
					"metadata": {"user_id": "u_order_46"},
					"items": {"data": [{"price": {"id": "price_pro_m", "product": "prod_pro"}}]}
				}
			}
		}`, baseTS-1, periodStart, periodEnd)),
	}
	evCheckout := rawEvent{
		name: "checkout",
		payload: []byte(fmt.Sprintf(`{
			"id": "evt_checkout_completed",
			"object": "event",
			"type": "checkout.session.completed",
			"created": %d,
			"data": {
				"object": {
					"id": "cs_order_46",
					"mode": "subscription",
					"payment_status": "paid",
					"customer": "cus_order_46",
					"subscription": "sub_order_46",
					"client_reference_id": "u_order_46",
					"metadata": {
						"user_id": "u_order_46",
						"product_type": "subscription",
						"plan": "pro",
						"interval": "monthly",
						"price_id": "price_pro_m",
						"trial_days": "0"
					}
				}
			}
		}`, baseTS)),
	}

	permutations := [][]rawEvent{
		{evCreated, evUpdated, evCheckout},
		{evCreated, evCheckout, evUpdated},
		{evUpdated, evCreated, evCheckout},
		{evUpdated, evCheckout, evCreated},
		{evCheckout, evCreated, evUpdated},
		{evCheckout, evUpdated, evCreated},
	}

	for _, fetchOK := range []bool{true, false} {
		modeName := "fetch_ok"
		if !fetchOK {
			modeName = "fetch_fallback"
		}
		for _, order := range permutations {
			caseName := fmt.Sprintf("%s/%s_%s_%s", modeName, order[0].name, order[1].name, order[2].name)
			t.Run(caseName, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if !fetchOK {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte(`{"error":{"message":"unavailable","type":"api_error"}}`))
						return
					}
					if r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_order_46" {
						fmt.Fprintf(w, `{
							"id":"sub_order_46",
							"customer":"cus_order_46",
							"status":"active",
							"cancel_at_period_end":false,
							"current_period_start":%d,
							"current_period_end":%d,
							"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","product":"prod_pro","recurring":{"interval":"month"}}}]}
						}`, periodStart, periodEnd)
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				t.Cleanup(srv.Close)

				prevKey := stripesdk.Key
				stripesdk.Key = "sk_test_not-a-real-key"
				stripesdk.SetBackend(stripesdk.APIBackend, stripesdk.GetBackendWithConfig(stripesdk.APIBackend, &stripesdk.BackendConfig{
					URL:               stripesdk.String(srv.URL),
					HTTPClient:        srv.Client(),
					MaxNetworkRetries: stripesdk.Int64(0),
				}))
				t.Cleanup(func() {
					stripesdk.Key = prevKey
					stripesdk.SetBackend(stripesdk.APIBackend, stripesdk.GetBackendWithConfig(stripesdk.APIBackend, &stripesdk.BackendConfig{}))
				})

				db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{
					Logger: logger.Default.LogMode(logger.Silent),
				})
				if err != nil {
					t.Fatalf("open sqlite: %v", err)
				}
				sqlDB, _ := db.DB()
				t.Cleanup(func() { _ = sqlDB.Close() })
				if err := repo.AutoMigrate(db); err != nil {
					t.Fatalf("AutoMigrate: %v", err)
				}

				provider := stripeadapter.NewProvider(stripeadapter.Config{
					Enabled:       true,
					SecretKey:     "sk_test_not-a-real-key",
					WebhookSecret: testOrderWebhookSecret,
					SubscriptionPrices: map[domain.PlanType]map[domain.BillingInterval]string{
						domain.PlanPro: {domain.IntervalMonthly: "price_pro_m"},
					},
				})
				subRepo := repo.NewSubscriptionRepo(db)
				evtRepo := repo.NewBillingEventRepo(db)
				svc := app.NewWebhookService(provider, evtRepo, subRepo, nil, eventbus.NewInProc())

				for _, ev := range order {
					if _, err := svc.Process(t.Context(), ev.payload, signOrderWebhook(t, ev.payload)); err != nil {
						t.Fatalf("Process(%s): %v", ev.name, err)
					}
				}

				got, err := subRepo.FindByUser(t.Context(), "u_order_46")
				if err != nil {
					t.Fatalf("FindByUser: %v", err)
				}
				if got.Status != string(domain.StatusActive) {
					t.Fatalf("status = %q, want active", got.Status)
				}
				if got.Plan != string(domain.PlanPro) || got.BillingInterval != string(domain.IntervalMonthly) {
					t.Fatalf("plan/interval = %q/%q, want pro/monthly", got.Plan, got.BillingInterval)
				}
				if got.PeriodStart == nil || got.PeriodStart.Unix() != periodStart {
					t.Fatalf("period_start = %v, want %d", got.PeriodStart, periodStart)
				}
				if got.PeriodEnd == nil || got.PeriodEnd.Unix() != periodEnd {
					t.Fatalf("period_end = %v, want %d", got.PeriodEnd, periodEnd)
				}
			})
		}
	}
}
