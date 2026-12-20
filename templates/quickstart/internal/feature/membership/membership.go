// Package membership owns this product's entitlement policy. Customize Evaluate
// and protect paid routes with Require; never authorize from browser state.
package membership

import (
	"context"
	"log/slog"
	"time"

	"github.com/brizenchi/go-modules/foundation/httpresp"
	authhttp "github.com/brizenchi/go-modules/modules/auth/http"
	"github.com/brizenchi/go-modules/modules/billing/domain"
	"github.com/brizenchi/quickstart-template/internal/hostapi"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type View struct {
	Plan       string     `json:"plan"`
	Source     string     `json:"source,omitempty"`
	Active     bool       `json:"active"`
	ValidUntil *time.Time `json:"valid_until,omitempty"`
	Reason     string     `json:"reason"`
}

// Evaluate defaults to no payment-failure grace period. A subscription set to
// cancel retains paid access until the earlier of the paid period end and
// explicit cancellation. Missing dates, unknown states and expired periods
// fail closed. The rule is StandingOf, which also gives the subscription
// state of GET /account/membership, so the two cannot disagree.
func Evaluate(row domain.BillingSubscription, now time.Time) View {
	v := View{Plan: "free", Reason: "membership_required"}
	st := StandingOf(&row, now)
	if st.Expired {
		v.Reason, v.ValidUntil = "membership_expired", st.Until
		return v
	}
	if !st.Entitled {
		return v
	}
	if st.Plan == string(domain.PlanLifetime) {
		return View{Plan: "lifetime", Active: true, Reason: "active"}
	}
	v.Plan, v.Active, v.Reason, v.ValidUntil = st.Plan, true, "active", st.Until
	return v
}

func Load(ctx context.Context, db *gorm.DB, uid string) (View, error) {
	states, err := LoadStates(ctx, db, []string{uid}, time.Now().UTC(), db != nil && db.WithContext(ctx).Migrator().HasTable(&domain.BillingSubscription{}))
	if err != nil {
		return View{}, err
	}
	return states[uid].Membership, nil
}

func read(c *gin.Context, db *gorm.DB) (View, bool) {
	id := authhttp.Authenticated(c)
	if id == nil || id.UserID == "" {
		httpresp.Unauthorized(c, "unauthorized")
		c.Abort()
		return View{}, false
	}
	v, err := Load(c.Request.Context(), db, id.UserID)
	if err != nil {
		slog.ErrorContext(c.Request.Context(), "membership lookup failed", "error", err)
		httpresp.InternalError(c, "membership unavailable")
		c.Abort()
		return View{}, false
	}
	return v, true
}

// Require enforces membership and minimum plan on each request. Lifetime grants
// the highest tier. Use after authentication: g.User.GET("/paid", Require(db,"pro"), handler).
func Require(db *gorm.DB, minimum string) gin.HandlerFunc {
	return func(c *gin.Context) {
		v, ok := read(c, db)
		if !ok {
			return
		}
		ranks := map[string]int{"starter": 1, "pro": 2, "premium": 3, "lifetime": 3}
		rank, known := ranks[minimum]
		if !known || !v.Active || ranks[v.Plan] < rank {
			httpresp.Custom(c, 403, 403, "membership required", gin.H{"reason": "membership_required"})
			c.Abort()
			return
		}
		c.Next()
	}
}

// membershipResponse is GET /account/membership: the membership plus the
// subscription object every billing page reads.
type membershipResponse struct {
	View
	Subscription Subscription `json:"subscription"`
}

func Register(deps hostapi.Deps, g hostapi.Groups) {
	if g.User == nil {
		return
	}
	// The billing provider is read only for a past-due subscription or a
	// pending payment (the payment page and amount), at most once per
	// subscription every 30 seconds.
	var live LiveReader
	if deps.Modules != nil && deps.Modules.Billing != nil && deps.Modules.Billing.Provider != nil {
		live = NewCachedLive(deps.Modules.Billing.Provider, 30*time.Second)
	}
	g.User.GET("/account/membership", func(c *gin.Context) {
		v, ok := read(c, deps.DB)
		if !ok {
			return
		}
		id := authhttp.Authenticated(c)
		sub, err := SubscriptionOf(c.Request.Context(), deps.DB, live, id.UserID, time.Now().UTC())
		if err != nil {
			slog.ErrorContext(c.Request.Context(), "subscription lookup failed", "error", err)
			httpresp.InternalError(c, "membership unavailable")
			return
		}
		httpresp.OK(c, membershipResponse{View: v, Subscription: sub})
	})
}
