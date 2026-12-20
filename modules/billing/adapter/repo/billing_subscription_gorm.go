package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SubscriptionRepo persists the current billing snapshot for each
// (user, provider) pair.
type SubscriptionRepo struct {
	db *gorm.DB
}

func NewSubscriptionRepo(db *gorm.DB) *SubscriptionRepo {
	return &SubscriptionRepo{db: db}
}

func (r *SubscriptionRepo) UpsertSnapshot(ctx context.Context, userID, provider string, snapshot domain.SubscriptionSnapshot, occurredAt time.Time, providerEventID string) (bool, error) {
	userID = strings.TrimSpace(userID)
	provider = strings.TrimSpace(provider)
	if userID == "" {
		return false, fmt.Errorf("billing: user_id required")
	}
	if provider == "" {
		return false, fmt.Errorf("billing: provider required")
	}
	if occurredAt.IsZero() {
		return false, fmt.Errorf("billing: snapshot occurred_at required")
	}
	occurredAt = occurredAt.UTC()

	raw, err := json.Marshal(snapshot)
	if err != nil {
		return false, err
	}

	row := &domain.BillingSubscription{
		UserID:                 userID,
		Provider:               provider,
		ProviderCustomerID:     strings.TrimSpace(snapshot.ProviderCustomerID),
		ProviderSubscriptionID: strings.TrimSpace(snapshot.ProviderSubscriptionID),
		ProviderPriceID:        strings.TrimSpace(snapshot.ProviderPriceID),
		ProviderProductID:      strings.TrimSpace(snapshot.ProviderProductID),
		ProductType:            strings.TrimSpace(string(snapshot.ProductType)),
		Plan:                   strings.TrimSpace(string(snapshot.Plan)),
		BillingInterval:        strings.TrimSpace(string(snapshot.Interval)),
		Status:                 strings.TrimSpace(string(snapshot.Status)),
		CancelAtPeriodEnd:      snapshot.CancelAtPeriodEnd,
		PeriodStart:            snapshot.PeriodStart,
		PeriodEnd:              snapshot.PeriodEnd,
		TrialEnd:               snapshot.TrialEnd,
		CancelEffectiveAt:      snapshot.CancelEffectiveAt,
		SnapshotOccurredAt:     &occurredAt,
		SnapshotEventID:        strings.TrimSpace(providerEventID),
		RawSnapshotJSON:        raw,
	}

	terminalStatuses := []any{string(domain.StatusCanceled), string(domain.StatusIncompleteExpired)}
	sameSubSQL := `(COALESCE(billing_subscriptions.provider_subscription_id, '') <> '' AND COALESCE(billing_subscriptions.provider_subscription_id, '') = COALESCE(excluded.provider_subscription_id, ''))`
	freshSQL := `(
		(billing_subscriptions.plan <> ? OR excluded.plan = ?)
		AND (
			(excluded.plan = ? AND billing_subscriptions.plan <> ?)
			OR excluded.snapshot_occurred_at > COALESCE(billing_subscriptions.snapshot_occurred_at, billing_subscriptions.updated_at)
			OR (
				excluded.snapshot_occurred_at = COALESCE(billing_subscriptions.snapshot_occurred_at, billing_subscriptions.updated_at)
				AND (
					(
						COALESCE(billing_subscriptions.provider_subscription_id, '') = COALESCE(excluded.provider_subscription_id, '')
						AND (billing_subscriptions.status NOT IN (?, ?) OR excluded.status IN (?, ?))
					)
					OR (
						COALESCE(billing_subscriptions.provider_subscription_id, '') <> COALESCE(excluded.provider_subscription_id, '')
						AND (billing_subscriptions.status IN (?, ?) OR excluded.status NOT IN (?, ?))
					)
				)
			)
		)
	)`
	freshVars := []any{
		string(domain.PlanLifetime), string(domain.PlanLifetime),
		string(domain.PlanLifetime), string(domain.PlanLifetime),
		terminalStatuses[0], terminalStatuses[1], terminalStatuses[0], terminalStatuses[1],
		terminalStatuses[0], terminalStatuses[1], terminalStatuses[0], terminalStatuses[1],
	}
	gapFillSQL := `(
		billing_subscriptions.plan <> ?
		AND ` + sameSubSQL + `
		AND billing_subscriptions.period_end IS NULL
		AND excluded.period_end IS NOT NULL
	)`
	whereVars := append(append([]any{}, freshVars...), string(domain.PlanLifetime))

	freshOrKeep := func(col string) clause.Assignment {
		return clause.Assignment{
			Column: clause.Column{Name: col},
			Value: gorm.Expr(
				`CASE WHEN `+freshSQL+` THEN excluded.`+col+` ELSE billing_subscriptions.`+col+` END`,
				freshVars...,
			),
		}
	}
	freshPreserveBlankOnSameSub := func(col string) clause.Assignment {
		return clause.Assignment{
			Column: clause.Column{Name: col},
			Value: gorm.Expr(
				`CASE WHEN `+freshSQL+` THEN (CASE WHEN `+sameSubSQL+` AND excluded.`+col+` = '' THEN billing_subscriptions.`+col+` ELSE excluded.`+col+` END) WHEN billing_subscriptions.`+col+` = '' THEN excluded.`+col+` ELSE billing_subscriptions.`+col+` END`,
				freshVars...,
			),
		}
	}

	result := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "user_id"},
				{Name: "provider"},
			},
			DoUpdates: clause.Set{
				freshPreserveBlankOnSameSub("provider_customer_id"),
				freshOrKeep("provider_subscription_id"),
				freshPreserveBlankOnSameSub("provider_price_id"),
				freshPreserveBlankOnSameSub("provider_product_id"),
				freshPreserveBlankOnSameSub("product_type"),
				freshOrKeep("plan"),
				freshPreserveBlankOnSameSub("billing_interval"),
				freshOrKeep("status"),
				{
					Column: clause.Column{Name: "cancel_at_period_end"},
					Value: gorm.Expr(
						`CASE WHEN `+freshSQL+` THEN (CASE WHEN `+sameSubSQL+` AND excluded.period_end IS NULL AND billing_subscriptions.cancel_at_period_end THEN billing_subscriptions.cancel_at_period_end ELSE excluded.cancel_at_period_end END) ELSE billing_subscriptions.cancel_at_period_end END`,
						freshVars...,
					),
				},
				{
					Column: clause.Column{Name: "period_start"},
					Value: gorm.Expr(
						`CASE WHEN `+freshSQL+` THEN (CASE WHEN `+sameSubSQL+` THEN COALESCE(excluded.period_start, billing_subscriptions.period_start) ELSE excluded.period_start END) ELSE COALESCE(billing_subscriptions.period_start, excluded.period_start) END`,
						freshVars...,
					),
				},
				{
					Column: clause.Column{Name: "trial_end"},
					Value: gorm.Expr(
						`CASE WHEN `+freshSQL+` THEN (CASE WHEN `+sameSubSQL+` THEN COALESCE(excluded.trial_end, billing_subscriptions.trial_end) ELSE excluded.trial_end END) ELSE COALESCE(billing_subscriptions.trial_end, excluded.trial_end) END`,
						freshVars...,
					),
				},
				{
					Column: clause.Column{Name: "period_end"},
					Value: gorm.Expr(
						`CASE WHEN ` + sameSubSQL + ` THEN COALESCE(excluded.period_end, billing_subscriptions.period_end) ELSE excluded.period_end END`,
					),
				},
				{
					Column: clause.Column{Name: "cancel_effective_at"},
					Value: gorm.Expr(
						`CASE WHEN `+freshSQL+` THEN (CASE WHEN `+sameSubSQL+` AND excluded.period_end IS NULL THEN COALESCE(excluded.cancel_effective_at, billing_subscriptions.cancel_effective_at) ELSE excluded.cancel_effective_at END) WHEN billing_subscriptions.cancel_at_period_end AND billing_subscriptions.cancel_effective_at IS NULL THEN COALESCE(excluded.cancel_effective_at, excluded.period_end) ELSE billing_subscriptions.cancel_effective_at END`,
						freshVars...,
					),
				},
				freshOrKeep("snapshot_occurred_at"),
				freshOrKeep("snapshot_event_id"),
				freshOrKeep("raw_snapshot_json"),
				{
					Column: clause.Column{Name: "updated_at"},
					Value:  gorm.Expr("excluded.updated_at"),
				},
			},
			Where: clause.Where{Exprs: []clause.Expression{clause.Expr{
				SQL:  `(` + freshSQL + ` OR ` + gapFillSQL + `)`,
				Vars: whereVars,
			}}},
		}).
		Create(row)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}

func (r *SubscriptionRepo) FindByUser(ctx context.Context, userID string) (*domain.BillingSubscription, error) {
	var row domain.BillingSubscription
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", strings.TrimSpace(userID)).
		Order("updated_at DESC").
		Take(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *SubscriptionRepo) FindByProviderSubscriptionID(ctx context.Context, subscriptionID string) (*domain.BillingSubscription, error) {
	var row domain.BillingSubscription
	if err := r.db.WithContext(ctx).
		Where("provider_subscription_id = ?", strings.TrimSpace(subscriptionID)).
		Order("updated_at DESC").
		Take(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}
