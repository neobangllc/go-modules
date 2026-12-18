package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	billingdomain "github.com/brizenchi/go-modules/modules/billing/domain"
	billingport "github.com/brizenchi/go-modules/modules/billing/port"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type accountLookupStub struct {
	byID    map[string]billingport.Account
	byEmail map[string]string
}

func newAccountLookupStub(accounts ...billingport.Account) *accountLookupStub {
	lookup := &accountLookupStub{
		byID:    make(map[string]billingport.Account, len(accounts)),
		byEmail: make(map[string]string, len(accounts)),
	}
	for _, account := range accounts {
		lookup.byID[account.UserID] = account
		lookup.byEmail[strings.ToLower(account.Email)] = account.UserID
	}
	return lookup
}

func (s *accountLookupStub) FindBillingAccount(_ context.Context, userID string) (billingport.Account, error) {
	account, ok := s.byID[strings.TrimSpace(userID)]
	if !ok {
		return billingport.Account{}, fmt.Errorf("account not found")
	}
	return account, nil
}

func (s *accountLookupStub) FindUserIDByEmail(_ context.Context, email string) (string, error) {
	userID, ok := s.byEmail[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return "", fmt.Errorf("account not found")
	}
	return userID, nil
}

func newBillingRepoTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := AutoMigrate(db); err != nil {
		t.Fatalf("migrate billing: %v", err)
	}
	return db
}

func TestCustomerStoreLoadCustomerWithoutBillingRows(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	lookup := newAccountLookupStub(billingport.Account{UserID: "u-reader", Email: "reader@example.com"})

	store := NewCustomerStore(db, lookup)
	got, err := store.LoadCustomer(ctx, "u-reader")
	if err != nil {
		t.Fatalf("LoadCustomer: %v", err)
	}
	if got.Email != "reader@example.com" {
		t.Fatalf("email = %q, want reader@example.com", got.Email)
	}
	if got.Plan != string(billingdomain.PlanFree) {
		t.Fatalf("plan = %q, want %q", got.Plan, billingdomain.PlanFree)
	}
	if got.ProviderCustomerID != "" || got.ProviderSubscriptionID != "" {
		t.Fatalf("expected empty provider ids, got %+v", got)
	}
}

func TestCustomerStoreSaveAndLoadCustomer(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	lookup := newAccountLookupStub(billingport.Account{UserID: "u-billing", Email: "billing@example.com"})

	store := NewCustomerStore(db, lookup)
	if err := store.SaveCustomerID(ctx, "u-billing", "stripe", "cus_123"); err != nil {
		t.Fatalf("SaveCustomerID: %v", err)
	}

	subscriptions := NewSubscriptionRepo(db)
	if _, err := subscriptions.UpsertSnapshot(ctx, "u-billing", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_123",
		ProviderSubscriptionID: "sub_123",
		Plan:                   billingdomain.PlanStarter,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(100, 0), "evt_customer_load"); err != nil {
		t.Fatalf("UpsertSnapshot: %v", err)
	}

	got, err := store.LoadCustomer(ctx, "u-billing")
	if err != nil {
		t.Fatalf("LoadCustomer: %v", err)
	}
	if got.ProviderCustomerID != "cus_123" {
		t.Fatalf("provider_customer_id = %q, want cus_123", got.ProviderCustomerID)
	}
	if got.ProviderSubscriptionID != "sub_123" {
		t.Fatalf("provider_subscription_id = %q, want sub_123", got.ProviderSubscriptionID)
	}
	if got.Plan != string(billingdomain.PlanStarter) {
		t.Fatalf("plan = %q, want %q", got.Plan, billingdomain.PlanStarter)
	}
	if got.SubscriptionStatus != billingdomain.StatusActive {
		t.Fatalf("subscription status = %q, want %q", got.SubscriptionStatus, billingdomain.StatusActive)
	}
}

