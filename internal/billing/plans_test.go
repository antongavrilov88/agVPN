// Package billing tests for the plan catalogue helpers.
package billing

import "testing"

// TestFormatUSD covers the int64-cents → "$X.YZ" conversion the bot uses
// when rendering plan prices. Money is int64 minor units project-wide
// (AGENTS.md §5) — a regression here would surface in user-facing copy
// before it caused any accounting damage, so guard it with a sanity table.
func TestFormatUSD(t *testing.T) {
	cases := []struct {
		cents int64
		want  string
	}{
		{599, "$5.99"},
		{3999, "$39.99"},
		{100, "$1.00"},
		{0, "$0.00"},
		{1, "$0.01"},
		{12, "$0.12"},
	}
	for _, c := range cases {
		got := FormatUSD(c.cents)
		if got != c.want {
			t.Errorf("FormatUSD(%d): got %q, want %q", c.cents, got, c.want)
		}
	}
}

// TestPlanPriceCents asserts the catalogue covers every Plan* constant —
// adding a plan ID without a price would silently render as a blank label
// in the bot's plan keyboard.
func TestPlanPriceCents(t *testing.T) {
	for _, id := range []string{Plan1Month, Plan3Month, Plan6Month, Plan12Month} {
		price, ok := PlanPriceCents[id]
		if !ok {
			t.Errorf("PlanPriceCents missing entry for %q", id)
			continue
		}
		if price <= 0 {
			t.Errorf("PlanPriceCents[%q] = %d, want positive", id, price)
		}
	}
}
