package billing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/brizenchi/go-modules/modules/billing"
	"github.com/brizenchi/go-modules/modules/billing/adapter/repo"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	httpapi "github.com/brizenchi/go-modules/modules/billing/http"
	"github.com/brizenchi/go-modules/modules/billing/port"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type missingAccountLookup struct{}

func (missingAccountLookup) FindBillingAccount(_ context.Context, _ string) (port.Account, error) {
	return port.Account{}, gorm.ErrRecordNotFound
}

func (missingAccountLookup) FindUserIDByEmail(_ context.Context, _ string) (string, error) {
	return "", gorm.ErrRecordNotFound
}

func TestGetSubscriptionReturnsUnauthorizedWhenAccountRecordNotFound(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mod := billing.New(billing.Deps{
		Customers: repo.NewCustomerStore(nil, missingAccountLookup{}),
		GetUserID: func(*gin.Context) (string, bool) {
			return "deleted-user-id", true
		},
	})

	router := gin.New()
	httpapi.Mount(mod.Handler, router.Group("/public"), router.Group("/api/v1"))

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/stripe/subscription", nil))

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s, want 401", w.Code, w.Body.String())
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data any    `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal %q: %v", w.Body.String(), err)
	}
	if env.Code != http.StatusUnauthorized || env.Msg != domain.ErrAccountNotFound.Error() {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}
