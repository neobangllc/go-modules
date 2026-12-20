package domain

// PlanType identifies a subscription plan.
type PlanType string

const (
	PlanFree     PlanType = "free"
	PlanStarter  PlanType = "starter"
	PlanPro      PlanType = "pro"
	PlanPremium  PlanType = "premium"
	PlanLifetime PlanType = "lifetime"
)

func (p PlanType) Valid() bool {
	switch p {
	case PlanFree, PlanStarter, PlanPro, PlanPremium, PlanLifetime:
		return true
	}
	return false
}

// BillingInterval is the recurrence interval for a subscription.
type BillingInterval string

const (
	IntervalMonthly BillingInterval = "monthly"
	IntervalYearly  BillingInterval = "yearly"
)

func (i BillingInterval) Valid() bool {
	switch i {
	case IntervalMonthly, IntervalYearly:
		return true
	}
	return false
}

// ProductType distinguishes subscriptions from one-time purchases.
type ProductType string

const (
	ProductSubscription ProductType = "subscription"
	ProductCredits      ProductType = "credits"
	ProductLifetime     ProductType = "lifetime"
)

// SubscriptionStatus is the lifecycle state of a subscription.
type SubscriptionStatus string

const (
	StatusTrialing SubscriptionStatus = "trialing"
	StatusActive   SubscriptionStatus = "active"
	StatusPastDue  SubscriptionStatus = "past_due"
	// StatusCanceling is legacy. Snapshots now keep the provider's status
	// (trialing, active, ...) and express a pending cancellation only through
	// CancelAtPeriodEnd / CancelEffectiveAt. Rows written before that change
	// are rewritten by repo.MigrateSubscriptionStatus; readers should still
	// accept the value for data that has not been migrated yet.
	StatusCanceling  SubscriptionStatus = "canceling"
	StatusCanceled   SubscriptionStatus = "canceled"
	StatusIncomplete SubscriptionStatus = "incomplete"
	// StatusIncompleteExpired is terminal: Stripe can no longer recover or
	// activate the incomplete subscription.
	StatusIncompleteExpired SubscriptionStatus = "incomplete_expired"
	StatusPaymentFailed     SubscriptionStatus = "payment_failed"
)

// CancelMode controls when a cancellation takes effect.
type CancelMode string

const (
	CancelAtPeriodEnd CancelMode = "end_of_period"
	CancelIn3Days     CancelMode = "3days"
	// CancelImmediately is a result, never a request: Cancel ends an unpaid
	// (past_due / unpaid) subscription at once and voids its open invoices,
	// since there is no paid period left to keep.
	CancelImmediately CancelMode = "immediately"
)

func (m CancelMode) Valid() bool {
	switch m {
	case CancelAtPeriodEnd, CancelIn3Days:
		return true
	}
	return false
}

// SubscriptionChangeMode controls how a plan or interval switch applies.
type SubscriptionChangeMode string

const (
	ChangeModeImmediateProrated   SubscriptionChangeMode = "immediate_prorated"
	ChangeModeImmediateResetCycle SubscriptionChangeMode = "immediate_reset_cycle"
	ChangeModePeriodEnd           SubscriptionChangeMode = "period_end"
)

func (m SubscriptionChangeMode) Valid() bool {
	switch m {
	case ChangeModeImmediateProrated, ChangeModeImmediateResetCycle, ChangeModePeriodEnd:
		return true
	}
	return false
}
