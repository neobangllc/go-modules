package membership

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	authdomain "github.com/brizenchi/go-modules/modules/auth/domain"
	authhttp "github.com/brizenchi/go-modules/modules/auth/http"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/quickstart-template/internal/hostapi"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type fakeLive struct {
	snap  *domain.SubscriptionSnapshot
	calls int
}

func (f *fakeLive) GetSubscription(context.Context, string) (*domain.SubscriptionSnapshot, error) {
	f.calls++
	return f.snap, nil
}

func subscriptionTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&domain.BillingSubscription{}, &Override{}); err != nil {
		t.Fatal(err)
	}
	return db
}

// The subscription object of GET /account/membership, state by state, as
// lib/billing-state.ts (AccountSubscription) reads it.
func TestSubscriptionOf(t *testing.T) {
	db := subscriptionTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	trialEnd, periodEnd := now.Add(48*time.Hour), now.Add(20*24*time.Hour)
	expires := now.Add(20 * time.Hour)
	issued := now.Add(-time.Hour)
	raw, _ := json.Marshal(domain.SubscriptionSnapshot{PendingPayment: &domain.PendingPayment{ExpiresAt: &expires}})
	rows := []domain.BillingSubscription{
		{UserID: "trial", Provider: "stripe", ProviderSubscriptionID: "sub_t", Plan: "starter", BillingInterval: "monthly", Status: "trialing", PeriodEnd: &trialEnd, TrialEnd: &trialEnd},
		{UserID: "trial-canceled", Provider: "stripe", ProviderSubscriptionID: "sub_tc", Plan: "starter", BillingInterval: "monthly", Status: "trialing", CancelAtPeriodEnd: true, CancelEffectiveAt: &trialEnd, PeriodEnd: &trialEnd, TrialEnd: &trialEnd},
		{UserID: "paid", Provider: "stripe", ProviderSubscriptionID: "sub_p", Plan: "pro", BillingInterval: "yearly", Status: "active", PeriodEnd: &periodEnd},
		{UserID: "paid-canceled", Provider: "stripe", ProviderSubscriptionID: "sub_pc", Plan: "pro", BillingInterval: "monthly", Status: "active", CancelAtPeriodEnd: true, CancelEffectiveAt: &periodEnd, PeriodEnd: &periodEnd},
		{UserID: "overdue", Provider: "stripe", ProviderSubscriptionID: "sub_o", Plan: "starter", BillingInterval: "monthly", Status: "past_due", PeriodEnd: &periodEnd},
		{UserID: "pending", Provider: "stripe", ProviderSubscriptionID: "sub_pe", Plan: "starter", BillingInterval: "monthly", Status: "trialing", PeriodEnd: &trialEnd, TrialEnd: &trialEnd, RawSnapshotJSON: raw},
		{UserID: "ended", Provider: "stripe", ProviderSubscriptionID: "sub_e", Plan: "starter", Status: "canceled"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	live := &fakeLive{}
	cases := []struct {
		user, state, plan, entitled string
		actions                     []string
		snap                        *domain.SubscriptionSnapshot
	}{
		{"never", "free", "", "free", []string{ActionSubscribe}, nil},
		{"trial", "trialing", "starter", "starter", []string{ActionStartPaidNow, ActionChangePlan, ActionCancel}, nil},
		{"trial-canceled", "trial_canceled", "starter", "starter", []string{ActionResume, ActionStartPaidNow}, nil},
		{"paid", "active", "pro", "pro", []string{ActionChangePlan, ActionCancel, ActionManagePaymentMethod}, nil},
		{"paid-canceled", "active_canceled", "pro", "pro", []string{ActionResume, ActionManagePaymentMethod}, nil},
		{"overdue", "past_due", "starter", "free", []string{ActionUpdatePaymentAndPay, ActionCancelNow},
			&domain.SubscriptionSnapshot{OpenInvoice: &domain.OpenInvoice{HostedURL: "https://invoice.stripe.com/i/in_o", CreatedAt: &issued}}},
		{"pending", "trialing", "starter", "starter", []string{ActionCompletePayment, ActionCancel, ActionManagePaymentMethod},
			&domain.SubscriptionSnapshot{PendingPayment: &domain.PendingPayment{ExpiresAt: &expires, InvoiceURL: "https://invoice.stripe.com/i/in_p", AmountDue: 4900, Currency: "usd"}}},
		{"ended", "free", "", "free", []string{ActionSubscribe}, nil},
	}
	for _, tc := range cases {
		live.snap, live.calls = tc.snap, 0
		got, err := SubscriptionOf(ctx, db, live, tc.user, now)
		if err != nil {
			t.Fatal(err)
		}
		plan := ""
		if got.Plan != nil {
			plan = *got.Plan
		}
		if string(got.State) != tc.state || plan != tc.plan || got.EntitledPlan != tc.entitled || !slices.Equal(got.Actions, tc.actions) {
			t.Fatalf("%s: got %+v", tc.user, got)
		}
		if (tc.snap != nil) != (live.calls == 1) {
			t.Fatalf("%s: provider reads = %d", tc.user, live.calls)
		}
		switch tc.user {
		case "overdue":
			if got.PayURL == nil || got.OverdueSince == nil || !got.OverdueSince.Equal(issued) || got.AutoCancelAt == nil {
				t.Fatalf("overdue = %+v", got)
			}
		case "pending":
			if got.PendingPayment == nil || got.PendingPayment.Reason != PendingReasonEndTrial || got.PendingPayment.Amount != 4900 || got.PayURL == nil {
				t.Fatalf("pending = %+v", got)
			}
		case "ended":
			if !got.HasSubscribed {
				t.Fatal("ended subscription must say has_subscribed")
			}
		case "trial", "trial-canceled":
			if got.TrialEnd == nil || !got.TrialEnd.Equal(trialEnd) {
				t.Fatalf("%s trial end = %v", tc.user, got.TrialEnd)
			}
		}
	}
}

func TestMembershipRouteCarriesSubscription(t *testing.T) {
	db := subscriptionTestDB(t)
	end := time.Now().UTC().Add(48 * time.Hour)
	if err := db.Create(&domain.BillingSubscription{UserID: "u1", Provider: "stripe", Plan: "starter", BillingInterval: "monthly", Status: "trialing", PeriodEnd: &end, TrialEnd: &end}).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) { authhttp.SetIdentity(c, &authdomain.Identity{UserID: "u1"}) })
	Register(hostapi.Deps{DB: db}, hostapi.Groups{User: &r.RouterGroup})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/account/membership", nil))
	var env struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body := env.Data
	for _, key := range []string{"plan", "active", "reason", "subscription"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing %q in %s", key, w.Body)
		}
	}
	var sub map[string]json.RawMessage
	_ = json.Unmarshal(body["subscription"], &sub)
	for _, key := range []string{"state", "plan", "entitled_plan", "interval", "trial_end", "period_end", "overdue_since", "auto_cancel_at", "has_subscribed", "first_payment_failed", "pending_payment", "pay_url", "actions"} {
		if _, ok := sub[key]; !ok {
			t.Fatalf("subscription lacks %q: %s", key, body["subscription"])
		}
	}
}
