package domain

import "errors"

var (
	ErrPendingSubscriptionChange    = errors.New("billing: a pending subscription change must be resolved first")
	ErrProviderDisabled             = errors.New("billing: payment provider is not enabled")
	ErrInvalidInput                 = errors.New("billing: invalid input")
	ErrPlanNotFound                 = errors.New("billing: plan not found")
	ErrPriceNotFound                = errors.New("billing: price not configured")
	ErrPriceConfiguration           = errors.New("billing: configured price cannot be used for this purchase")
	ErrInvalidPriceID               = errors.New("billing: invalid price id")
	ErrInvalidCancelMode            = errors.New("billing: invalid cancel mode")
	ErrAccountNotFound              = errors.New("billing: account not found")
	ErrNoBillingCustomer            = errors.New("billing: no billing customer")
	ErrNoActiveSubscription         = errors.New("billing: no active subscription")
	ErrNoSubscriptionToReactive     = errors.New("billing: no subscription to reactivate")
	ErrSubscriptionNotTrialing      = errors.New("billing: subscription is not in trial")
	ErrSubscriptionCheckoutConflict = errors.New("billing: an existing paid entitlement conflicts with a new subscription or lifetime checkout")
	ErrInvalidReturnURL             = errors.New("billing: return URL is not allowed")
	ErrSignatureInvalid             = errors.New("billing: webhook signature invalid")
	ErrEventAlreadyProcessed        = errors.New("billing: event already processed")
)
