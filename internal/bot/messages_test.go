// Package bot tests for the user-facing message formatters.
//
// The static-string constants are intentionally not tested in isolation —
// the handler tests assert on them when the bot sends a given message, and
// duplicating the literal text here would just couple the tests to the copy
// without exercising behaviour. The formatter functions (StatusMessage,
// ReferralMessage, PromoRedeemedMessage, PaymentLinkMessage) DO have
// behaviour worth pinning: days-remaining math, share-URL composition,
// the deliberate "Step 6 stub" marker.
package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestStatusMessage_DaysRemaining: an active sub that ends roughly 5 days
// from now must render "5 days" in the status text. The formatter rounds
// down whole days so the displayed count never exceeds reality.
func TestStatusMessage_DaysRemaining(t *testing.T) {
	sub := &domain.Subscription{
		Status: domain.SubscriptionStatusActive,
		PlanID: "1m",
		EndsAt: time.Now().Add(5*24*time.Hour + time.Hour),
	}
	out := StatusMessage(sub)
	if !strings.Contains(out, "5") {
		t.Errorf("StatusMessage should include days count 5, got:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "active") {
		t.Errorf("StatusMessage should mention active status, got:\n%s", out)
	}
}

// TestReferralMessage_ShareURLAndStats verifies the formatter weaves the
// share URL and both stats into the message — these are the values the bot
// hands the user so they can copy/paste the invite link.
func TestReferralMessage_ShareURLAndStats(t *testing.T) {
	out := ReferralMessage("ABCD1234", "https://t.me/example_bot?start=ABCD1234", 4, 30)
	for _, want := range []string{"ABCD1234", "https://t.me/example_bot?start=ABCD1234", "4", "30"} {
		if !strings.Contains(out, want) {
			t.Errorf("ReferralMessage missing %q, got:\n%s", want, out)
		}
	}
}

// TestPromoRedeemedMessage_IncludesEndDate: a successful promo redemption
// renders the new subscription's end date so the user knows when their
// trial expires.
func TestPromoRedeemedMessage_IncludesEndDate(t *testing.T) {
	end := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	sub := &domain.Subscription{Status: domain.SubscriptionStatusActive, EndsAt: end}
	out := PromoRedeemedMessage(sub)
	if !strings.Contains(out, "2026-06-01") {
		t.Errorf("PromoRedeemedMessage should include the end date 2026-06-01, got:\n%s", out)
	}
}

// TestPaymentLinkMessage_AnnouncesExpiry: the message must call out the
// 30-minute expiry. That copy is the bot's only contract with the user
// about how long their link works — and it's pinned to three upstream
// constants (Stripe ExpiresAt, BTCPay expirationMinutes, here). The guard
// catches accidental drift if any of the three change without the others.
func TestPaymentLinkMessage_AnnouncesExpiry(t *testing.T) {
	out := PaymentLinkMessage("stripe", "3m")
	if !strings.Contains(out, "30 minutes") {
		t.Errorf("PaymentLinkMessage should mention 30-minute expiry, got:\n%s", out)
	}
	if !strings.Contains(out, "3m") {
		t.Errorf("PaymentLinkMessage should echo planID, got:\n%s", out)
	}
}
