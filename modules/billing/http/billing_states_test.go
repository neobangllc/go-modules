package http

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brizenchi/go-modules/modules/billing/app"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/port"
	"github.com/gin-gonic/gin"
)

type pastDueProvider struct {
	handlerTestProvider
	canceledNow string
}

func (p *pastDueProvider) GetSubscription(_ context.Context, id string) (*domain.SubscriptionSnapshot, error) {
	return &domain.SubscriptionSnapshot{ProviderSubscriptionID: id, Status: domain.StatusPastDue}, nil
}

func (p *pastDueProvider) CancelSubscriptionNow(_ context.Context, id string) (*domain.SubscriptionSnapshot, error) {
	p.canceledNow = id
	return &domain.SubscriptionSnapshot{ProviderSubscriptionID: id, Status: domain.StatusCanceled}, nil
}

func TestCancelSubscriptionPastDueRespondsCanceledImmediately(t *testing.T) {
	gin.SetMode(gin.TestMode)
	provider := &pastDueProvider{}
	service := app.NewSubscriptionService(provider, handlerTestCustomerStore{customer: port.Customer{UserID: "u1", ProviderSubscriptionID: "sub_pd"}}, handlerTestBus{})
	handler := NewHandler(Deps{Subscription: service, GetUserID: func(*gin.Context) (string, bool) { return "u1", true }})
	router := gin.New()
	Mount(handler, router.Group("/public"), router.Group("/api/v1"))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/stripe/subscription/cancel", strings.NewReader(`{}`)))
	if w.Code != 200 || provider.canceledNow != "sub_pd" {
		t.Fatalf("status=%d body=%s canceled=%q", w.Code, w.Body, provider.canceledNow)
	}
	var body struct {
		Data struct {
			Status      string `json:"status"`
			CancelType  string `json:"cancel_type"`
			EffectiveAt string `json:"effective_cancel_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.Status != "canceled" || body.Data.CancelType != "immediately" || body.Data.EffectiveAt == "" {
		t.Fatalf("response = %+v", body.Data)
	}
}
