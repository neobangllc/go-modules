package billingrecovery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing"
	"github.com/brizenchi/go-modules/modules/billing/adapter/repo"
	"github.com/brizenchi/go-modules/modules/billing/app"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/go-modules/modules/billing/port"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type provider struct {
	port.Provider
	calls     int
	cursor    string
	more      bool
	refreshed []string
	snapshots map[string]*domain.SubscriptionSnapshot
}

func (p *provider) Name() string  { return "stripe" }
func (p *provider) Enabled() bool { return true }
func (p *provider) ListRecoveryEvents(_ context.Context, _, _ time.Time, after string) ([]string, bool, error) {
	p.calls++
	p.cursor = after
	return []string{"evt_test"}, p.more, nil
}
func (p *provider) RetrieveEvent(_ context.Context, id string) (*port.WebhookParseResult, error) {
	return &port.WebhookParseResult{ProviderEventID: id, Type: "test", RawPayload: []byte(`{}`)}, nil
}
func (p *provider) GetSubscription(_ context.Context, subID string) (*domain.SubscriptionSnapshot, error) {
	p.refreshed = append(p.refreshed, subID)
	if snap, ok := p.snapshots[subID]; ok {
		return snap, nil
	}
	end := time.Now().UTC().Add(30 * 24 * time.Hour)
	return &domain.SubscriptionSnapshot{
		ProviderSubscriptionID: subID,
		Plan:                   domain.PlanPro,
		Interval:               domain.IntervalMonthly,
		Status:                 domain.StatusActive,
		PeriodEnd:              &end,
	}, nil
}

func TestRecoveryLeaseCursorAndIdempotentReplay(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&State{}, &domain.BillingEvent{}, &domain.BillingSubscription{}); err != nil {
		t.Fatal(err)
	}
	p := &provider{more: true}
	events := repo.NewBillingEventRepo(db)
	m := &billing.Module{Provider: p, Webhook: app.NewWebhookService(p, events, nil, nil, nil)}
	ctx := context.Background()
	if err := Run(ctx, db, m); err != nil {
		t.Fatal(err)
	}
	var state State
	if err := db.First(&state).Error; err != nil {
		t.Fatal(err)
	}
	if state.Cursor != "evt_test" || state.Until.IsZero() {
		t.Fatalf("pagination not saved: %+v", state)
	}
	if err := db.Model(&State{}).Where("id = ?", "stripe").Update("lease_until", time.Now().UTC().Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, db, m); err != nil {
		t.Fatal(err)
	}
	if p.calls != 1 {
		t.Fatal("another worker ignored lease")
	}
	if err := db.Model(&State{}).Where("id = ?", "stripe").Update("lease_until", time.Now().UTC().Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	p.more = false
	if err := Run(ctx, db, m); err != nil {
		t.Fatal(err)
	}
	if p.cursor != "evt_test" {
		t.Fatal("cursor lost")
	}
	var count int64
	db.Model(&domain.BillingEvent{}).Count(&count)
	if count != 1 {
		t.Fatalf("duplicate event rows: %d", count)
	}
	if err := db.First(&state).Error; err != nil {
		t.Fatal(err)
	}
	if state.Cursor != "" || !state.Until.IsZero() {
		t.Fatalf("window not completed: %+v", state)
	}
}