func TestCustomerStoreCheckoutReservationSerializesPaidIntents(t *testing.T) {
	db := newBillingRepoTestDB(t)
	store := NewCustomerStore(db, nil)
	ctx := context.Background()
	now := time.Unix(100, 0).UTC()

	first, acquired, err := store.ReserveCheckout(ctx, "u-reserve", "stripe", "cus_reserve", "reservation-1", "intent-1", now, now.Add(time.Hour))
	if err != nil || !acquired {
		t.Fatalf("first reservation acquired=%t err=%v", acquired, err)
	}
	if first.ProviderCustomerID != "cus_reserve" {
		t.Fatalf("provider_customer_id=%q, want cus_reserve", first.ProviderCustomerID)
	}
	second, acquired, err := store.ReserveCheckout(ctx, "u-reserve", "stripe", "cus_reserve", "reservation-2", "intent-2", now.Add(time.Minute), now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("second reservation: %v", err)
	}
	if acquired || second.ReservationID != first.ReservationID || second.IntentKey != "intent-1" {
		t.Fatalf("competing intent acquired reservation: acquired=%t row=%+v", acquired, second)
	}

	checkout := billingdomain.CheckoutResult{SessionID: "cs_1", CheckoutURL: "https://checkout.test/cs_1"}
	if err := store.CompleteCheckoutReservation(ctx, "u-reserve", "stripe", "reservation-1", checkout); err != nil {
		t.Fatalf("complete reservation: %v", err)
	}
	existing, acquired, err := store.ReserveCheckout(ctx, "u-reserve", "stripe", "cus_reserve", "reservation-3", "intent-1", now.Add(2*time.Minute), now.Add(2*time.Hour))
	if err != nil || acquired {
		t.Fatalf("same active reservation acquired=%t err=%v", acquired, err)
	}
	if existing.SessionID != checkout.SessionID || existing.CheckoutURL != checkout.CheckoutURL {
		t.Fatalf("completed reservation = %+v", existing)
	}

	stillReserved, acquired, err := store.ReserveCheckout(ctx, "u-reserve", "stripe", "cus_reserve", "reservation-4", "intent-4", now.Add(2*time.Hour), now.Add(3*time.Hour))
	if err != nil || acquired {
		t.Fatalf("elapsed reservation acquired=%t err=%v", acquired, err)
	}
	if stillReserved.ReservationID != "reservation-1" {
		t.Fatalf("elapsed reservation was replaced without provider proof: %+v", stillReserved)
	}
	replaced, err := store.ReplaceCheckoutReservation(ctx, "u-reserve", "stripe", "cus_reserve", "reservation-1", "reservation-4", "intent-4", now.Add(3*time.Hour))
	if err != nil || !replaced {
		t.Fatalf("CAS replacement replaced=%t err=%v", replaced, err)
	}
	// A concurrent contender holding the same stale proof must lose after the
	// first CAS changes the reservation ID.
	replaced, err = store.ReplaceCheckoutReservation(ctx, "u-reserve", "stripe", "cus_reserve", "reservation-1", "reservation-5", "intent-5", now.Add(3*time.Hour))
	if err != nil || replaced {
		t.Fatalf("stale CAS replaced=%t err=%v", replaced, err)
	}
}

