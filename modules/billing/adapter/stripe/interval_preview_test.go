package stripe

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/brizenchi/go-modules/modules/billing/domain"
)

func TestMonthlyToYearlyPreviewUsesNewPeriodEndAndUnusedCredit(t *testing.T) {
	const renewal int64 = 1823817600
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/subscriptions/sub_1":
			fmt.Fprint(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","currency":"usd","current_period_end":1794873600,"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`)
		case "/v1/invoices/create_preview":
			if q := readForm(t, r); r.Method != http.MethodPost || q.Get("subscription_details[billing_cycle_anchor]") != "now" || q.Get("subscription_details[proration_behavior]") != "always_invoice" {
				t.Errorf("incorrect annual preview: %s %v", r.Method, q)
			}
			fmt.Fprintf(w, `{"amount_due":13200,"currency":"usd","next_payment_attempt":1792281600,"lines":{"has_more":false,"data":[{"amount":-700,"proration":true,"subscription_item":"si_1","price":{"id":"price_pro_m"}},{"amount":-100,"proration":false,"description":"unrelated adjustment"},{"amount":14000,"proration":false,"subscription_item":"si_1","price":{"id":%q},"period":{"end":%d}}]}}`, "price_pro_y", renewal)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"
	preview, err := p.PreviewSubscriptionChange(context.Background(), "cus_1", "sub_1", domain.SubscriptionPreviewInput{Plan: domain.PlanPro, Interval: domain.IntervalYearly, Mode: domain.ChangeModeImmediateResetCycle})
	if err != nil {
		t.Fatal(err)
	}
	if preview.NextBillingAt == nil || !preview.NextBillingAt.Equal(time.Unix(renewal, 0)) {
		t.Fatalf("annual renewal must use new period, got %+v", preview.NextBillingAt)
	}
	if preview.UnusedCreditAmount == nil || *preview.UnusedCreditAmount != 700 {
		t.Fatalf("unused credit: %+v", preview.UnusedCreditAmount)
	}
	if preview.AmountDueNow != 132 || !preview.ImmediateCharge {
		t.Fatalf("preview: %+v", preview)
	}
}

func TestMonthlyToYearlyUpdatesExistingSubscriptionAndWaitsForPayment(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint("pending=", pending), func(t *testing.T) {
			writes := 0
			p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/v1/subscriptions/sub_1" {
					t.Errorf("must update existing subscription: %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				if r.Method == http.MethodGet {
					fmt.Fprint(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","customer":"cus_1","status":"active","items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`)
					return
				}
				writes++
				form := readForm(t, r)
				if form.Get("billing_cycle_anchor") != "now" || form.Get("proration_behavior") != "always_invoice" || form.Get("payment_behavior") != "pending_if_incomplete" || form.Get("items[0][id]") != "si_1" || form.Get("items[0][price]") != "price_pro_y" {
					t.Errorf("unsafe annual switch: %v", form)
				}
				if pending {
					fmt.Fprint(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","customer":"cus_1","status":"active","pending_update":{"expires_at":1900000000},"latest_invoice":{"amount_due":13300,"currency":"usd"},"items":{"data":[{"id":"si_1","price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`)
				} else {
					fmt.Fprint(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","customer":"cus_1","status":"active","items":{"data":[{"id":"si_1","price":{"id":"price_pro_y","recurring":{"interval":"year"}}}]}}`)
				}
			})
			p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"
			snapshot, err := p.ChangeSubscription(context.Background(), "sub_1", domain.SubscriptionChangeInput{Plan: domain.PlanPro, Interval: domain.IntervalYearly, Mode: domain.ChangeModeImmediateResetCycle})
			if err != nil {
				t.Fatal(err)
			}
			if writes != 1 || (snapshot.PendingPayment != nil) != pending {
				t.Fatalf("payment outcome: %+v writes=%d", snapshot, writes)
			}
			want := domain.IntervalYearly
			if pending {
				want = domain.IntervalMonthly
			}
			if snapshot.Interval != want {
				t.Fatalf("interval %s, want %s", snapshot.Interval, want)
			}
		})
	}
}

