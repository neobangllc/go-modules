package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/app"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/port"
	"github.com/gin-gonic/gin"
)

type endTrialTestProvider struct {
	handlerTestProvider
	snapshot        *domain.SubscriptionSnapshot
	endTrialResult  *domain.EndTrialResult
	endTrialErr     error
	previewResult   *domain.EndTrialPreview
	previewErr      error
	endTrialCalls   int
	previewEndCalls int
}

func (p *endTrialTestProvider) GetSubscription(ctx context.Context, providerSubscriptionID string) (*domain.SubscriptionSnapshot, error) {
	if p.snapshot != nil {
		return p.snapshot, nil
	}
	return p.handlerTestProvider.GetSubscription(ctx, providerSubscriptionID)
}

func (p *endTrialTestProvider) EndTrialNow(ctx context.Context, providerSubscriptionID string) (*domain.EndTrialResult, error) {
	p.endTrialCalls++
	if p.endTrialErr != nil {
		return nil, p.endTrialErr
	}
	return p.endTrialResult, nil
}

func (p *endTrialTestProvider) PreviewEndTrial(ctx context.Context, providerCustomerID, providerSubscriptionID string) (*domain.EndTrialPreview, error) {
	p.previewEndCalls++
	if p.previewErr != nil {
		return nil, p.previewErr
	}
	return p.previewResult, nil
}

func mountEndTrialRouter(provider port.Provider, customer port.Customer) *gin.Engine {
	gin.SetMode(gin.TestMode)
	subs := app.NewSubscriptionService(provider, handlerTestCustomerStore{customer: customer}, handlerTestBus{})
	h := NewHandler(Deps{
		Subscription: subs,
		GetUserID: func(*gin.Context) (string, bool) {
			return customer.UserID, customer.UserID != ""
		},
	})
	router := gin.New()
	Mount(h, router.Group("/public"), router.Group("/api/v1"))
	return router
}

func TestEndTrialHandler_PaidSuccess(t *testing.T) {
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	end := time.Date(2027, 1, 18, 12, 0, 0, 0, time.UTC)
	trialEnd := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	prov := &endTrialTestProvider{
		snapshot: &domain.SubscriptionSnapshot{
			ProviderSubscriptionID: "sub_trial",
			ProviderCustomerID:     "cus_1",
			Plan:                   domain.PlanPro,
			Interval:               domain.IntervalMonthly,
			Status:                 domain.StatusTrialing,
			TrialEnd:               &trialEnd,
		},
		endTrialResult: &domain.EndTrialResult{
			ProviderSubscriptionID: "sub_trial",
			Snapshot: domain.SubscriptionSnapshot{
				ProviderSubscriptionID: "sub_trial",
				ProviderCustomerID:     "cus_1",
				Plan:                   domain.PlanPro,
				Interval:               domain.IntervalMonthly,
				Status:                 domain.StatusActive,
				PeriodStart:            &start,
				PeriodEnd:              &end,
			},
			PaymentStatus:    domain.EndTrialPaymentPaid,
			InvoiceID:        "in_paid_1",
			InvoiceStatus:    "paid",
			HostedInvoiceURL: "https://invoice.stripe.test/should_be_omitted_when_paid",
			AmountPaid:       1900,
			AmountDue:        1900,
			Currency:         "usd",
		},
	}

	router := mountEndTrialRouter(prov, port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_trial",
		SubscriptionStatus:     domain.StatusTrialing,
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/stripe/subscription/end-trial", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want 200", w.Code, w.Body.String())
	}
	var env struct {
		Code int              `json:"code"`
		Msg  string           `json:"msg"`
		Data endTrialResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if env.Code != http.StatusOK || env.Data.Status != "active" || env.Data.SubscriptionStatus != domain.StatusActive || env.Data.PaymentStatus != domain.EndTrialPaymentPaid {
		t.Fatalf("unexpected response: %+v", env)
	}
	if env.Data.AmountPaid != 1900 || env.Data.AmountDue != 1900 || env.Data.Currency != "usd" {
		t.Fatalf("unexpected money fields: %+v", env.Data)
	}
	if env.Data.CurrentPeriodStart != "2026-12-18T12:00:00Z" || env.Data.CurrentPeriodEnd != "2027-01-18T12:00:00Z" || env.Data.NextBillingAt != "2027-01-18T12:00:00Z" {
		t.Fatalf("unexpected timestamps: %+v", env.Data)
	}
	if env.Data.HostedInvoiceURL != "" {
		t.Fatalf("hosted_invoice_url should be omitted when paid, got %q", env.Data.HostedInvoiceURL)
	}
}