func TestCustomerStoreCheckoutReservationLinkAndConditionalRelease(t *testing.T) {
	db := newBillingRepoTestDB(t)
	store := NewCustomerStore(db, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, acquired, err := store.ReserveCheckout(ctx, "u-release", "stripe", "cus_release", "reservation-1", "intent-1", now, now.Add(time.Hour)); err != nil || !acquired {
		t.Fatalf("ReserveCheckout acquired=%t err=%v", acquired, err)
	}
	if err := store.CompleteCheckoutReservation(ctx, "u-release", "stripe", "reservation-1", billingdomain.CheckoutResult{SessionID: "cs_1", CheckoutURL: "https://checkout.test/cs_1"}); err != nil {
		t.Fatalf("CompleteCheckoutReservation: %v", err)
	}
	if err := store.LinkCheckoutSubscription(ctx, "stripe", "cs_1", "sub_1"); err != nil {
		t.Fatalf("LinkCheckoutSubscription: %v", err)
	}
	if released, err := store.ReleaseCheckoutReservation(ctx, "stripe", "cs_other"); err != nil || released {
		t.Fatalf("unrelated session released=%t err=%v", released, err)
	}
	if released, err := store.ReleaseCheckoutReservationBySubscription(ctx, "stripe", "sub_1"); err != nil || !released {
		t.Fatalf("subscription release released=%t err=%v", released, err)
	}
}

func TestCustomerStoreReleasesSessionlessReservationByReservationID(t *testing.T) {
	db := newBillingRepoTestDB(t)
	store := NewCustomerStore(db, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, acquired, err := store.ReserveCheckout(ctx, "u-sessionless", "stripe", "cus_sessionless", "reservation-sessionless", "intent-1", now, now.Add(time.Hour)); err != nil || !acquired {
		t.Fatalf("ReserveCheckout acquired=%t err=%v", acquired, err)
	}
	if released, err := store.ReleaseCheckoutReservationByReservationID(ctx, "stripe", "reservation-other"); err != nil || released {
		t.Fatalf("unrelated release=%t err=%v", released, err)
	}
	if released, err := store.ReleaseCheckoutReservationByReservationID(ctx, "stripe", "reservation-sessionless"); err != nil || !released {
		t.Fatalf("matching release=%t err=%v", released, err)
	}
}

func TestSubscriptionRepoPostgreSQLUpsertSnapshotQualifiesConflictColumns(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("GO_MODULES_BILLING_POSTGRES_TEST_DSN"))
	if dsn == "" {
		t.Skip("set GO_MODULES_BILLING_POSTGRES_TEST_DSN to run the PostgreSQL regression test")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	if err := AutoMigrate(db); err != nil {
		t.Fatalf("migrate billing: %v", err)
	}

	userID := "u-postgres-upsert-regression"
	t.Cleanup(func() {
		if err := db.Where("user_id = ? AND provider = ?", userID, "stripe").Delete(&billingdomain.BillingSubscription{}).Error; err != nil {
			t.Errorf("cleanup PostgreSQL snapshot: %v", err)
		}
	})

	repo := NewSubscriptionRepo(db)
	ctx := context.Background()
	firstAt := time.Unix(100, 0).UTC()
	secondAt := time.Unix(200, 0).UTC()

	if _, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_postgres_regression",
		ProviderSubscriptionID: "sub_postgres_regression",
		ProviderPriceID:        "price_pro",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusActive,
	}, firstAt, "evt_postgres_create"); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}

	if _, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_postgres_regression",
		ProviderSubscriptionID: "sub_postgres_regression",
		ProviderPriceID:        "price_premium",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPremium,
		Interval:               billingdomain.IntervalYearly,
		Status:                 billingdomain.StatusCanceling,
		CancelAtPeriodEnd:      true,
	}, secondAt, "evt_postgres_update"); err != nil {
		t.Fatalf("update snapshot: %v", err)
	}

	got, err := repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("find snapshot: %v", err)
	}
	if got.Plan != string(billingdomain.PlanPremium) ||
		got.BillingInterval != string(billingdomain.IntervalYearly) ||
		got.Status != string(billingdomain.StatusCanceling) ||
		got.SnapshotEventID != "evt_postgres_update" {
		t.Fatalf("snapshot = %+v, want updated PostgreSQL snapshot", got)
	}
}

