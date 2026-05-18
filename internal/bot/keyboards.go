// Package bot: inline keyboard builders.
//
// All keyboard construction lives here — handlers never assemble a
// *telebot.ReplyMarkup inline. That rule (AGENTS.md §5 / Step 5 quality
// requirements) means every button text and every callback wiring is
// visible in one file, so renaming a button or adding a routing prefix is
// a single grep.
//
// Telebot v3 callback routing convention (re-stated for the next reader):
// each button is built via m.Data(text, unique, data...). The bot wires
// ONE handler per `unique` value via `b.Handle("\f<unique>", handler)`,
// which fires for every button sharing that unique. Inside the handler,
// c.Callback().Data carries the per-button payload. We use three uniques —
// "menu", "plan", "pay" — and one dispatcher per unique. Adding a new
// button under an existing prefix doesn't require a new handler.
package bot

import (
	"sort"

	telebot "gopkg.in/telebot.v3"

	"github.com/antongavrilov88/vpn-service/internal/billing"
)

// Callback unique prefixes — keep in sync with the bot's route registration
// in bot.go. The values are exposed as exported constants so the handler
// code can switch on them without re-typing literal strings.
const (
	CallbackUniqueMenu = "menu"
	CallbackUniquePlan = "plan"
	CallbackUniquePay  = "pay"
)

// Menu callback data values.
const (
	MenuStatus   = "status"
	MenuConfig   = "config"
	MenuReferral = "referral"
	MenuBuy      = "buy"
	MenuRedeem   = "redeem"
	MenuBack     = "back"
)

// Payment-method callback data values.
const (
	PayStripe = "stripe"
	PayCrypto = "crypto"
)

// plansOrdered returns plan IDs sorted by duration ascending. We sort by
// the duration map (a private helper exists for that) so the rendered
// keyboard tracks the catalogue without a second source of truth.
func plansOrdered() []string {
	ids := make([]string, 0, len(billing.PlanPriceCents))
	for id := range billing.PlanPriceCents {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		di, _ := billing.PlanDuration(ids[i])
		dj, _ := billing.PlanDuration(ids[j])
		return di < dj
	})
	return ids
}

// MainMenu is the post-/start landing keyboard.
func MainMenu() *telebot.ReplyMarkup {
	m := &telebot.ReplyMarkup{}
	btnStatus := m.Data("📊 Status", CallbackUniqueMenu, MenuStatus)
	btnConfig := m.Data("🔒 My VPN Config", CallbackUniqueMenu, MenuConfig)
	btnReferral := m.Data("🎁 Referral", CallbackUniqueMenu, MenuReferral)
	btnBuy := m.Data("💳 Buy Subscription", CallbackUniqueMenu, MenuBuy)
	btnRedeem := m.Data("🎟️ Redeem Promo Code", CallbackUniqueMenu, MenuRedeem)
	m.Inline(
		m.Row(btnStatus, btnConfig),
		m.Row(btnReferral, btnBuy),
		m.Row(btnRedeem),
	)
	return m
}

// BuyMenu offers a single Buy button and a Back link — used as a follow-up
// after status/no-sub messages.
func BuyMenu() *telebot.ReplyMarkup {
	m := &telebot.ReplyMarkup{}
	btnBuy := m.Data("💳 Buy Subscription", CallbackUniqueMenu, MenuBuy)
	btnBack := m.Data("⬅️ Back", CallbackUniqueMenu, MenuBack)
	m.Inline(m.Row(btnBuy), m.Row(btnBack))
	return m
}

// PlanKeyboard lists every plan in PlanPriceCents with a "duration — price"
// label. The handler dispatches on c.Callback().Data, which carries the
// plan ID, so adding a plan needs nothing here.
func PlanKeyboard() *telebot.ReplyMarkup {
	m := &telebot.ReplyMarkup{}
	rows := make([]telebot.Row, 0, len(billing.PlanPriceCents)+1)
	for _, id := range plansOrdered() {
		cents := billing.PlanPriceCents[id]
		label := id + " — " + billing.FormatUSD(cents)
		rows = append(rows, m.Row(m.Data(label, CallbackUniquePlan, id)))
	}
	rows = append(rows, m.Row(m.Data("⬅️ Back", CallbackUniqueMenu, MenuBack)))
	m.Inline(rows...)
	return m
}

// PaymentLinkKeyboard returns a single-row inline keyboard with a URL
// button. The URL button uses ReplyMarkup.URL (m.URL) — NOT m.Data — so
// Telegram opens the link in the user's browser instead of routing through
// our callback dispatcher (m.Data would never reach the browser at all).
//
// The button label varies by method so the user knows what to expect on
// the other end of the link.
func PaymentLinkKeyboard(method, url string) *telebot.ReplyMarkup {
	m := &telebot.ReplyMarkup{}
	label := "💳 Complete Payment"
	if method == PayCrypto {
		label = "₿ Pay with Crypto"
	}
	btn := m.URL(label, url)
	m.Inline(m.Row(btn))
	return m
}

// PayMethodKeyboard offers the two supported payment providers. The third
// row carries the back button so the user can escape a half-finished flow.
func PayMethodKeyboard() *telebot.ReplyMarkup {
	m := &telebot.ReplyMarkup{}
	btnStripe := m.Data("💳 Card (Stripe)", CallbackUniquePay, PayStripe)
	btnCrypto := m.Data("₿ Crypto (BTCPay)", CallbackUniquePay, PayCrypto)
	btnBack := m.Data("⬅️ Back", CallbackUniqueMenu, MenuBack)
	m.Inline(m.Row(btnStripe), m.Row(btnCrypto), m.Row(btnBack))
	return m
}
