// Package billing: subscription plan catalogue.
//
// Plan IDs are persisted on subscriptions.plan_id (text). Keeping the IDs as
// string constants and the durations in a map means SubscriptionService can
// validate a plan and convert it to a duration without inlining magic
// numbers. Adding a plan = one new const + one map entry; nothing else needs
// to change.
package billing

import (
	"fmt"
	"time"
)

// Plan IDs persisted on subscriptions.plan_id.
const (
	Plan1Month   = "1m"
	Plan3Month   = "3m"
	Plan6Month   = "6m"
	Plan12Month  = "12m"
)

// planDurations maps a plan ID to the period it grants. We use 30/90/180/365
// days rather than calendar months to keep billing arithmetic deterministic.
var planDurations = map[string]time.Duration{
	Plan1Month:  30 * 24 * time.Hour,
	Plan3Month:  90 * 24 * time.Hour,
	Plan6Month:  180 * 24 * time.Hour,
	Plan12Month: 365 * 24 * time.Hour,
}

// PlanDuration returns the duration of the named plan. An unknown plan ID is
// an error rather than a silent default so a typo at the caller surfaces at
// checkout time instead of granting an arbitrary period.
func PlanDuration(planID string) (time.Duration, error) {
	d, ok := planDurations[planID]
	if !ok {
		return 0, fmt.Errorf("billing: unknown plan %q", planID)
	}
	return d, nil
}

// PlanPriceCents maps a plan ID to its price in USD minor units. Money is
// int64 cents project-wide (AGENTS.md §5); storing prices here as cents
// keeps the bot, webhook handlers, and any future invoice rendering on the
// same arithmetic surface — no float, no rounding races.
var PlanPriceCents = map[string]int64{
	Plan1Month:  599,
	Plan3Month:  1499,
	Plan6Month:  2499,
	Plan12Month: 3999,
}

// FormatUSD renders an int64 cents value as "$X.YZ". Used by the bot to
// display plan prices. Negative inputs aren't expected in practice
// (catalogue values only) so we don't guard for them — the canonical
// rendering is a hot path for user-facing messages, not a sanitiser.
func FormatUSD(cents int64) string {
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}