func TestSubscriptionRepoUpsertSnapshot(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	userID := "u-snapshot"

	repo := NewSubscriptionRepo(db)
	start := time.Now().UTC()
	end := start.Add(30 * 24 * time.Hour)
	if _, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_1",
		ProviderPriceID:        "price_1",
		ProviderProductID:      "prod_1",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusActive,
		PeriodStart:            &start,
		PeriodEnd:              &end,
	}, time.Unix(100, 0), "evt_snapshot_create"); err != nil {
		t.Fatalf("UpsertSnapshot create: %v", err)
	}

	if _, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_1",
		ProviderPriceID:        "price_2",
		ProviderProductID:      "prod_2",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPremium,
		Interval:               billingdomain.IntervalYearly,
		Status:                 billingdomain.StatusCanceling,
		PeriodStart:            &start,
		PeriodEnd:              &end,
		CancelAtPeriodEnd:      true,
	}, time.Unix(200, 0), "evt_snapshot_update"); err != nil {
		t.Fatalf("UpsertSnapshot update: %v", err)
	}

	got, err := repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser: %v", err)
	}
	if got.ProviderPriceID != "price_2" {
		t.Fatalf("provider_price_id = %q, want price_2", got.ProviderPriceID)
	}
	if got.Plan != string(billingdomain.PlanPremium) {
		t.Fatalf("plan = %q, want %q", got.Plan, billingdomain.PlanPremium)
	}
	if got.BillingInterval != string(billingdomain.IntervalYearly) {
		t.Fatalf("billing_interval = %q, want %q", got.BillingInterval, billingdomain.IntervalYearly)
	}

	var count int64
	if err := db.Model(&billingdomain.BillingSubscription{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatalf("Count: %v", err)
	}
	if count != 1 {
		t.Fatalf("subscription row count = %d, want 1", count)
	}
}

func TestSubscriptionRepoRejectsOutOfOrderSnapshot(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepo(db)
	userID := "u-out-of-order"

	applied, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_new",
		Plan:                   billingdomain.PlanPro,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(200, 0), "evt_new")
	if err != nil || !applied {
		t.Fatalf("new snapshot applied=%t err=%v", applied, err)
	}
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_old",
		Plan:                   billingdomain.PlanStarter,
		Status:                 billingdomain.StatusCanceled,
	}, time.Unix(100, 0), "evt_old")
	if err != nil {
		t.Fatalf("old snapshot: %v", err)
	}
	if applied {
		t.Fatal("older snapshot should not be applied")
	}

	got, err := repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser: %v", err)
	}
	if got.ProviderSubscriptionID != "sub_new" || got.Status != string(billingdomain.StatusActive) || got.SnapshotEventID != "evt_new" {
		t.Fatalf("snapshot regressed: %+v", got)
	}
}

func TestSubscriptionRepoPreservesLifetimeEntitlement(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepo(db)
	userID := "u-lifetime-monotonic"

	applied, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID: "cus_lifetime",
		ProductType:        billingdomain.ProductSubscription,
		Plan:               billingdomain.PlanPro,
		Status:             billingdomain.StatusActive,
	}, time.Unix(200, 0), "evt_recurring")
	if err != nil || !applied {
		t.Fatalf("recurring snapshot applied=%t err=%v", applied, err)
	}
	// A lifetime payment is an irreversible entitlement and wins even if its
	// delivery is older than the recurring snapshot already observed.
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID: "cus_lifetime",
		ProductType:        billingdomain.ProductLifetime,
		Plan:               billingdomain.PlanLifetime,
		Status:             billingdomain.StatusActive,
	}, time.Unix(100, 0), "evt_lifetime")
	if err != nil || !applied {
		t.Fatalf("lifetime snapshot applied=%t err=%v", applied, err)
	}
	// Even a newer recurring webhook cannot downgrade lifetime access.
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_lifetime",
		ProviderSubscriptionID: "sub_late",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPremium,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(300, 0), "evt_late_recurring")
	if err != nil {
		t.Fatalf("late recurring snapshot: %v", err)
	}
	if applied {
		t.Fatal("recurring snapshot must not replace lifetime entitlement")
	}

	got, err := repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser: %v", err)
	}
	if got.Plan != string(billingdomain.PlanLifetime) || got.SnapshotEventID != "evt_lifetime" {
		t.Fatalf("lifetime entitlement was lost: %+v", got)
	}
}

