package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"gorm.io/gorm"
)

// AutoMigrateModels returns the standard billing persistence models.
func AutoMigrateModels() []any {
	return []any{
		&domain.BillingEvent{},
		&domain.BillingCustomer{},
		&domain.BillingSubscription{},
		&domain.BillingCheckoutReservation{},
	}
}

// AutoMigrate creates or updates the standard billing tables and rewrites
// subscription rows written by earlier versions (MigrateSubscriptionStatus).
func AutoMigrate(db *gorm.DB) error {
	if err := db.AutoMigrate(AutoMigrateModels()...); err != nil {
		return err
	}
	_, err := MigrateSubscriptionStatus(context.Background(), db)
	return err
}

// MigrateSubscriptionStatus brings billing_subscriptions rows written before
// v0.4 to the current shape. It is idempotent and safe to run repeatedly.
//
//   - trial_end (new column) is filled from the stored raw snapshot for
//     trialing and canceling rows (other rows read it from later snapshots).
//   - status "canceling" is replaced by the provider status it stood for:
//     "trialing" while the trial has not ended, otherwise "active". The
//     pending cancellation stays in cancel_at_period_end /
//     cancel_effective_at, which earlier versions already stored.
//
// It returns how many rows it changed.
func MigrateSubscriptionStatus(ctx context.Context, db *gorm.DB) (int, error) {
	type legacyRow struct {
		ID              uint
		Status          string
		TrialEnd        *time.Time
		RawSnapshotJSON []byte
	}
	var rows []legacyRow
	err := db.WithContext(ctx).Model(&domain.BillingSubscription{}).
		Select("id", "status", "trial_end", "raw_snapshot_json").
		Where("status = ? OR (status = ? AND trial_end IS NULL AND raw_snapshot_json IS NOT NULL)", string(domain.StatusCanceling), string(domain.StatusTrialing)).
		Order("id").
		Find(&rows).Error
	if err != nil {
		return 0, fmt.Errorf("billing: read subscriptions to migrate: %w", err)
	}
	now := time.Now().UTC()
	changed := 0
	for _, row := range rows {
		updates := map[string]any{}
		trialEnd := row.TrialEnd
		if trialEnd == nil && len(row.RawSnapshotJSON) > 0 {
			var raw struct{ TrialEnd *time.Time }
			if json.Unmarshal(row.RawSnapshotJSON, &raw) == nil && raw.TrialEnd != nil && !raw.TrialEnd.IsZero() {
				t := raw.TrialEnd.UTC()
				trialEnd = &t
				updates["trial_end"] = t
			}
		}
		if row.Status == string(domain.StatusCanceling) {
			status := domain.StatusActive
			if trialEnd != nil && trialEnd.After(now) {
				status = domain.StatusTrialing
			}
			updates["status"] = string(status)
		}
		if len(updates) == 0 {
			continue
		}
		// updated_at is left alone: this is a data repair, not a new snapshot.
		if err := db.WithContext(ctx).Model(&domain.BillingSubscription{}).
			Where("id = ?", row.ID).UpdateColumns(updates).Error; err != nil {
			return changed, fmt.Errorf("billing: migrate subscription %d: %w", row.ID, err)
		}
		changed++
	}
	return changed, nil
}