func TestRecoveryPrioritizesIncompleteAndRecentActiveOverCanceled(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&State{}, &domain.BillingEvent{}, &domain.BillingSubscription{}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	oldUpdated := now.Add(-2 * time.Hour)
	recentUpdated := now.Add(-2 * time.Minute)
	validEnd := now.Add(20 * 24 * time.Hour)

	// Seed 25 canceled subscriptions with lowest IDs; these must never consume refresh slots.
	for i := 1; i <= 25; i++ {
		row := domain.BillingSubscription{
			UserID:                 fmt.Sprintf("u-canceled-%02d", i),
			Provider:               "stripe",
			ProviderSubscriptionID: fmt.Sprintf("sub_canceled_%02d", i),
			Plan:                   string(domain.PlanPro),
			Status:                 string(domain.StatusCanceled),
			UpdatedAt:              recentUpdated,
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&row).UpdateColumn("updated_at", recentUpdated).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Seed 3 older healthy active subscriptions.
	for i := 1; i <= 3; i++ {
		row := domain.BillingSubscription{
			UserID:                 fmt.Sprintf("u-old-active-%02d", i),
			Provider:               "stripe",
			ProviderSubscriptionID: fmt.Sprintf("sub_old_active_%02d", i),
			Plan:                   string(domain.PlanPro),
			Status:                 string(domain.StatusActive),
			PeriodEnd:              &validEnd,
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&row).UpdateColumn("updated_at", oldUpdated).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Seed 2 recently updated active subscriptions with valid period_end.
	for i := 1; i <= 2; i++ {
		row := domain.BillingSubscription{
			UserID:                 fmt.Sprintf("u-recent-active-%02d", i),
			Provider:               "stripe",
			ProviderSubscriptionID: fmt.Sprintf("sub_recent_active_%02d", i),
			Plan:                   string(domain.PlanPro),
			Status:                 string(domain.StatusActive),
			PeriodEnd:              &validEnd,
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&row).UpdateColumn("updated_at", recentUpdated).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Seed 3 incomplete active/trialing/canceling subscriptions (missing period_end) with highest IDs.
	for _, tc := range []struct {
		userID string
		subID  string
		status domain.SubscriptionStatus
	}{
		{"u-missing-active", "sub_missing_active", domain.StatusActive},
		{"u-missing-trial", "sub_missing_trial", domain.StatusTrialing},
		{"u-missing-canceling", "sub_missing_canceling", domain.StatusCanceling},
	} {
		row := domain.BillingSubscription{
			UserID:                 tc.userID,
			Provider:               "stripe",
			ProviderSubscriptionID: tc.subID,
			Plan:                   string(domain.PlanPro),
			Status:                 string(tc.status),
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&row).UpdateColumn("updated_at", oldUpdated).Error; err != nil {
			t.Fatal(err)
		}
	}

	p := &provider{}
	events := repo.NewBillingEventRepo(db)
	subs := repo.NewSubscriptionRepo(db)
	m := &billing.Module{
		Provider:      p,
		Subscriptions: subs,
		Webhook:       app.NewWebhookService(p, events, subs, nil, nil),
	}

	if err := Run(context.Background(), db, m); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Total non-terminal subscriptions = 3 missing + 2 recent + 3 old = 8.
	if len(p.refreshed) != 8 {
		t.Fatalf("refreshed = %v (len=%d), want 8 non-terminal subscriptions", p.refreshed, len(p.refreshed))
	}
	for _, subID := range p.refreshed {
		if len(subID) >= len("sub_canceled_") && subID[:len("sub_canceled_")] == "sub_canceled_" {
			t.Fatalf("terminal canceled subscription was refreshed: %s", subID)
		}
	}

	// First 3 refreshes MUST be the missing-period_end rows.
	firstThree := map[string]bool{}
	for _, subID := range p.refreshed[:3] {
		firstThree[subID] = true
	}
	for _, want := range []string{"sub_missing_active", "sub_missing_trial", "sub_missing_canceling"} {
		if !firstThree[want] {
			t.Fatalf("missing-period_end subscription %s not prioritized in first 3: %v", want, p.refreshed)
		}
	}

	// Next 2 refreshes MUST be the recently updated active rows.
	nextTwo := map[string]bool{}
	for _, subID := range p.refreshed[3:5] {
		nextTwo[subID] = true
	}
	for _, want := range []string{"sub_recent_active_01", "sub_recent_active_02"} {
		if !nextTwo[want] {
			t.Fatalf("recently updated subscription %s not prioritized before older sweep rows: %v", want, p.refreshed)
		}
	}

	// Verify period_end was actually persisted for the repaired rows.
	for _, uid := range []string{"u-missing-active", "u-missing-trial", "u-missing-canceling"} {
		got, err := subs.FindByUser(context.Background(), uid)
		if err != nil {
			t.Fatalf("FindByUser(%s): %v", uid, err)
		}
		if got.PeriodEnd == nil {
			t.Fatalf("repaired subscription %s still missing period_end: %+v", uid, got)
		}
	}
}