func TestTrialPlanChangesPreserveTrial(t *testing.T) {
	// The original three-day trial is already partly used: switching must not
	// replace its remaining time with a fresh trial or end it immediately.
	trialEnd := time.Now().Add(36 * time.Hour).Unix()
	type selection struct {
		plan           domain.PlanType
		interval       domain.BillingInterval
		stripeInterval string
	}
	var selections []selection
	for _, plan := range []domain.PlanType{domain.PlanStarter, domain.PlanPro, domain.PlanPremium} {
		selections = append(selections, selection{plan, domain.IntervalMonthly, "month"}, selection{plan, domain.IntervalYearly, "year"})
	}
	for _, from := range selections {
		for _, to := range selections {
			for _, action := range []string{"preview", "change"} {
				t.Run(string(from.plan)+"/"+string(from.interval)+"/to/"+string(to.plan)+"/"+string(to.interval)+"/"+action, func(t *testing.T) {
					writes := 0
					var currentPrice, targetPrice string
					p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if r.URL.Path != "/v1/subscriptions/sub_trial" {
							t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						price, interval := currentPrice, from.stripeInterval
						if r.Method == http.MethodPost {
							writes++
							form := readForm(t, r)
							if form.Get("items[0][id]") != "si_trial" || form.Get("items[0][price]") != targetPrice {
								t.Errorf("must replace price on existing item: %v", form)
							}
							if form.Get("billing_cycle_anchor") != "" || form.Get("trial_end") != fmt.Sprint(trialEnd) || form.Get("trial_period_days") != "" {
								t.Errorf("must preserve original trial end without resetting cycle: %v", form)
							}
							if form.Get("proration_behavior") != "none" || form.Get("payment_behavior") != "" {
								t.Errorf("trial change must not request immediate or pending payment: %v", form)
							}
							price, interval = targetPrice, to.stripeInterval
						}
						fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_trial","customer":"cus_trial","status":"trialing","currency":"usd","trial_end":%d,"current_period_end":%d,"items":{"data":[{"id":"si_trial","price":{"id":%q,"recurring":{"interval":%q}}}]}}`, trialEnd, trialEnd, price, interval)
					})
					p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"
					currentPrice = p.cfg.PriceFor(from.plan, from.interval)
					targetPrice = p.cfg.PriceFor(to.plan, to.interval)
					if action == "preview" {
						preview, err := p.PreviewSubscriptionChange(t.Context(), "cus_trial", "sub_trial", domain.SubscriptionPreviewInput{
							Plan: to.plan, Interval: to.interval, Mode: domain.ChangeModeImmediateProrated,
						})
						if err != nil {
							t.Fatal(err)
						}
						if preview.AmountDueNow != 0 || preview.ImmediateCharge || preview.EffectiveAtPeriodEnd || writes != 0 {
							t.Fatalf("preview must be read-only with nothing due now: %+v writes=%d", preview, writes)
						}
						if preview.NextBillingAt == nil || preview.NextBillingAt.Unix() != trialEnd || preview.CurrentPeriodEnd == nil || preview.CurrentPeriodEnd.Unix() != trialEnd {
							t.Fatalf("first paid billing must remain at trial end: %+v", preview)
						}
						if preview.TargetPlan != to.plan || preview.TargetInterval != to.interval || preview.Mode != domain.ChangeModeImmediateProrated || preview.Currency != "usd" {
							t.Fatalf("incorrect preview selection: %+v", preview)
						}
						return
					}
					snapshot, err := p.ChangeSubscription(t.Context(), "sub_trial", domain.SubscriptionChangeInput{
						Plan: to.plan, Interval: to.interval, Mode: domain.ChangeModeImmediateProrated,
					})
					if err != nil {
						t.Fatal(err)
					}
					if writes != 1 || snapshot.ProviderSubscriptionID != "sub_trial" || snapshot.Status != domain.StatusTrialing || snapshot.Interval != to.interval || snapshot.Plan != to.plan || snapshot.PendingPayment != nil {
						t.Fatalf("must retain trial on existing subscription: %+v writes=%d", snapshot, writes)
					}
					if snapshot.PeriodEnd == nil || snapshot.PeriodEnd.Unix() != trialEnd {
						t.Fatalf("trial end changed: %+v", snapshot.PeriodEnd)
					}
				})
			}
		}
	}
}