func TestSubscriptionRepoEqualTimestampPrefersSafeState(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepo(db)
	at := time.Unix(200, 0)

	// A late cancellation for an old subscription must not erase a different
	// active subscription created during the same Stripe timestamp second.
	if applied, err := repo.UpsertSnapshot(ctx, "u-equal-new", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_new",
		Plan:                   billingdomain.PlanPro,
		Status:                 billingdomain.StatusActive,
	}, at, "evt_new_active"); err != nil || !applied {
		t.Fatalf("new active applied=%t err=%v", applied, err)
	}
	if applied, err := repo.UpsertSnapshot(ctx, "u-equal-new", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_old",
		Plan:                   billingdomain.PlanStarter,
		Status:                 billingdomain.StatusCanceled,
	}, at, "evt_old_canceled"); err != nil || applied {
		t.Fatalf("old cancellation applied=%t err=%v", applied, err)
	}

	// For the same subscription ID, cancellation is terminal and wins ties.
	if applied, err := repo.UpsertSnapshot(ctx, "u-equal-same", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_same",
		Plan:                   billingdomain.PlanPro,
		Status:                 billingdomain.StatusActive,
	}, at, "evt_same_active"); err != nil || !applied {
		t.Fatalf("same active applied=%t err=%v", applied, err)
	}
	if applied, err := repo.UpsertSnapshot(ctx, "u-equal-same", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_same",
		Plan:                   billingdomain.PlanPro,
		Status:                 billingdomain.StatusCanceled,
	}, at, "evt_same_canceled"); err != nil || !applied {
		t.Fatalf("same cancellation applied=%t err=%v", applied, err)
	}
}

func TestSubscriptionRepoIncompleteSnapshotDoesNotClearPeriodOrCancelFlags(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepo(db)
	userID := "u-preserve-period"

	pStart := time.Unix(1765000000, 0).UTC()
	pEnd := time.Unix(1767592000, 0).UTC()
	cancelAt := time.Unix(1767000000, 0).UTC()

	// Complete canceling snapshot arrives first at T-1.
	applied, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_1",
		ProviderPriceID:        "price_pro_m",
		ProviderProductID:      "prod_pro",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusCanceling,
		CancelAtPeriodEnd:      true,
		PeriodStart:            &pStart,
		PeriodEnd:              &pEnd,
		CancelEffectiveAt:      &cancelAt,
	}, time.Unix(200, 0), "evt_complete")
	if err != nil || !applied {
		t.Fatalf("complete upsert applied=%t err=%v", applied, err)
	}

	// Newer incomplete snapshot (missing period_start/period_end/cancel flags)
	// arrives at T for the SAME subscription: must not wipe dates or cancel state.
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_1",
		ProviderPriceID:        "price_pro_m",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(202, 0), "evt_checkout_incomplete")
	if err != nil || !applied {
		t.Fatalf("incomplete upsert applied=%t err=%v", applied, err)
	}
	got, err := repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser: %v", err)
	}
	if got.PeriodStart == nil || !got.PeriodStart.Equal(pStart) {
		t.Fatalf("period_start cleared: %v, want %v", got.PeriodStart, pStart)
	}
	if got.PeriodEnd == nil || !got.PeriodEnd.Equal(pEnd) {
		t.Fatalf("period_end cleared: %v, want %v", got.PeriodEnd, pEnd)
	}
	if !got.CancelAtPeriodEnd || got.CancelEffectiveAt == nil || !got.CancelEffectiveAt.Equal(cancelAt) {
		t.Fatalf("cancel flags cleared by incomplete snapshot: %+v", got)
	}
	if got.ProviderProductID != "prod_pro" {
		t.Fatalf("provider_product_id cleared: %q", got.ProviderProductID)
	}

	// Full reactivation snapshot (with period_end set) MUST clear cancel flags.
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_1",
		ProviderPriceID:        "price_pro_m",
		ProviderProductID:      "prod_pro",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusActive,
		CancelAtPeriodEnd:      false,
		PeriodStart:            &pStart,
		PeriodEnd:              &pEnd,
		CancelEffectiveAt:      nil,
	}, time.Unix(210, 0), "evt_reactivated")
	if err != nil || !applied {
		t.Fatalf("reactivation upsert applied=%t err=%v", applied, err)
	}
	got, err = repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser after reactivation: %v", err)
	}
	if got.CancelAtPeriodEnd || got.CancelEffectiveAt != nil {
		t.Fatalf("full reactivation did not clear cancel state: %+v", got)
	}

	// A brand new subscription ID MUST NOT inherit dates from the previous subscription.
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_1",
		ProviderSubscriptionID: "sub_2",
		ProviderPriceID:        "price_starter_m",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanStarter,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(300, 0), "evt_new_sub")
	if err != nil || !applied {
		t.Fatalf("new sub upsert applied=%t err=%v", applied, err)
	}
	got, err = repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser after new sub: %v", err)
	}
	if got.ProviderSubscriptionID != "sub_2" || got.PeriodStart != nil || got.PeriodEnd != nil {
		t.Fatalf("new subscription inherited old dates: %+v", got)
	}
}

