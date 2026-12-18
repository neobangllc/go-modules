package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/brizenchi/go-modules/modules/billing/app"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/event"
	"github.com/brizenchi/go-modules/modules/billing/port"
	"github.com/gin-gonic/gin"
)

func TestSanitizeMetadata_DropsReservedAndEmpty(t *testing.T) {
	in := map[string]string{
		"referral":   "rwf_abc",
		"campaign":   "spring",
		"user_id":    "spoof",   // reserved → dropped
		"plan":       "premium", // reserved → dropped
		"":           "v",       // empty key → dropped
		"k":          "",        // empty value → dropped
		"  spaced  ": "  v  ",   // trimmed
	}
	out, err := sanitizeMetadata(in)
	if err != nil {
		t.Fatalf("sanitizeMetadata: %v", err)
	}

	if got := out["referral"]; got != "rwf_abc" {
		t.Errorf("referral = %q", got)
	}
	if got := out["campaign"]; got != "spring" {
		t.Errorf("campaign = %q", got)
	}
	if _, ok := out["user_id"]; ok {
		t.Errorf("user_id should be dropped (reserved)")
	}
	if _, ok := out["plan"]; ok {
		t.Errorf("plan should be dropped (reserved)")
	}
	if got := out["spaced"]; got != "v" {
		t.Errorf("trim failed, got %q", got)
	}
	if len(out) != 3 {
		t.Errorf("expected 3 entries, got %d: %+v", len(out), out)
	}
}

func TestHandleWebhookRejectsOversizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/stripe/webhook", bytes.NewReader(bytes.Repeat([]byte("x"), int(maxWebhookBodyBytes)+1)))

	NewHandler(Deps{}).HandleWebhook(ctx)

	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestSanitizeMetadata_NilOnEmpty(t *testing.T) {
	if out, err := sanitizeMetadata(nil); err != nil || out != nil {
		t.Errorf("nil input should yield nil, got %+v", out)
	}
	if out, err := sanitizeMetadata(map[string]string{"user_id": "x"}); err != nil || out != nil {
		t.Errorf("only-reserved input should yield nil, got %+v", out)
	}
}

func TestSanitizeMetadata_RejectsLimits(t *testing.T) {
	in := make(map[string]string, 50)
	for i := range 50 {
		in["k"+strconv.Itoa(i)] = "v"
	}
	if _, err := sanitizeMetadata(in); err == nil {
		t.Fatal("oversized metadata map should be rejected")
	}
	if _, err := sanitizeMetadata(map[string]string{strings.Repeat("k", maxMetadataKeyBytes+1): "v"}); err == nil {
		t.Fatal("oversized metadata key should be rejected")
	}
	if _, err := sanitizeMetadata(map[string]string{"k": strings.Repeat("v", maxMetadataValueBytes+1)}); err == nil {
		t.Fatal("oversized metadata value should be rejected")
	}
}

func TestCreateCheckoutSessionRejectsOversizedJSONBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := checkoutHandlerForTest(port.Customer{UserID: "u1", Email: "u@example.com"})
	body := `{"product_type":"credits","quantity":1,"success_url":"https://app.test/success","cancel_url":"https://app.test/cancel","metadata":{"large":"` + strings.Repeat("x", int(maxJSONBodyBytes)) + `"}}`
	req := httptest.NewRequest(http.MethodPost, "/stripe/checkout/session", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	handler.CreateCheckoutSession(c)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", w.Code, w.Body.String())
	}
}

func TestRespondAppErrorDoesNotLeakUnknownInternalError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/billing", nil)

	respondAppError(c, errors.New("database password super-secret-value"))

	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "internal billing error") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "super-secret-value") {
		t.Fatalf("internal detail leaked: %s", w.Body.String())
	}
}

