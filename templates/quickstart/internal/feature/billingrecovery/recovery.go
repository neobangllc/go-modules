// Package billingrecovery repairs missed deliveries and retries failed listeners.
package billingrecovery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/brizenchi/go-modules/modules/billing"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// State is both a cross-replica lease and a durable provider pagination cursor.
type State struct {
	ID             string `gorm:"primaryKey;size:64"`
	LeaseUntil     time.Time
	From           time.Time
	Until          time.Time
	Cursor         string
	RetryCursor    uint
	SnapshotCursor uint
}

func (State) TableName() string { return "billing_recovery_states" }

type feed interface {
	ListRecoveryEvents(context.Context, time.Time, time.Time, string) ([]string, bool, error)
}

func Run(ctx context.Context, db *gorm.DB, m *billing.Module) error {
	if db == nil || m == nil || !m.Provider.Enabled() {
		return nil
	}
	source, ok := m.Provider.(feed)
	if !ok {
		return nil
	}
	// Lease exceeds the bounded execution deadline; a crashed worker is recoverable.
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	now := time.Now().UTC()
	key := m.Provider.Name()
	seed := State{ID: key, LeaseUntil: now.Add(-time.Hour), From: now.Add(-24 * time.Hour)}
	if err := db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&seed).Error; err != nil {
		return err
	}
	lease := now.Add(2 * time.Minute)
	lock := db.WithContext(ctx).Model(&State{}).Where("id = ? AND lease_until < ?", key, now).Update("lease_until", lease)
	if lock.Error != nil {
		return lock.Error
	}
	if lock.RowsAffected == 0 {
		return nil
	}
	var state State
	if err := db.WithContext(ctx).Where("id = ?", key).Take(&state).Error; err != nil {
		return err
	}
	owned := func() *gorm.DB {
		return db.WithContext(ctx).Model(&State{}).Where("id = ? AND lease_until = ?", key, lease)
	}
	var failures []error
	// Cycle over pending rows; a permanently failing old event cannot starve new ones.
	var rows []domain.BillingEvent
	if err := db.WithContext(ctx).Where("provider = ? AND processed = ? AND id > ?", key, false, state.RetryCursor).Order("id ASC").Limit(20).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := m.Webhook.Replay(ctx, row.ProviderEventID); err != nil {
			failures = append(failures, fmt.Errorf("retry event %s: %w", row.ProviderEventID, err))
		}
		state.RetryCursor = row.ID
	}
	if len(rows) < 20 {
		state.RetryCursor = 0
	}
	if state.Until.IsZero() {
		state.Until = now.Add(-time.Minute)
	}
	// Refresh canonical dates/status with priority for incomplete active rows
	// and recently updated non-terminal subscriptions, skipping terminal rows.
	subscriptions, nextCursor, err := selectSubscriptionsForRefresh(ctx, db, key, state.SnapshotCursor, now)
	if err != nil {
		return err
	}
	for _, row := range subscriptions {
		observedAt := time.Now().UTC().Truncate(time.Second)
		snapshot, err := m.Provider.GetSubscription(ctx, row.ProviderSubscriptionID)
		if err == nil && snapshot != nil && m.Subscriptions != nil {
			_, err = m.Subscriptions.UpsertSnapshot(ctx, row.UserID, key, *snapshot, observedAt, "reconcile:"+row.ProviderSubscriptionID)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("refresh subscription %s: %w", row.ProviderSubscriptionID, err))
		}
	}
	state.SnapshotCursor = nextCursor
	if err := owned().Updates(map[string]any{"until": state.Until, "retry_cursor": state.RetryCursor, "snapshot_cursor": state.SnapshotCursor}).Error; err != nil {
		return err
	}
	ids, more, err := source.ListRecoveryEvents(ctx, state.From, state.Until, state.Cursor)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := m.Webhook.Replay(ctx, id); err != nil {
			var saved domain.BillingEvent
			if db.WithContext(ctx).Where("provider = ? AND stripe_event_id = ?", key, id).Take(&saved).Error != nil {
				return fmt.Errorf("recover event %s: %w", id, err)
			}
			failures = append(failures, fmt.Errorf("recover event %s: %w", id, err))
		}
		// Checkpoint each event so a deadline cannot repeatedly restart a busy page.
		if err := owned().Update("cursor", id).Error; err != nil {
			return err
		}
	}
	if more && len(ids) > 0 {
		state.Cursor = ids[len(ids)-1]
	} else {
		state.From = state.Until.Add(-time.Minute)
		state.Until = time.Time{}
		state.Cursor = ""
	}
	err = owned().Updates(map[string]any{"from": state.From, "until": state.Until, "cursor": state.Cursor, "retry_cursor": state.RetryCursor, "snapshot_cursor": state.SnapshotCursor, "lease_until": now}).Error
	return errors.Join(append(failures, err)...)
}