func TestUpgradesResetCycleInPreviewAndChange(t *testing.T) {
	const (
		oldPeriodEnd   int64 = 1794873600
		newPeriodStart int64 = 1793577600
		newMonthlyEnd  int64 = 1796169600
		newYearlyEnd   int64 = 1825113600
	)
	cases := []struct {
		name           string
		fromPlan       domain.PlanType
		fromInterval   domain.BillingInterval
		fromStripeInt  string
		toPlan         domain.PlanType
		toInterval     domain.BillingInterval
		toStripeInt    string
		unusedCredit   int64
		newPriceCents  int64
		amountDueCents int64
		newPeriodEnd   int64
	}{
		{
			name:           "monthly_starter_to_pro",
			fromPlan:       domain.PlanStarter,
			fromInterval:   domain.IntervalMonthly,
			fromStripeInt:  "month",
			toPlan:         domain.PlanPro,
			toInterval:     domain.IntervalMonthly,
			toStripeInt:    "month",
			unusedCredit:   500,
			newPriceCents:  2900,
			amountDueCents: 2400,
			newPeriodEnd:   newMonthlyEnd,
		},
		{
			name:           "monthly_pro_to_premium",
			fromPlan:       domain.PlanPro,
			fromInterval:   domain.IntervalMonthly,
			fromStripeInt:  "month",
			toPlan:         domain.PlanPremium,
			toInterval:     domain.IntervalMonthly,
			toStripeInt:    "month",
			unusedCredit:   1450,
			newPriceCents:  7900,
			amountDueCents: 6450,
			newPeriodEnd:   newMonthlyEnd,
		},
		{
			name:           "yearly_starter_to_pro",
			fromPlan:       domain.PlanStarter,
			fromInterval:   domain.IntervalYearly,
			fromStripeInt:  "year",
			toPlan:         domain.PlanPro,
			toInterval:     domain.IntervalYearly,
			toStripeInt:    "year",
			unusedCredit:   6000,
			newPriceCents:  28800,
			amountDueCents: 22800,
			newPeriodEnd:   newYearlyEnd,
		},
		{
			name:           "yearly_pro_to_premium",
			fromPlan:       domain.PlanPro,
			fromInterval:   domain.IntervalYearly,
			fromStripeInt:  "year",
			toPlan:         domain.PlanPremium,
			toInterval:     domain.IntervalYearly,
			toStripeInt:    "year",
			unusedCredit:   14400,
			newPriceCents:  78000,
			amountDueCents: 63600,
			newPeriodEnd:   newYearlyEnd,
		},
		{
			name:           "cross_interval_monthly_starter_to_yearly_pro",
			fromPlan:       domain.PlanStarter,
			fromInterval:   domain.IntervalMonthly,
			fromStripeInt:  "month",
			toPlan:         domain.PlanPro,
			toInterval:     domain.IntervalYearly,
			toStripeInt:    "year",
			unusedCredit:   500,
			newPriceCents:  28800,
			amountDueCents: 28300,
			newPeriodEnd:   newYearlyEnd,
		},
		{
			name:           "cross_interval_yearly_starter_to_monthly_premium",
			fromPlan:       domain.PlanStarter,
			fromInterval:   domain.IntervalYearly,
			fromStripeInt:  "year",
			toPlan:         domain.PlanPremium,
			toInterval:     domain.IntervalMonthly,
			toStripeInt:    "month",
			unusedCredit:   2000,
			newPriceCents:  7900,
			amountDueCents: 5900,
			newPeriodEnd:   newMonthlyEnd,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/preview", func(t *testing.T) {
			var fromPrice, toPrice string
			p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/subscriptions/sub_1":
					fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","currency":"usd","status":"active","current_period_end":%d,"items":{"data":[{"id":"si_1","price":{"id":%q,"recurring":{"interval":%q}}}]}}`,
						oldPeriodEnd, fromPrice, tc.fromStripeInt)
				case "/v1/invoices/create_preview":
					q := readForm(t, r)
					if r.Method != http.MethodPost ||
						q.Get("subscription_details[billing_cycle_anchor]") != "now" ||
						q.Get("subscription_details[proration_behavior]") != "always_invoice" ||
						q.Get("subscription_details[items][0][id]") != "si_1" ||
						q.Get("subscription_details[items][0][price]") != toPrice {
						t.Errorf("incorrect reset-cycle preview query: %v", q)
					}
					fmt.Fprintf(w, `{"amount_due":%d,"currency":"usd","lines":{"has_more":false,"data":[{"amount":%d,"proration":true,"subscription_item":"si_1","price":{"id":%q}},{"amount":%d,"proration":false,"subscription_item":"si_1","price":{"id":%q},"period":{"start":%d,"end":%d}}]}}`,
						tc.amountDueCents, -tc.unusedCredit, fromPrice, tc.newPriceCents, toPrice, newPeriodStart, tc.newPeriodEnd)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"
			fromPrice = p.cfg.PriceFor(tc.fromPlan, tc.fromInterval)
			toPrice = p.cfg.PriceFor(tc.toPlan, tc.toInterval)

			preview, err := p.PreviewSubscriptionChange(t.Context(), "cus_1", "sub_1", domain.SubscriptionPreviewInput{
				Plan:     tc.toPlan,
				Interval: tc.toInterval,
				Mode:     domain.ChangeModeImmediateResetCycle,
			})
			if err != nil {
				t.Fatalf("PreviewSubscriptionChange: %v", err)
			}
			wantAmount := float64(tc.amountDueCents) / 100.0
			if preview.AmountDueNow != wantAmount || !preview.ImmediateCharge || preview.EffectiveAtPeriodEnd {
				t.Fatalf("unexpected amounts/flags: %+v, want amount=%v", preview, wantAmount)
			}
			if preview.UnusedCreditAmount == nil || *preview.UnusedCreditAmount != tc.unusedCredit {
				t.Fatalf("unused credit = %v, want %d", preview.UnusedCreditAmount, tc.unusedCredit)
			}
			if preview.Mode != domain.ChangeModeImmediateResetCycle || preview.TargetPlan != tc.toPlan || preview.TargetInterval != tc.toInterval {
				t.Fatalf("unexpected target/mode: %+v", preview)
			}
			if preview.CurrentPeriodEnd == nil || preview.CurrentPeriodEnd.Unix() != oldPeriodEnd {
				t.Fatalf("current_period_end = %v, want %d", preview.CurrentPeriodEnd, oldPeriodEnd)
			}
			if preview.NextBillingAt == nil || preview.NextBillingAt.Unix() != tc.newPeriodEnd {
				t.Fatalf("next_billing_at = %v, want %d", preview.NextBillingAt, tc.newPeriodEnd)
			}
			if preview.Message != "subscription will switch now and restart the billing cycle" {
				t.Fatalf("unexpected message: %q", preview.Message)
			}
		})

		for _, pending := range []bool{false, true} {
			outcome := "paid"
			if pending {
				outcome = "payment_incomplete"
			}
			t.Run(tc.name+"/change/"+outcome, func(t *testing.T) {
				var fromPrice, toPrice string
				writes := 0
				p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path != "/v1/subscriptions/sub_1" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if r.Method == http.MethodGet {
						fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","customer":"cus_1","status":"active","current_period_end":%d,"items":{"data":[{"id":"si_1","price":{"id":%q,"recurring":{"interval":%q}}}]}}`,
							oldPeriodEnd, fromPrice, tc.fromStripeInt)
						return
					}
					writes++
					form := readForm(t, r)
					if form.Get("billing_cycle_anchor") != "now" ||
						form.Get("proration_behavior") != "always_invoice" ||
						form.Get("payment_behavior") != "pending_if_incomplete" ||
						form.Get("items[0][id]") != "si_1" ||
						form.Get("items[0][price]") != toPrice {
						t.Errorf("unexpected upgrade update form: %v", form)
					}
					if pending {
						fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","customer":"cus_1","status":"active","current_period_end":%d,"pending_update":{"expires_at":1900000000},"latest_invoice":{"amount_due":%d,"currency":"usd","hosted_invoice_url":"https://invoice.stripe.test/i/1"},"items":{"data":[{"id":"si_1","price":{"id":%q,"recurring":{"interval":%q}}}]}}`,
							oldPeriodEnd, tc.amountDueCents, fromPrice, tc.fromStripeInt)
						return
					}
					fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","customer":"cus_1","status":"active","current_period_start":%d,"current_period_end":%d,"items":{"data":[{"id":"si_1","price":{"id":%q,"recurring":{"interval":%q}}}]}}`,
						newPeriodStart, tc.newPeriodEnd, toPrice, tc.toStripeInt)
				})
				p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"
				fromPrice = p.cfg.PriceFor(tc.fromPlan, tc.fromInterval)
				toPrice = p.cfg.PriceFor(tc.toPlan, tc.toInterval)

				snapshot, err := p.ChangeSubscription(t.Context(), "sub_1", domain.SubscriptionChangeInput{
					Plan:     tc.toPlan,
					Interval: tc.toInterval,
					Mode:     domain.ChangeModeImmediateResetCycle,
				})
				if err != nil {
					t.Fatalf("ChangeSubscription: %v", err)
				}
				if writes != 1 {
					t.Fatalf("writes = %d, want 1", writes)
				}
				if pending {
					if snapshot.Plan != tc.fromPlan || snapshot.Interval != tc.fromInterval {
						t.Fatalf("incomplete payment must retain original plan/interval, got %s/%s", snapshot.Plan, snapshot.Interval)
					}
					if snapshot.PeriodEnd == nil || snapshot.PeriodEnd.Unix() != oldPeriodEnd {
						t.Fatalf("incomplete payment must retain original period end, got %v", snapshot.PeriodEnd)
					}
					if snapshot.PendingPayment == nil || snapshot.PendingPayment.AmountDue != tc.amountDueCents || snapshot.PendingPayment.InvoiceURL == "" {
						t.Fatalf("expected pending payment details, got %+v", snapshot.PendingPayment)
					}
					return
				}
				if snapshot.Plan != tc.toPlan || snapshot.Interval != tc.toInterval || snapshot.PendingPayment != nil {
					t.Fatalf("paid upgrade must apply new plan without pending payment: %+v", snapshot)
				}
				if snapshot.PeriodStart == nil || snapshot.PeriodStart.Unix() != newPeriodStart || snapshot.PeriodEnd == nil || snapshot.PeriodEnd.Unix() != tc.newPeriodEnd {
					t.Fatalf("paid upgrade must return reset cycle bounds, got start=%v end=%v", snapshot.PeriodStart, snapshot.PeriodEnd)
				}
			})
		}
	}
}