func TestRespondPriceConfigurationErrorHasStableReasonWithoutProviderDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/stripe/checkout/session", nil)
	respondAppError(c, errors.Join(domain.ErrPriceConfiguration, errors.New("private provider detail")))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"reason":"billing_price_configuration"`) || strings.Contains(w.Body.String(), "private provider detail") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

type handlerTestProvider struct{}

func (handlerTestProvider) Name() string  { return "stripe" }
func (handlerTestProvider) Enabled() bool { return true }
func (handlerTestProvider) EnsureCustomer(ctx context.Context, userID, email, existingCustomerID string) (string, error) {
	return "cus_x", nil
}
func (handlerTestProvider) CreateCheckout(ctx context.Context, in domain.CheckoutInput) (*domain.CheckoutResult, error) {
	return &domain.CheckoutResult{SessionID: "cs_test", CheckoutURL: "https://checkout.stripe.test/session"}, nil
}
func (handlerTestProvider) GetCheckoutSession(ctx context.Context, providerSessionID string) (*domain.CheckoutSessionSnapshot, error) {
	return &domain.CheckoutSessionSnapshot{SessionID: providerSessionID, State: domain.CheckoutSessionOpen}, nil
}
func (handlerTestProvider) FindCheckoutSession(ctx context.Context, providerCustomerID, reservationID string) (*domain.CheckoutSessionSnapshot, error) {
	return nil, nil
}
func (handlerTestProvider) CancelSubscription(ctx context.Context, providerSubscriptionID string, mode domain.CancelMode) error {
	return nil
}
func (handlerTestProvider) ChangeSubscription(ctx context.Context, providerSubscriptionID string, in domain.SubscriptionChangeInput) (*domain.SubscriptionSnapshot, error) {
	return &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: providerSubscriptionID,
		Plan:                   in.Plan,
		Interval:               in.Interval,
		Status:                 domain.StatusActive,
	}, nil
}
func (handlerTestProvider) ScheduleSubscriptionChange(ctx context.Context, providerSubscriptionID string, in domain.SubscriptionChangeInput) (*domain.SubscriptionSnapshot, error) {
	return &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: providerSubscriptionID,
		Plan:                   in.Plan,
		Interval:               in.Interval,
		Status:                 domain.StatusActive,
	}, nil
}
func (handlerTestProvider) ReactivateSubscription(ctx context.Context, providerSubscriptionID string) error {
	return nil
}
func (handlerTestProvider) GetSubscription(ctx context.Context, providerSubscriptionID string) (*domain.SubscriptionSnapshot, error) {
	return &domain.SubscriptionSnapshot{ProviderSubscriptionID: providerSubscriptionID, Status: domain.StatusActive}, nil
}
func (handlerTestProvider) GetDefaultPaymentMethod(ctx context.Context, providerCustomerID string) (*domain.PaymentMethodCard, error) {
	return nil, nil
}
func (handlerTestProvider) ListInvoices(ctx context.Context, providerCustomerID string, page, limit int) ([]domain.InvoiceItem, int, error) {
	return []domain.InvoiceItem{}, 0, nil
}
func (handlerTestProvider) CreateBillingPortalSession(ctx context.Context, providerCustomerID, returnURL string) (*domain.PortalSessionResult, error) {
	return &domain.PortalSessionResult{URL: "https://billing.stripe.test/session_123"}, nil
}
func (handlerTestProvider) PreviewSubscriptionChange(ctx context.Context, providerCustomerID, providerSubscriptionID string, in domain.SubscriptionPreviewInput) (*domain.SubscriptionPreview, error) {
	mode := in.Mode
	if mode == "" {
		mode = domain.ChangeModeImmediateResetCycle
	}
	return &domain.SubscriptionPreview{
		Currency:             "usd",
		AmountDueNow:         30,
		TargetPlan:           in.Plan,
		TargetInterval:       in.Interval,
		Mode:                 mode,
		ImmediateCharge:      mode != domain.ChangeModePeriodEnd,
		EffectiveAtPeriodEnd: mode == domain.ChangeModePeriodEnd,
		Message:              "preview ready",
	}, nil
}
func (handlerTestProvider) VerifyAndParseWebhook(payload []byte, signature string) (*port.WebhookParseResult, error) {
	return nil, nil
}
func (handlerTestProvider) MapPriceToPlan(priceID string) (domain.PlanType, domain.BillingInterval) {
	return domain.PlanFree, ""
}
func (handlerTestProvider) CreditsPerUnit() int64 { return 40 }
func (handlerTestProvider) IsCreditsPriceID(priceID string) bool {
	return false
}
func (handlerTestProvider) LifetimePriceID() string { return "price_lifetime" }

type handlerTestCustomerStore struct {
	customer port.Customer
	err      error
}

func (s handlerTestCustomerStore) LoadCustomer(ctx context.Context, userID string) (port.Customer, error) {
	if s.err != nil {
		return port.Customer{}, s.err
	}
	return s.customer, nil
}
func (s handlerTestCustomerStore) SaveCustomerID(ctx context.Context, userID, provider, customerID string) error {
	return nil
}
func (s handlerTestCustomerStore) HasUsedTrial(ctx context.Context, userID string) (bool, error) {
	return false, nil
}

type handlerTestBus struct{}

func (handlerTestBus) Subscribe(kind event.Kind, listener port.Listener)     {}
func (handlerTestBus) Publish(ctx context.Context, env event.Envelope) error { return nil }

func checkoutHandlerForTest(customer port.Customer) *Handler {
	return NewHandler(Deps{
		Checkout: app.NewCheckoutService(handlerTestProvider{}, handlerTestCustomerStore{customer: customer}),
		GetUserID: func(c *gin.Context) (string, bool) {
			return "u1", true
		},
	})
}

func TestCreateCheckoutSessionReturnsConflictForOngoingSubscription(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := checkoutHandlerForTest(port.Customer{
		UserID:                 "u1",
		Email:                  "paid@example.com",
		ProviderSubscriptionID: "sub_ongoing",
		SubscriptionStatus:     domain.StatusActive,
	})
	req := httptest.NewRequest(http.MethodPost, "/stripe/checkout/session", bytes.NewBufferString(`{
		"product_type":"lifetime",
		"success_url":"https://app.test/success",
		"cancel_url":"https://app.test/cancel"
	}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	handler.CreateCheckoutSession(c)

	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s, want 409", w.Code, w.Body.String())
	}
}