const (
	maxSubscriptionRefreshes   = 20
	maxRecentSubscriptionBatch = 10
	recentSubscriptionLookback = 15 * time.Minute
)

// selectSubscriptionsForRefresh builds a bounded refresh batch in priority order:
//  1. Active, trialing, or canceling subscriptions missing period_end.
//  2. Recently updated non-terminal subscriptions (capped so sweep rows are not starved).
//  3. Cursor sweep over remaining non-terminal subscriptions.
//
// Terminal subscriptions (canceled, incomplete_expired) are excluded so they
// never consume refresh capacity. Only the cursor sweep tier advances cursor.
func selectSubscriptionsForRefresh(ctx context.Context, db *gorm.DB, provider string, cursor uint, now time.Time) ([]domain.BillingSubscription, uint, error) {
	activeStatuses := []string{
		string(domain.StatusActive),
		string(domain.StatusTrialing),
		string(domain.StatusCanceling),
	}
	terminalStatuses := []string{
		string(domain.StatusCanceled),
		string(domain.StatusIncompleteExpired),
	}

	selected := make([]domain.BillingSubscription, 0, maxSubscriptionRefreshes)
	seen := make([]uint, 0, maxSubscriptionRefreshes)
	appendRows := func(rows []domain.BillingSubscription) {
		for _, r := range rows {
			selected = append(selected, r)
			seen = append(seen, r.ID)
		}
	}

	// Tier 1: broken active/trialing/canceling rows missing period_end.
	var missingPeriod []domain.BillingSubscription
	if err := db.WithContext(ctx).
		Where("provider = ? AND provider_subscription_id <> ? AND status IN ? AND period_end IS NULL",
			provider, "", activeStatuses).
		Order("updated_at DESC, id ASC").
		Limit(maxSubscriptionRefreshes).
		Find(&missingPeriod).Error; err != nil {
		return nil, cursor, err
	}
	appendRows(missingPeriod)

	// Tier 2: recently updated non-terminal subscriptions.
	if remaining := maxSubscriptionRefreshes - len(selected); remaining > 0 {
		recentLimit := remaining
		if recentLimit > maxRecentSubscriptionBatch {
			recentLimit = maxRecentSubscriptionBatch
		}
		q := db.WithContext(ctx).
			Where("provider = ? AND provider_subscription_id <> ? AND status NOT IN ? AND updated_at >= ?",
				provider, "", terminalStatuses, now.Add(-recentSubscriptionLookback))
		if len(seen) > 0 {
			q = q.Where("id NOT IN ?", seen)
		}
		var recent []domain.BillingSubscription
		if err := q.Order("updated_at DESC, id ASC").Limit(recentLimit).Find(&recent).Error; err != nil {
			return nil, cursor, err
		}
		appendRows(recent)
	}

	// Tier 3: cursor sweep over remaining non-terminal subscriptions.
	nextCursor := cursor
	if remaining := maxSubscriptionRefreshes - len(selected); remaining > 0 {
		q := db.WithContext(ctx).
			Where("provider = ? AND provider_subscription_id <> ? AND status NOT IN ? AND id > ?",
				provider, "", terminalStatuses, cursor)
		if len(seen) > 0 {
			q = q.Where("id NOT IN ?", seen)
		}
		var sweep []domain.BillingSubscription
		if err := q.Order("id ASC").Limit(remaining).Find(&sweep).Error; err != nil {
			return nil, cursor, err
		}
		appendRows(sweep)
		if len(sweep) < remaining {
			nextCursor = 0
		} else if len(sweep) > 0 {
			nextCursor = sweep[len(sweep)-1].ID
		}
	}

	return selected, nextCursor, nil
}