func TestSubscriptionRepoStaleEventBackfillsMissingPeriodEndWithoutRegressingStatus(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	repo := NewSubscriptionRepo(db)
	userID := "u-gap-fill"

	pStart := time.Unix(1765000000, 0).UTC()
	pEnd := time.Unix(1767592000, 0).UTC()

	// Newer checkout fallback arrives first at T with status=active and PeriodEnd=nil.
	applied, err := repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_gap",
		ProviderSubscriptionID: "sub_gap",
		ProviderPriceID:        "price_pro_m",
		ProductType:            billingdomain.ProductSubscription,
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(203, 0), "evt_checkout_T")
	if err != nil || !applied {
		t.Fatalf("checkout upsert applied=%t err=%v", applied, err)
	}

	// Stale subscription.created arrives at T-3 with status=incomplete and period dates.
	applied, err = repo.UpsertSnapshot(ctx, userID, "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_gap",
		ProviderSubscriptionID: "sub_gap",
		ProviderPriceID:        "price_pro_m",
		ProviderProductID:      "prod_pro",
		Plan:                   billingdomain.PlanPro,
		Interval:               billingdomain.IntervalMonthly,
		Status:                 billingdomain.StatusIncomplete,
		PeriodStart:            &pStart,
		PeriodEnd:              &pEnd,
	}, time.Unix(200, 0), "evt_created_Tminus3")
	if err != nil || !applied {
		t.Fatalf("gap-fill upsert applied=%t err=%v", applied, err)
	}

	got, err := repo.FindByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindByUser: %v", err)
	}
	if got.Status != string(billingdomain.StatusActive) {
		t.Fatalf("status regressed to %q, want active", got.Status)
	}
	if got.SnapshotEventID != "evt_checkout_T" || got.SnapshotOccurredAt == nil || got.SnapshotOccurredAt.Unix() != 203 {
		t.Fatalf("version metadata regressed: event=%q at=%v", got.SnapshotEventID, got.SnapshotOccurredAt)
	}
	if got.PeriodStart == nil || !got.PeriodStart.Equal(pStart) || got.PeriodEnd == nil || !got.PeriodEnd.Equal(pEnd) {
		t.Fatalf("periods not backfilled: start=%v end=%v", got.PeriodStart, got.PeriodEnd)
	}
	if got.ProviderProductID != "prod_pro" {
		t.Fatalf("blank provider_product_id not backfilled: %q", got.ProviderProductID)
	}
}

type dryRunConnPool struct{}

func (dryRunConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) { return nil, nil }
func (dryRunConnPool) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, nil
}
func (dryRunConnPool) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, nil
}
func (dryRunConnPool) QueryRowContext(context.Context, string, ...any) *sql.Row { return nil }