func TestCreateCheckoutSessionRejectsInvalidCreditsQuantity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := checkoutHandlerForTest(port.Customer{UserID: "u1", Email: "u@example.com"})
	for _, body := range []string{
		`{"product_type":"credits","quantity":0,"success_url":"https://app.test/success","cancel_url":"https://app.test/cancel"}`,
		`{"product_type":"credits","quantity":-1,"success_url":"https://app.test/success","cancel_url":"https://app.test/cancel"}`,
		`{"product_type":"credits","quantity":101,"success_url":"https://app.test/success","cancel_url":"https://app.test/cancel"}`,
		`{"product_type":"credits","quantity":1.5,"success_url":"https://app.test/success","cancel_url":"https://app.test/cancel"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/stripe/checkout/session", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req

		handler.CreateCheckoutSession(c)

		if w.Code != http.StatusBadRequest {
			t.Fatalf("body=%s status=%d response=%s, want 400", body, w.Code, w.Body.String())
		}
	}
}

func TestCreateCheckoutSessionAllowsCreditsPriceIDOmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := checkoutHandlerForTest(port.Customer{UserID: "u1", Email: "u@example.com"})
	req := httptest.NewRequest(http.MethodPost, "/stripe/checkout/session", bytes.NewBufferString(`{
		"product_type":"credits",
		"quantity":1,
		"success_url":"https://app.test/success",
		"cancel_url":"https://app.test/cancel"
	}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	handler.CreateCheckoutSession(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", w.Code, w.Body.String())
	}
}

func TestChangeSubscriptionHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	subscription := app.NewSubscriptionService(
		handlerTestProvider{},
		handlerTestCustomerStore{customer: port.Customer{
			UserID:                 "u1",
			ProviderCustomerID:     "cus_x",
			ProviderSubscriptionID: "sub_x",
		}},
		handlerTestBus{},
	)
	handler := NewHandler(Deps{
		Subscription: subscription,
		GetUserID: func(c *gin.Context) (string, bool) {
			return "u1", true
		},
	})

	req := httptest.NewRequest(http.MethodPost, "/stripe/subscription/change", bytes.NewBufferString(`{"plan":"pro","interval":"monthly"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	handler.ChangeSubscription(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
}

func TestCreateBillingPortalSessionHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	subscription := app.NewSubscriptionService(
		handlerTestProvider{},
		handlerTestCustomerStore{customer: port.Customer{
			UserID:             "u1",
			ProviderCustomerID: "cus_x",
		}},
		handlerTestBus{},
	)
	handler := NewHandler(Deps{
		Subscription: subscription,
		GetUserID: func(c *gin.Context) (string, bool) {
			return "u1", true
		},
	})

	req := httptest.NewRequest(http.MethodPost, "/stripe/portal/session", bytes.NewBufferString(`{"return_url":"https://app.test/billing"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	handler.CreateBillingPortalSession(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
}

func TestPreviewSubscriptionChangeHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	subscription := app.NewSubscriptionService(
		handlerTestProvider{},
		handlerTestCustomerStore{customer: port.Customer{
			UserID:                 "u1",
			ProviderCustomerID:     "cus_x",
			ProviderSubscriptionID: "sub_x",
		}},
		handlerTestBus{},
	)
	handler := NewHandler(Deps{
		Subscription: subscription,
		GetUserID: func(c *gin.Context) (string, bool) {
			return "u1", true
		},
	})

	req := httptest.NewRequest(http.MethodPost, "/stripe/subscription/preview", bytes.NewBufferString(`{"plan":"premium","interval":"monthly"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req

	handler.PreviewSubscriptionChange(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
}

type snapshotHandlerTestProvider struct {
	handlerTestProvider
	current domain.SubscriptionSnapshot
}

func (p snapshotHandlerTestProvider) GetSubscription(_ context.Context, _ string) (*domain.SubscriptionSnapshot, error) {
	snap := p.current
	return &snap, nil
}

func TestSubscriptionPreviewAndChangeModeConsistency(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name     string
		current  domain.SubscriptionSnapshot
		body     string
		wantMode domain.SubscriptionChangeMode
	}{
		{
			name:     "monthly_upgrade_resets_cycle",
			current:  domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Plan: domain.PlanStarter, Interval: domain.IntervalMonthly, Status: domain.StatusActive},
			body:     `{"plan":"pro","interval":"monthly"}`,
			wantMode: domain.ChangeModeImmediateResetCycle,
		},
		{
			name:     "yearly_upgrade_resets_cycle",
			current:  domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Plan: domain.PlanPro, Interval: domain.IntervalYearly, Status: domain.StatusActive},
			body:     `{"plan":"premium","interval":"yearly"}`,
			wantMode: domain.ChangeModeImmediateResetCycle,
		},
		{
			name:     "downgrade_waits_for_period_end",
			current:  domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Plan: domain.PlanPremium, Interval: domain.IntervalMonthly, Status: domain.StatusActive},
			body:     `{"plan":"pro","interval":"monthly"}`,
			wantMode: domain.ChangeModePeriodEnd,
		},
		{
			name:     "yearly_to_monthly_waits_for_period_end",
			current:  domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Plan: domain.PlanPro, Interval: domain.IntervalYearly, Status: domain.StatusActive},
			body:     `{"plan":"pro","interval":"monthly"}`,
			wantMode: domain.ChangeModePeriodEnd,
		},
		{
			name:     "trial_upgrade_preserves_trial_cycle",
			current:  domain.SubscriptionSnapshot{ProviderSubscriptionID: "sub_x", Plan: domain.PlanStarter, Interval: domain.IntervalMonthly, Status: domain.StatusTrialing},
			body:     `{"plan":"premium","interval":"yearly"}`,
			wantMode: domain.ChangeModeImmediateProrated,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			subscription := app.NewSubscriptionService(
				snapshotHandlerTestProvider{current: tc.current},
				handlerTestCustomerStore{customer: port.Customer{
					UserID:                 "u1",
					ProviderCustomerID:     "cus_x",
					ProviderSubscriptionID: "sub_x",
				}},
				handlerTestBus{},
			)
			handler := NewHandler(Deps{
				Subscription: subscription,
				GetUserID:    func(*gin.Context) (string, bool) { return "u1", true },
			})

			wantFragment := `"change_mode":"` + string(tc.wantMode) + `"`

			wPreview := httptest.NewRecorder()
			cPreview, _ := gin.CreateTestContext(wPreview)
			cPreview.Request = httptest.NewRequest(http.MethodPost, "/stripe/subscription/preview", strings.NewReader(tc.body))
			cPreview.Request.Header.Set("Content-Type", "application/json")
			handler.PreviewSubscriptionChange(cPreview)
			if wPreview.Code != http.StatusOK || !strings.Contains(wPreview.Body.String(), wantFragment) {
				t.Fatalf("preview: status=%d body=%s, want %s", wPreview.Code, wPreview.Body.String(), wantFragment)
			}

			wChange := httptest.NewRecorder()
			cChange, _ := gin.CreateTestContext(wChange)
			cChange.Request = httptest.NewRequest(http.MethodPost, "/stripe/subscription/change", strings.NewReader(tc.body))
			cChange.Request.Header.Set("Content-Type", "application/json")
			handler.ChangeSubscription(cChange)
			if wChange.Code != http.StatusOK || !strings.Contains(wChange.Body.String(), wantFragment) {
				t.Fatalf("change: status=%d body=%s, want %s", wChange.Code, wChange.Body.String(), wantFragment)
			}
		})
	}
}

func TestPendingChangeErrorHasStableReason(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	respondAppError(c, domain.ErrPendingSubscriptionChange)
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"reason":"subscription_change_pending"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

type scheduleCancelProvider struct {
	handlerTestProvider
	subscriptionID string
}

func (p *scheduleCancelProvider) CancelScheduledChange(_ context.Context, id string) error {
	p.subscriptionID = id
	return nil
}

func TestCancelScheduledChangeRequiresIdentityAndUsesOwnedSubscription(t *testing.T) {
	for _, authenticated := range []bool{false, true} {
		provider := &scheduleCancelProvider{}
		service := app.NewSubscriptionService(provider, handlerTestCustomerStore{customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_owned"}}, handlerTestBus{})
		handler := NewHandler(Deps{Subscription: service, GetUserID: func(*gin.Context) (string, bool) { return "u1", authenticated }})
		router := gin.New()
		Mount(handler, router.Group("/public"), router.Group("/api/v1"))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/stripe/subscription/scheduled-change/cancel", strings.NewReader(`{"subscription_id":"sub_other"}`)))
		if authenticated {
			if w.Code != 200 || provider.subscriptionID != "sub_owned" {
				t.Fatalf("ownership: %d %s / %s", w.Code, w.Body, provider.subscriptionID)
			}
		} else if w.Code != 401 || provider.subscriptionID != "" {
			t.Fatalf("anonymous: %d %s", w.Code, w.Body)
		}
	}
}

func TestRespondAppErrorMapsAccountNotFoundToUnauthorized(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, err := range []error{
		domain.ErrAccountNotFound,
		fmt.Errorf("internal user query failed: %w", domain.ErrAccountNotFound),
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/stripe/subscription", nil)

		respondAppError(c, err)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("err=%v status=%d body=%s, want 401", err, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "internal user query failed") {
			t.Fatalf("internal detail leaked: %s", w.Body.String())
		}
		var body struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data any    `json:"data"`
		}
		if decErr := json.Unmarshal(w.Body.Bytes(), &body); decErr != nil {
			t.Fatalf("unmarshal response %q: %v", w.Body.String(), decErr)
		}
		if body.Code != http.StatusUnauthorized || body.Msg != domain.ErrAccountNotFound.Error() {
			t.Fatalf("unexpected envelope: %+v", body)
		}
	}
}

func TestAuthenticatedEndpointsReturnUnauthorizedWhenAccountMissing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	missingStore := handlerTestCustomerStore{err: domain.ErrAccountNotFound}
	handler := NewHandler(Deps{
		Checkout:     app.NewCheckoutService(handlerTestProvider{}, missingStore),
		Subscription: app.NewSubscriptionService(handlerTestProvider{}, missingStore, handlerTestBus{}),
		Query:        app.NewQueryService(handlerTestProvider{}, missingStore),
		GetUserID: func(*gin.Context) (string, bool) {
			return "u-stale-session", true
		},
	})
	router := gin.New()
	Mount(handler, router.Group("/public"), router.Group("/api/v1"))

	requests := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "get subscription", method: http.MethodGet, path: "/api/v1/stripe/subscription"},
		{name: "list invoices", method: http.MethodGet, path: "/api/v1/stripe/invoices"},
		{
			name:   "create checkout session",
			method: http.MethodPost,
			path:   "/api/v1/stripe/checkout/session",
			body:   `{"product_type":"credits","quantity":1,"success_url":"https://app.test/success","cancel_url":"https://app.test/cancel"}`,
		},
		{
			name:   "preview subscription change",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/preview",
			body:   `{"plan":"pro","interval":"monthly"}`,
		},
		{
			name:   "change subscription",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/change",
			body:   `{"plan":"pro","interval":"monthly"}`,
		},
		{
			name:   "end trial",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/end-trial",
		},
		{
			name:   "preview end trial",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/end-trial/preview",
		},
		{
			name:   "cancel scheduled change",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/scheduled-change/cancel",
		},
		{
			name:   "cancel subscription",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/cancel",
			body:   `{"cancel_type":"end_of_period"}`,
		},
		{
			name:   "reactivate subscription",
			method: http.MethodPost,
			path:   "/api/v1/stripe/subscription/reactivate",
		},
		{
			name:   "create billing portal session",
			method: http.MethodPost,
			path:   "/api/v1/stripe/portal/session",
			body:   `{"return_url":"https://app.test/billing"}`,
		},
	}

	for _, tc := range requests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s status=%d body=%s, want 401", tc.method, tc.path, w.Code, w.Body.String())
			}
			var env struct {
				Code int    `json:"code"`
				Msg  string `json:"msg"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal %q: %v", w.Body.String(), err)
			}
			if env.Code != http.StatusUnauthorized || env.Msg != domain.ErrAccountNotFound.Error() {
				t.Fatalf("%s %s envelope=%+v", tc.method, tc.path, env)
			}
		})
	}
}
