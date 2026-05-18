// Package promotions: referral milestone rules.
//
// Milestones are cumulative: at N converted referrals, the referrer should
// have been granted Days total credit. ProcessMilestone diffs that target
// against the running sum of already-granted days and inserts only the
// delta, so the rules table stays the single source of truth and idempotency
// falls out automatically. Adding a new tier = one row here, no code change
// in the service.
//
// RecurringMonthlyDaysPerReferral is the monthly drip rate per active
// converted referral (10% of a 30-day plan, floored to whole days).
package promotions

// MilestoneRule is one cumulative reward tier for converted referrals.
type MilestoneRule struct {
	// Count is the converted-referral count at which the tier unlocks.
	Count int
	// Days is the cumulative total days the referrer should have received
	// once Count is reached.
	Days int
}

// MilestoneRules is the ordered list of reward tiers. Must be sorted by
// Count ascending — ProcessMilestone relies on the ordering to pick the
// highest unlocked tier.
var MilestoneRules = []MilestoneRule{
	{Count: 1, Days: 7},
	{Count: 3, Days: 30},
	{Count: 10, Days: 90},
}

// RecurringMonthlyDaysPerReferral is the credit-day grant per active
// converted referral, applied once per month by the recurring worker.
// 10% of a 30-day plan = 3 days.
const RecurringMonthlyDaysPerReferral = 3