func TestSubscriptionRepoUpsertSnapshotPostgreSQLSQLSyntax(t *testing.T) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 dryRunConnPool{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatalf("open dry-run postgres: %v", err)
	}
	end := time.Unix(1767592000, 0).UTC()
	var capturedSQL string
	if err := db.Callback().Create().After("gorm:create").Register("capture_sql", func(tx *gorm.DB) {
		capturedSQL = tx.Statement.SQL.String()
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	r := NewSubscriptionRepo(db)
	if _, err := r.UpsertSnapshot(context.Background(), "u-dry", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderSubscriptionID: "sub_dry",
		Plan:                   billingdomain.PlanPro,
		Status:                 billingdomain.StatusActive,
		PeriodEnd:              &end,
	}, time.Unix(200, 0), "evt_dry"); err != nil {
		t.Fatalf("dry-run postgres UpsertSnapshot error: %v", err)
	}
	for _, want := range []string{
		`ON CONFLICT`,
		`DO UPDATE SET`,
		`COALESCE(excluded.period_end, billing_subscriptions.period_end)`,
		`billing_subscriptions.period_end IS NULL`,
		`excluded.period_end IS NOT NULL`,
		`$1`,
	} {
		if !strings.Contains(capturedSQL, want) {
			t.Fatalf("generated PostgreSQL upsert SQL missing %q:\n%s", want, capturedSQL)
		}
	}
}

func TestUserResolverUsesBillingTablesThenEmailFallback(t *testing.T) {
	db := newBillingRepoTestDB(t)
	ctx := context.Background()
	lookup := newAccountLookupStub(billingport.Account{UserID: "u-resolve", Email: "resolve@example.com"})

	customers := NewCustomerStore(db, lookup)
	if err := customers.SaveCustomerID(ctx, "u-resolve", "stripe", "cus_resolve"); err != nil {
		t.Fatalf("SaveCustomerID: %v", err)
	}
	subs := NewSubscriptionRepo(db)
	if _, err := subs.UpsertSnapshot(ctx, "u-resolve", "stripe", billingdomain.SubscriptionSnapshot{
		ProviderCustomerID:     "cus_resolve",
		ProviderSubscriptionID: "sub_resolve",
		Plan:                   billingdomain.PlanStarter,
		Status:                 billingdomain.StatusActive,
	}, time.Unix(100, 0), "evt_resolve"); err != nil {
		t.Fatalf("UpsertSnapshot: %v", err)
	}

	resolver := NewUserResolver(db, lookup)

	userID, err := resolver.Resolve(ctx, billingport.UserHint{ProviderCustomerID: "cus_resolve"})
	if err != nil {
		t.Fatalf("Resolve by customer: %v", err)
	}
	if userID != "u-resolve" {
		t.Fatalf("customer user_id = %q, want u-resolve", userID)
	}

	userID, err = resolver.Resolve(ctx, billingport.UserHint{ProviderSubscriptionID: "sub_resolve"})
	if err != nil {
		t.Fatalf("Resolve by subscription: %v", err)
	}
	if userID != "u-resolve" {
		t.Fatalf("subscription user_id = %q, want u-resolve", userID)
	}

	userID, err = resolver.Resolve(ctx, billingport.UserHint{Email: "resolve@example.com"})
	if err != nil {
		t.Fatalf("Resolve by email: %v", err)
	}
	if userID != "u-resolve" {
		t.Fatalf("email user_id = %q, want u-resolve", userID)
	}
}

type accountLookupErrStub struct {
	findAccountErr error
	findEmailErr   error
}

func (s accountLookupErrStub) FindBillingAccount(_ context.Context, _ string) (billingport.Account, error) {
	return billingport.Account{}, s.findAccountErr
}

func (s accountLookupErrStub) FindUserIDByEmail(_ context.Context, _ string) (string, error) {
	return "", s.findEmailErr
}

