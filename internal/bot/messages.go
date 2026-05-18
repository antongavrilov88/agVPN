// Package bot: user-facing copy.
//
// Every string the user sees lives here. Handlers must not embed message
// strings inline — that rule (see AGENTS.md §5) makes the bot's voice
// reviewable in one file and translatable when we want a second language.
//
// All text targets HTML parse mode. Any caller that needs to interpolate
// raw user-supplied text must run it through html.EscapeString before
// concatenation; the formatters in this file only handle internal data
// (UUIDs, plan IDs, timestamps, our own generated codes) and don't need to
// escape because none of their inputs are attacker-controlled.
package bot

import (
	"fmt"
	"strings"
	"time"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// ---------------------------------------------------------------------------
// Static messages.
//
// Each constant has a fixed audience and reason for existing; the comments
// describe what the user is doing when they see it, not what the string
// says (which is obvious from the literal).
// ---------------------------------------------------------------------------

const (
	// WelcomeMessage greets a brand-new user who arrived with no referral
	// payload on /start.
	WelcomeMessage = "👋 <b>Welcome to agVPN!</b>\n\n" +
		"You're all set up. Buy a plan, redeem a promo code, or invite friends to earn free days.\n\n" +
		"Pick an option below."

	// WelcomeBackMessage greets a returning user.
	WelcomeBackMessage = "👋 <b>Welcome back!</b>\n\nPick an option below."

	// WelcomeReferredMessage greets a brand-new user who arrived with a
	// valid referral code on /start.
	WelcomeReferredMessage = "👋 <b>Welcome to agVPN!</b>\n\n" +
		"Thanks for joining through a friend's link — your subscription will help them earn bonus days too.\n\n" +
		"Pick an option below to get started."

	// InvalidReferralWelcome is sent when the /start payload looked like a
	// referral code but didn't match any known code. We still create the
	// user (without the referral edge) and continue.
	InvalidReferralWelcome = "👋 <b>Welcome to agVPN!</b>\n\n" +
		"The invite link you used didn't match a known referral code, so we've signed you up without one. " +
		"That doesn't affect your access — pick an option below to continue."

	// GenericErrorMessage is the catch-all "something went wrong, try again"
	// users see when a handler reports an internal error.
	GenericErrorMessage = "⚠️ Something went wrong on our side. Please try again in a moment."

	// PanicMessage is sent by the RecoverPanic middleware. Distinguished
	// from GenericErrorMessage so that the operator can tell at a glance,
	// from a user report, whether the bot crashed or returned an error.
	PanicMessage = "⚠️ The bot hit an unexpected error. Our team has been notified. Please try again shortly."

	// RateLimitedMessage is shown when the per-chat rate limit trips.
	RateLimitedMessage = "🚦 Too many requests. Please slow down for a moment and try again."

	// SessionExpiredMessage covers the case where a callback for a multi-step
	// flow arrives after the 10-minute state TTL has elapsed.
	SessionExpiredMessage = "⌛ Your session expired. Please start again from the menu."

	// NoSubscriptionMessage is the /status response for a user with no
	// active subscription.
	NoSubscriptionMessage = "📊 <b>Status</b>\n\nYou don't have an active subscription yet."

	// NoConfigMessage is the /config response for a user without any
	// provisioned VPN accounts.
	NoConfigMessage = "🔒 No VPN configuration is provisioned yet. Buy a plan or redeem a promo code to get started."

	// EnterPromoCodePrompt asks the user to send a code in the next message.
	EnterPromoCodePrompt = "🎟️ Please send your promo code as a message."

	// ConfigInstructions explains what to do with the subscription URLs
	// the bot just sent. Sent after the URLs in /config so they're the most
	// recent thing on screen.
	ConfigInstructions = "📱 Open your VPN client (v2rayNG, Hiddify, etc.) and paste each subscription URL as a new profile. " +
		"They'll auto-update as your plan renews."

	// PromoNotFoundMessage is the error for an unknown promo code.
	PromoNotFoundMessage = "❌ That promo code isn't valid. Please double-check it and try again."

	// PromoExpiredMessage is the error for a code past its expiry.
	PromoExpiredMessage = "⌛ That promo code has expired."

	// PromoExhaustedMessage is the error for a code that has hit max_uses.
	PromoExhaustedMessage = "🚫 That promo code has already been fully redeemed."

	// PromoIsReferralTrackingMessage explains that referral codes (credit
	// days) are not redeemable as standalone subscriptions — they only
	// reward the referrer when the referee actually pays.
	PromoIsReferralTrackingMessage = "ℹ️ That code is a referral link, not a subscription code. " +
		"Share your own referral link to earn bonus days, or buy a plan to activate VPN access."
)

// ---------------------------------------------------------------------------
// Formatter functions.
// ---------------------------------------------------------------------------

// StatusMessage renders the user's active subscription as a status line
// with the plan ID and the remaining days. Days are floored — we never
// over-promise time.
func StatusMessage(sub *domain.Subscription) string {
	remaining := time.Until(sub.EndsAt)
	days := int(remaining.Hours() / 24)
	if days < 0 {
		days = 0
	}
	return fmt.Sprintf(
		"📊 <b>Status</b>\n\nStatus: <b>%s</b>\nPlan: <code>%s</code>\nExpires in: <b>%d day(s)</b>",
		sub.Status, sub.PlanID, days,
	)
}

// ReferralMessage renders the user's personal referral code, the share URL
// composed from it, and their current (referrals, days-granted) totals.
func ReferralMessage(code, shareURL string, referrals, daysGranted int) string {
	return fmt.Sprintf(
		"🎁 <b>Invite friends, earn free days</b>\n\n"+
			"Your referral code: <code>%s</code>\n"+
			"Share link: %s\n\n"+
			"Friends invited so far: <b>%d</b>\n"+
			"Bonus days earned: <b>%d</b>",
		code, shareURL, referrals, daysGranted,
	)
}

// PromoRedeemedMessage confirms a successful promo redemption. The date is
// rendered in YYYY-MM-DD so it's unambiguous across locales.
func PromoRedeemedMessage(sub *domain.Subscription) string {
	return fmt.Sprintf(
		"✅ Promo code redeemed!\n\nYour subscription is active until <b>%s</b>.",
		sub.EndsAt.UTC().Format("2006-01-02"),
	)
}

// PaymentLinkMessage renders the lead-in copy for a generated payment URL.
// Pairs with PaymentLinkKeyboard, which carries the actual clickable URL
// button — the URL itself never appears as plaintext (Telegram clients
// truncate long URLs and the user can't paste them anywhere useful).
//
// The 30-minute expiry text MUST stay in sync with two upstream values:
//   - billing.StripeService.CreateCheckoutSession's ExpiresAt (30 min)
//   - billing.BTCPayService.CreateInvoice's checkout.expirationMinutes (30)
// Drift between any of these three and we're lying to the user about how
// long their link works.
func PaymentLinkMessage(method, planID string) string {
	provider := ""
	switch method {
	case "stripe":
		provider = "card"
	case "crypto":
		provider = "crypto"
	default:
		provider = method
	}
	price := ""
	if cents, ok := billing.PlanPriceCents[planID]; ok {
		price = " (" + billing.FormatUSD(cents) + ")"
	}
	return strings.Join([]string{
		"💸 <b>Your payment link is ready</b>",
		"",
		fmt.Sprintf("Plan: <code>%s</code>%s", planID, price),
		fmt.Sprintf("Method: <code>%s</code>", provider),
		"",
		"Tap the button below to complete your payment.",
		"⏱️ The link expires in 30 minutes.",
	}, "\n")
}