func TestPreviewClampsNegativeOrZeroAmountDueWhenUnusedCreditExceedsNewInvoice(t *testing.T) {
	const (
		oldPeriodEnd int64 = 1823817600
		newPeriodEnd int64 = 1796169600
	)
	for _, rawAmountDue := range []int64{0, -2000} {
		t.Run(fmt.Sprintf("raw_amount_due=%d", rawAmountDue), func(t *testing.T) {
			p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/subscriptions/sub_1":
					fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","currency":"usd","status":"active","current_period_end":%d,"items":{"data":[{"id":"si_1","price":{"id":"price_pro_y","recurring":{"interval":"year"}}}]}}`, oldPeriodEnd)
				case "/v1/invoices/create_preview":
					if q := readForm(t, r); q.Get("subscription_details[billing_cycle_anchor]") != "now" || q.Get("subscription_details[proration_behavior]") != "always_invoice" {
						t.Errorf("unexpected preview form: %v", q)
					}
					fmt.Fprintf(w, `{"amount_due":%d,"currency":"usd","lines":{"has_more":false,"data":[{"amount":-9900,"proration":true,"subscription_item":"si_1","price":{"id":"price_pro_y"}},{"amount":7900,"proration":false,"subscription_item":"si_1","price":{"id":"price_premium_m"},"period":{"end":%d}}]}}`, rawAmountDue, newPeriodEnd)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"

			preview, err := p.PreviewSubscriptionChange(t.Context(), "cus_1", "sub_1", domain.SubscriptionPreviewInput{
				Plan:     domain.PlanPremium,
				Interval: domain.IntervalMonthly,
				Mode:     domain.ChangeModeImmediateResetCycle,
			})
			if err != nil {
				t.Fatalf("PreviewSubscriptionChange: %v", err)
			}
			if preview.AmountDueNow != 0 || preview.ImmediateCharge || preview.EffectiveAtPeriodEnd {
				t.Fatalf("excess credit must clamp amount_due_now to 0 without immediate charge: %+v", preview)
			}
			if preview.UnusedCreditAmount == nil || *preview.UnusedCreditAmount != 9900 {
				t.Fatalf("unused credit = %v, want 9900", preview.UnusedCreditAmount)
			}
			if preview.NextBillingAt == nil || preview.NextBillingAt.Unix() != newPeriodEnd {
				t.Fatalf("next_billing_at = %v, want %d", preview.NextBillingAt, newPeriodEnd)
			}
		})
	}
}