func TestCustomerStoreLoadCustomerMapsAccountNotFound(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		err  error
	}{
		{name: "gorm record not found", err: gorm.ErrRecordNotFound},
		{name: "wrapped gorm record not found", err: fmt.Errorf("load host user: %w", gorm.ErrRecordNotFound)},
		{name: "sql no rows", err: sql.ErrNoRows},
		{name: "wrapped sql no rows", err: fmt.Errorf("select user: %w", sql.ErrNoRows)},
		{name: "domain account not found", err: billingdomain.ErrAccountNotFound},
		{name: "wrapped domain account not found", err: fmt.Errorf("private lookup context: %w", billingdomain.ErrAccountNotFound)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewCustomerStore(nil, accountLookupErrStub{findAccountErr: tc.err})
			_, err := store.LoadCustomer(ctx, "u-missing")
			if !errors.Is(err, billingdomain.ErrAccountNotFound) {
				t.Fatalf("LoadCustomer err = %v, want %v", err, billingdomain.ErrAccountNotFound)
			}
			if err.Error() != billingdomain.ErrAccountNotFound.Error() {
				t.Fatalf("LoadCustomer err text = %q, want %q", err.Error(), billingdomain.ErrAccountNotFound.Error())
			}
		})
	}

	dbErr := errors.New("db connection refused")
	store := NewCustomerStore(nil, accountLookupErrStub{findAccountErr: dbErr})
	_, err := store.LoadCustomer(ctx, "u-missing")
	if !errors.Is(err, dbErr) {
		t.Fatalf("LoadCustomer unexpected err = %v, want %v", err, dbErr)
	}
	if errors.Is(err, billingdomain.ErrAccountNotFound) {
		t.Fatalf("unexpected error must not map to ErrAccountNotFound: %v", err)
	}
}

func TestUserResolverResolveMapsAccountNotFound(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "gorm record not found", err: gorm.ErrRecordNotFound},
		{name: "wrapped gorm record not found", err: fmt.Errorf("find user by email: %w", gorm.ErrRecordNotFound)},
		{name: "sql no rows", err: sql.ErrNoRows},
		{name: "domain account not found", err: billingdomain.ErrAccountNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := NewUserResolver(nil, accountLookupErrStub{findEmailErr: tc.err})
			_, err := resolver.Resolve(ctx, billingport.UserHint{Email: "missing@example.com"})
			if !errors.Is(err, billingdomain.ErrAccountNotFound) {
				t.Fatalf("Resolve err = %v, want %v", err, billingdomain.ErrAccountNotFound)
			}
		})
	}

	t.Run("nil accounts with email hint", func(t *testing.T) {
		resolver := NewUserResolver(nil, nil)
		_, err := resolver.Resolve(ctx, billingport.UserHint{Email: "missing@example.com"})
		if !errors.Is(err, billingdomain.ErrAccountNotFound) {
			t.Fatalf("Resolve err = %v, want %v", err, billingdomain.ErrAccountNotFound)
		}
	})

	t.Run("empty hint", func(t *testing.T) {
		resolver := NewUserResolver(nil, nil)
		_, err := resolver.Resolve(ctx, billingport.UserHint{})
		if !errors.Is(err, billingdomain.ErrAccountNotFound) {
			t.Fatalf("Resolve err = %v, want %v", err, billingdomain.ErrAccountNotFound)
		}
	})

	t.Run("unexpected lookup error preserved", func(t *testing.T) {
		dbErr := errors.New("db timeout")
		resolver := NewUserResolver(nil, accountLookupErrStub{findEmailErr: dbErr})
		_, err := resolver.Resolve(ctx, billingport.UserHint{Email: "missing@example.com"})
		if !errors.Is(err, dbErr) || errors.Is(err, billingdomain.ErrAccountNotFound) {
			t.Fatalf("Resolve err = %v, want %v", err, dbErr)
		}
	})
}