func TestEndTrialHandler_PaymentFailedAndRequiresAction(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name          string
		paymentStatus domain.EndTrialPaymentStatus
		subStatus     domain.SubscriptionStatus
		wantStatus    string
	}{
		{
			name:          "payment failed",
			paymentStatus: domain.EndTrialPaymentFailed,
			subStatus:     domain.StatusPastDue,
			wantStatus:    "payment_failed",
		},
		{
			name:          "requires action",
			paymentStatus: domain.EndTrialPaymentRequiresAction,
			subStatus:     domain.StatusIncomplete,
			wantStatus:    "requires_action",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prov := &endTrialTestProvider{
				snapshot: &domain.SubscriptionSnapshot{
					ProviderSubscriptionID: "sub_trial",
					Status:                 domain.StatusTrialing,
					TrialEnd:               &trialEnd,
				},
				endTrialResult: &domain.EndTrialResult{
					ProviderSubscriptionID: "sub_trial",
					Snapshot: domain.SubscriptionSnapshot{
						ProviderSubscriptionID: "sub_trial",
						Plan:                   domain.PlanPro,
						Interval:               domain.IntervalMonthly,
						Status:                 tc.subStatus,
					},
					PaymentStatus:    tc.paymentStatus,
					InvoiceID:        "in_open_1",
					InvoiceStatus:    "open",
					HostedInvoiceURL: "https://invoice.stripe.test/pay_1",
					AmountPaid:       0,
					AmountDue:        1900,
					Currency:         "usd",
				},
			}
			router := mountEndTrialRouter(prov, port.Customer{
				UserID:                 "u1",
				ProviderCustomerID:     "cus_1",
				ProviderSubscriptionID: "sub_trial",
				SubscriptionStatus:     domain.StatusTrialing,
			})

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/stripe/subscription/end-trial", nil))

			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", w.Code, w.Body.String())
			}
			var env struct {
				Code int              `json:"code"`
				Data endTrialResponse `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Data.Status != tc.wantStatus || env.Data.PaymentStatus != tc.paymentStatus || env.Data.SubscriptionStatus != tc.subStatus {
				t.Fatalf("unexpected status fields: %+v", env.Data)
			}
			if env.Data.HostedInvoiceURL != "https://invoice.stripe.test/pay_1" {
				t.Fatalf("hosted_invoice_url = %q, want invoice url", env.Data.HostedInvoiceURL)
			}
		})
	}
}

func TestEndTrialAndPreviewHandlers_ReturnReasonWhenNotTrialing(t *testing.T) {
	prov := &endTrialTestProvider{
		snapshot: &domain.SubscriptionSnapshot{
			ProviderSubscriptionID: "sub_active",
			Status:                 domain.StatusActive,
		},
	}
	router := mountEndTrialRouter(prov, port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_active",
		SubscriptionStatus:     domain.StatusActive,
	})

	for _, path := range []string{
		"/api/v1/stripe/subscription/end-trial",
		"/api/v1/stripe/subscription/end-trial/preview",
	} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", w.Code, w.Body.String())
			}
			var env struct {
				Code int `json:"code"`
				Data struct {
					Reason string `json:"reason"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Code != http.StatusBadRequest || env.Data.Reason != "subscription_not_trialing" {
				t.Fatalf("unexpected envelope: %+v", env)
			}
		})
	}
}

func TestPreviewEndTrialHandler_Success(t *testing.T) {
	trialEnd := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	nextBilling := time.Date(2027, 1, 18, 12, 0, 0, 0, time.UTC)

	prov := &endTrialTestProvider{
		snapshot: &domain.SubscriptionSnapshot{
			ProviderSubscriptionID: "sub_trial",
			Plan:                   domain.PlanPro,
			Interval:               domain.IntervalMonthly,
			Status:                 domain.StatusTrialing,
			TrialEnd:               &trialEnd,
		},
		previewResult: &domain.EndTrialPreview{
			Plan:            domain.PlanPro,
			Interval:        domain.IntervalMonthly,
			AmountDue:       1900,
			Currency:        "usd",
			CurrentTrialEnd: &trialEnd,
			NextBillingAt:   &nextBilling,
			PeriodEnd:       &nextBilling,
			Message:         "ending the trial now will charge the subscription immediately and start the paid billing period",
		},
	}
	router := mountEndTrialRouter(prov, port.Customer{
		UserID:                 "u1",
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_trial",
		SubscriptionStatus:     domain.StatusTrialing,
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/stripe/subscription/end-trial/preview", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want 200", w.Code, w.Body.String())
	}
	var env struct {
		Code int                     `json:"code"`
		Data previewEndTrialResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Code != http.StatusOK || env.Data.Plan != domain.PlanPro || env.Data.BillingCycle != domain.IntervalMonthly {
		t.Fatalf("unexpected preview plan: %+v", env)
	}
	if env.Data.AmountDue != 1900 || env.Data.Currency != "usd" {
		t.Fatalf("unexpected money fields: %+v", env.Data)
	}
	if env.Data.CurrentTrialEnd != "2026-12-25T12:00:00Z" || env.Data.NextBillingAt != "2027-01-18T12:00:00Z" || env.Data.PeriodEnd != "2027-01-18T12:00:00Z" {
		t.Fatalf("unexpected dates: %+v", env.Data)
	}
}
