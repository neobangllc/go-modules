package repo

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	billingdomain "github.com/brizenchi/go-modules/modules/billing/domain"
)

func TestSubscriptionRepoStoresTrialEnd(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepo(db)
	trialEnd := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	if _, err := repo.UpsertSnapshot(ctx, "u-trial-end", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_trial_end",
		Plan:                   billingdomain.PlanStarter,
		Status:                 billingdomain.StatusTrialing,
		CancelAtPeriodEnd:      true,
		TrialEnd:               &trialEnd,
		PeriodEnd:              &trialEnd,
	}, time.Unix(100, 0), "evt_1"); err != nil {
		t.Fatalf("UpsertSnapshot: %v", err)
	}
	// A later snapshot of the same subscription without trial_end (for
	// example a partial fallback) keeps the stored one.
	if _, err := repo.UpsertSnapshot(ctx, "u-trial-end", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_trial_end",
		Plan:                   billingdomain.PlanStarter,
		Status:                 billingdomain.StatusTrialing,
		CancelAtPeriodEnd:      true,
	}, time.Unix(200, 0), "evt_2"); err != nil {
		t.Fatalf("UpsertSnapshot 2: %v", err)
	}
	got, err := repo.FindByUser(ctx, "u-trial-end")
	if err != nil {
		t.Fatalf("FindByUser: %v", err)
	}
	if got.Status != string(billingdomain.StatusTrialing) || !got.CancelAtPeriodEnd || got.TrialEnd == nil || !got.TrialEnd.Equal(trialEnd) {
		t.Fatalf("row = status %s cancel %v trial_end %v", got.Status, got.CancelAtPeriodEnd, got.TrialEnd)
	}
}

func TestMigrateSubscriptionStatusRewritesLegacyCanceling(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	future := now.Add(48 * time.Hour)
	past := now.Add(-48 * time.Hour)
	periodEnd := now.Add(20 * 24 * time.Hour)
	raw := func(trialEnd *time.Time) []byte {
		b, _ := json.Marshal(billingdomain.SubscriptionSnapshot{TrialEnd: trialEnd})
		return b
	}
	rows := []billingdomain.BillingSubscription{
		// canceled during the trial, trial not over yet
		{UserID: "u-trial", Provider: "stripe", ProviderSubscriptionID: "sub_a", Status: "canceling", CancelAtPeriodEnd: true, CancelEffectiveAt: &future, RawSnapshotJSON: raw(&future)},
		// canceled while paying (trial long over)
		{UserID: "u-paid", Provider: "stripe", ProviderSubscriptionID: "sub_b", Status: "canceling", CancelAtPeriodEnd: true, CancelEffectiveAt: &periodEnd, RawSnapshotJSON: raw(&past)},
		// canceled while paying, never had a trial
		{UserID: "u-notrial", Provider: "stripe", ProviderSubscriptionID: "sub_c", Status: "canceling", CancelAtPeriodEnd: true, CancelEffectiveAt: &periodEnd, RawSnapshotJSON: raw(nil)},
		// trialing row written before trial_end existed
		{UserID: "u-trialing", Provider: "stripe", ProviderSubscriptionID: "sub_d", Status: "trialing", RawSnapshotJSON: raw(&future)},
		// untouched
		{UserID: "u-pastdue", Provider: "stripe", ProviderSubscriptionID: "sub_e", Status: "past_due", RawSnapshotJSON: raw(&past)},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	changed, err := MigrateSubscriptionStatus(ctx, db)
	if err != nil {
		t.Fatalf("MigrateSubscriptionStatus: %v", err)
	}
	if changed != 4 {
		t.Fatalf("changed = %d, want 4", changed)
	}
	want := map[string]struct {
		status   string
		trialEnd *time.Time
	}{
		"u-trial":    {"trialing", &future},
		"u-paid":     {"active", &past},
		"u-notrial":  {"active", nil},
		"u-trialing": {"trialing", &future},
		"u-pastdue":  {"past_due", nil},
	}
	repo := NewSubscriptionRepo(db)
	for user, w := range want {
		got, err := repo.FindByUser(ctx, user)
		if err != nil {
			t.Fatalf("%s: %v", user, err)
		}
		if got.Status != w.status {
			t.Errorf("%s: status = %s, want %s", user, got.Status, w.status)
		}
		if (w.trialEnd == nil) != (got.TrialEnd == nil) || (w.trialEnd != nil && !got.TrialEnd.Equal(*w.trialEnd)) {
			t.Errorf("%s: trial_end = %v, want %v", user, got.TrialEnd, w.trialEnd)
		}
		if user != "u-trialing" && user != "u-pastdue" && !got.CancelAtPeriodEnd {
			t.Errorf("%s: lost cancel_at_period_end", user)
		}
	}

	again, err := MigrateSubscriptionStatus(ctx, db)
	if err != nil || again != 0 {
		t.Fatalf("second run changed %d rows (err %v), want 0", again, err)
	}
}