func TestPeriodEndPreviewSkipsUpcomingInvoice(t *testing.T) {
	const currentEnd int64 = 1794873600
	p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/subscriptions/sub_1" || r.Method != http.MethodGet {
			t.Errorf("period_end preview must not call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_1","currency":"usd","status":"active","current_period_end":%d,"items":{"data":[{"id":"si_1","price":{"id":"price_pro_y","recurring":{"interval":"year"}}}]}}`, currentEnd)
	})
	p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"

	for _, in := range []domain.SubscriptionPreviewInput{
		{Plan: domain.PlanStarter, Interval: domain.IntervalYearly, Mode: domain.ChangeModePeriodEnd},
		{Plan: domain.PlanPro, Interval: domain.IntervalMonthly, Mode: domain.ChangeModePeriodEnd},
	} {
		preview, err := p.PreviewSubscriptionChange(t.Context(), "cus_1", "sub_1", in)
		if err != nil {
			t.Fatalf("PreviewSubscriptionChange(%+v): %v", in, err)
		}
		if preview.AmountDueNow != 0 || preview.ImmediateCharge || !preview.EffectiveAtPeriodEnd || preview.Mode != domain.ChangeModePeriodEnd {
			t.Fatalf("unexpected period_end preview: %+v", preview)
		}
		if preview.NextBillingAt == nil || preview.NextBillingAt.Unix() != currentEnd {
			t.Fatalf("next_billing_at = %v, want %d", preview.NextBillingAt, currentEnd)
		}
	}
}

func TestTrialPlanChangesClockSkewAndMissingCurrentPeriod(t *testing.T) {
	t.Run("clock skew past trial_end still avoids billing_cycle_anchor and past trial_end", func(t *testing.T) {
		pastTrialEnd := time.Now().Add(-30 * time.Second).Unix()
		var writes int
		p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path != "/v1/subscriptions/sub_skew" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			price, interval := "price_starter_m", "month"
			if r.Method == http.MethodPost {
				writes++
				form := readForm(t, r)
				if form.Get("billing_cycle_anchor") != "" {
					t.Errorf("trialing change must never send billing_cycle_anchor: %v", form)
				}
				if form.Get("trial_end") != "" {
					t.Errorf("past trial_end must not be re-sent: %v", form)
				}
				if form.Get("proration_behavior") != "none" || form.Get("payment_behavior") != "" {
					t.Errorf("trialing change must keep proration_behavior=none and empty payment_behavior: %v", form)
				}
				price, interval = "price_pro_y", "year"
			}
			fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_skew","customer":"cus_skew","status":"trialing","currency":"usd","trial_end":%d,"current_period_end":%d,"items":{"data":[{"id":"si_skew","price":{"id":%q,"recurring":{"interval":%q}}}]}}`, pastTrialEnd, pastTrialEnd, price, interval)
		})
		p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"

		preview, err := p.PreviewSubscriptionChange(t.Context(), "cus_skew", "sub_skew", domain.SubscriptionPreviewInput{
			Plan: domain.PlanPro, Interval: domain.IntervalYearly, Mode: domain.ChangeModePeriodEnd,
		})
		if err != nil {
			t.Fatalf("PreviewSubscriptionChange: %v", err)
		}
		if preview.ImmediateCharge || preview.EffectiveAtPeriodEnd || preview.Mode != domain.ChangeModeImmediateProrated || writes != 0 {
			t.Fatalf("unexpected trial preview under clock skew: %+v writes=%d", preview, writes)
		}

		snap, err := p.ChangeSubscription(t.Context(), "sub_skew", domain.SubscriptionChangeInput{
			Plan: domain.PlanPro, Interval: domain.IntervalYearly, Mode: domain.ChangeModeImmediateResetCycle,
		})
		if err != nil {
			t.Fatalf("ChangeSubscription: %v", err)
		}
		if writes != 1 || snap.Plan != domain.PlanPro || snap.Interval != domain.IntervalYearly || snap.Status != domain.StatusTrialing {
			t.Fatalf("unexpected snapshot: %+v writes=%d", snap, writes)
		}
	})

	t.Run("missing current_period_end falls back to trial_start and trial_end", func(t *testing.T) {
		trialStart := time.Now().Add(-12 * time.Hour).Unix()
		trialEnd := time.Now().Add(60 * time.Hour).Unix()
		p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_no_period","customer":"cus_1","status":"trialing","currency":"","trial_start":%d,"trial_end":%d,"items":{"data":[{"id":"si_1","price":{"id":"price_starter_m","recurring":{"interval":"month"}}}]}}`, trialStart, trialEnd)
		})
		p.cfg.SubscriptionPrices[domain.PlanPro][domain.IntervalYearly] = "price_pro_y"

		snap, err := p.GetSubscription(t.Context(), "sub_no_period")
		if err != nil {
			t.Fatalf("GetSubscription: %v", err)
		}
		if snap.PeriodStart == nil || snap.PeriodStart.Unix() != trialStart || snap.PeriodEnd == nil || snap.PeriodEnd.Unix() != trialEnd {
			t.Fatalf("trial fallback periods missing: %+v", snap)
		}

		preview, err := p.PreviewSubscriptionChange(t.Context(), "cus_1", "sub_no_period", domain.SubscriptionPreviewInput{
			Plan: domain.PlanPro, Interval: domain.IntervalYearly, Mode: domain.ChangeModePeriodEnd,
		})
		if err != nil {
			t.Fatalf("PreviewSubscriptionChange: %v", err)
		}
		if preview.Currency != "usd" || preview.CurrentPeriodEnd == nil || preview.CurrentPeriodEnd.Unix() != trialEnd || preview.NextBillingAt == nil || preview.NextBillingAt.Unix() != trialEnd {
			t.Fatalf("preview missing trial fallback dates/currency: %+v", preview)
		}
		if preview.Mode != domain.ChangeModeImmediateProrated || preview.EffectiveAtPeriodEnd {
			t.Fatalf("trial preview must override period_end mode: %+v", preview)
		}
	})

	t.Run("released schedule does not block trialing plan change", func(t *testing.T) {
		trialEnd := time.Now().Add(48 * time.Hour).Unix()
		var updates int
		p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path != "/v1/subscriptions/sub_sched" {
				t.Errorf("unexpected path: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			price := "price_starter_m"
			if r.Method == http.MethodPost {
				updates++
				price = "price_pro_m"
			}
			fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_sched","customer":"cus_1","status":"trialing","currency":"usd","trial_end":%d,"current_period_end":%d,"schedule":{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_sched_1","status":"released"},"items":{"data":[{"id":"si_1","price":{"id":%q,"recurring":{"interval":"month"}}}]}}`, trialEnd, trialEnd, price)
		})

		snap, err := p.ChangeSubscription(t.Context(), "sub_sched", domain.SubscriptionChangeInput{
			Plan: domain.PlanPro, Interval: domain.IntervalMonthly, Mode: domain.ChangeModeImmediateProrated,
		})
		if err != nil {
			t.Fatalf("ChangeSubscription with released schedule: %v", err)
		}
		if updates != 1 || snap.Plan != domain.PlanPro || snap.ScheduledChange != nil {
			t.Fatalf("unexpected snapshot: %+v updates=%d", snap, updates)
		}
	})

	t.Run("direct ScheduleSubscriptionChange preserves trial_end on current phase", func(t *testing.T) {
		start := time.Now().Add(-24 * time.Hour).Unix()
		trialEnd := time.Now().Add(48 * time.Hour).Unix()
		var gotTrialEnd string
		p := stripeMock(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/subscriptions/sub_trial_sched":
				fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_trial_sched","customer":"cus_1","status":"trialing","trial_end":%d,"current_period_end":%d,"schedule":"sub_sched_1","items":{"data":[{"id":"si_1","quantity":1,"price":{"id":"price_pro_m","recurring":{"interval":"month"}}}]}}`, trialEnd, trialEnd)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/subscription_schedules/sub_sched_1":
				fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_sched_1","status":"active","subscription":"sub_trial_sched","current_phase":{"start_date":%d,"end_date":%d}}`, start, trialEnd)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/subscription_schedules/sub_sched_1":
				form := readForm(t, r)
				gotTrialEnd = form.Get("phases[0][trial_end]")
				fmt.Fprintf(w, `{"payment_settings":{"save_default_payment_method":"on_subscription"},"id":"sub_sched_1","status":"active","subscription":"sub_trial_sched","current_phase":{"start_date":%d,"end_date":%d}}`, start, trialEnd)
			default:
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		})

		if _, err := p.ScheduleSubscriptionChange(t.Context(), "sub_trial_sched", domain.SubscriptionChangeInput{
			Plan: domain.PlanStarter, Interval: domain.IntervalMonthly, Mode: domain.ChangeModePeriodEnd,
		}); err != nil {
			t.Fatalf("ScheduleSubscriptionChange: %v", err)
		}
		if gotTrialEnd != fmt.Sprint(trialEnd) {
			t.Fatalf("phases[0][trial_end] = %q, want %d", gotTrialEnd, trialEnd)
		}
	})
}
