// Package bot: telegram update handlers.
//
// Each method on *Handlers maps one-to-one to a /command, callback prefix,
// or the generic OnText catch-all. The shape is deliberately flat — no
// inheritance, no inline-construction of keyboards, no inline string
// literals. Every user-facing string lives in messages.go; every
// *telebot.ReplyMarkup lives in keyboards.go. The dispatcher in bot.go
// owns route-to-method registration.
//
// `/start` is intentionally the only handler that DOES NOT receive the
// AutoRegister middleware: it has to bind a referral code on first
// contact, which requires owning the RegisterOrGet call itself rather
// than reading a pre-registered user off the context. Every other
// handler reads c.Get(ctxKeyUser) and trusts that AutoRegister populated
// it. See AGENTS.md / Step 5 for the rationale.
package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rs/zerolog"
	telebot "gopkg.in/telebot.v3"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/identity"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

// Handlers is the bag of services every handler needs. Constructed once at
// startup in cmd/bot/main.go.
type Handlers struct {
	userSvc         *identity.UserService
	subSvc          *billing.SubscriptionService
	promoSvc        *promotions.PromoService
	referralSvc     *promotions.ReferralService
	provisioningSvc *transport.ProvisioningService
	stripeSvc       *billing.StripeService
	btcpaySvc       *billing.BTCPayService
	stateStore      *StateStore
	logger          zerolog.Logger
}

// NewHandlers wires Handlers. All services are concrete on purpose — the
// bot is the top of the dependency graph; injecting interfaces here would
// not buy testability we don't already have (services + repo mocks).
func NewHandlers(
	userSvc *identity.UserService,
	subSvc *billing.SubscriptionService,
	promoSvc *promotions.PromoService,
	referralSvc *promotions.ReferralService,
	provisioningSvc *transport.ProvisioningService,
	stripeSvc *billing.StripeService,
	btcpaySvc *billing.BTCPayService,
	stateStore *StateStore,
	logger zerolog.Logger,
) *Handlers {
	return &Handlers{
		userSvc:         userSvc,
		subSvc:          subSvc,
		promoSvc:        promoSvc,
		referralSvc:     referralSvc,
		provisioningSvc: provisioningSvc,
		stripeSvc:       stripeSvc,
		btcpaySvc:       btcpaySvc,
		stateStore:      stateStore,
		logger:          logger.With().Str("component", "bot.handlers").Logger(),
	}
}

// htmlOpts is the standard option set for every Send — HTML parse mode is
// project-wide (AGENTS.md / Step 5 quality requirements).
var htmlOpts = telebot.ModeHTML

// chatIDFromCtx returns the chat ID used as the StateStore namespace.
// Falls back to the sender ID for private chats with no Chat object.
func chatIDFromCtx(c telebot.Context) int64 {
	if ch := c.Chat(); ch != nil {
		return ch.ID
	}
	if s := c.Sender(); s != nil {
		return s.ID
	}
	return 0
}

// userFromCtx pulls the AutoRegister-populated *domain.User. Returns nil
// if the context is missing one — that's an internal bug (the wrong route
// was wired without AutoRegister), so we log and bail with a generic
// error rather than panic in production.
func (h *Handlers) userFromCtx(c telebot.Context) *domain.User {
	v := c.Get(ctxKeyUser)
	if v == nil {
		return nil
	}
	u, ok := v.(*domain.User)
	if !ok {
		return nil
	}
	return u
}

// ---------------------------------------------------------------------------
// /start
// ---------------------------------------------------------------------------

// HandleStart parses the /start deep-link payload, registers (or attaches
// a referral to) the user, and shows the main menu.
//
// /start owns its own RegisterOrGet because the AutoRegister middleware is
// intentionally NOT applied to this route (see package doc).
func (h *Handlers) HandleStart(c telebot.Context) error {
	sender := c.Sender()
	if sender == nil {
		// Channel posts shouldn't reach /start, but be defensive.
		return nil
	}
	payload := ""
	if msg := c.Message(); msg != nil {
		payload = strings.TrimSpace(msg.Payload)
	}

	ctx := context.Background()
	user, wasCreated, err := h.userSvc.RegisterOrGet(ctx, sender.ID, sender.Username, payload)

	switch {
	case errors.Is(err, domain.ErrPromoInvalid):
		// Bad referral code: tell the user, then retry registration with no
		// code so they get a working account.
		if sendErr := c.Send(InvalidReferralWelcome, htmlOpts); sendErr != nil {
			h.logger.Warn().Err(sendErr).Msg("send invalid-referral welcome")
		}
		retryUser, _, retryErr := h.userSvc.RegisterOrGet(ctx, sender.ID, sender.Username, "")
		if retryErr != nil {
			h.logger.Error().Err(retryErr).Int64("telegram_id", sender.ID).Msg("retry register after invalid referral")
			return c.Send(GenericErrorMessage, htmlOpts)
		}
		user = retryUser
	case err != nil:
		h.logger.Error().Err(err).Int64("telegram_id", sender.ID).Msg("register-or-get on /start")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	_ = user // future use: log user ID, etc.

	var welcome string
	switch {
	case errors.Is(err, domain.ErrPromoInvalid):
		// We already sent InvalidReferralWelcome above; show the MainMenu
		// without another welcome line so the user isn't double-greeted.
		return c.Send("Pick an option below.", MainMenu(), htmlOpts)
	case wasCreated && payload != "":
		welcome = WelcomeReferredMessage
	case wasCreated:
		welcome = WelcomeMessage
	default:
		welcome = WelcomeBackMessage
	}
	return c.Send(welcome, MainMenu(), htmlOpts)
}

// ---------------------------------------------------------------------------
// /status
// ---------------------------------------------------------------------------

// HandleStatus shows the user their current subscription state.
func (h *Handlers) HandleStatus(c telebot.Context) error {
	user := h.userFromCtx(c)
	if user == nil {
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	sub, err := h.subSvc.GetActive(context.Background(), user.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return c.Send(NoSubscriptionMessage, BuyMenu(), htmlOpts)
	}
	if err != nil {
		h.logger.Error().Err(err).Str("user_id", user.ID.String()).Msg("get active subscription")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	return c.Send(StatusMessage(sub), MainMenu(), htmlOpts)
}

// ---------------------------------------------------------------------------
// /config — list the user's subscription URLs.
// ---------------------------------------------------------------------------

// HandleMyConfig sends one Telegram message per VPN subscription URL the
// user owns (so each URL is independently tappable to copy) followed by
// the ConfigInstructions explainer.
func (h *Handlers) HandleMyConfig(c telebot.Context) error {
	user := h.userFromCtx(c)
	if user == nil {
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	urls, err := h.provisioningSvc.GetSubscriptionURLs(context.Background(), user.ID)
	if err != nil {
		h.logger.Error().Err(err).Str("user_id", user.ID.String()).Msg("get subscription URLs")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	if len(urls) == 0 {
		return c.Send(NoConfigMessage, MainMenu(), htmlOpts)
	}
	for _, url := range urls {
		// URLs come from Marzban, not the end user, so HTML-escaping is
		// belt-and-braces — we never expect angle brackets — but cheap
		// insurance against an upstream change of behaviour.
		_ = c.Send("<code>"+escapeHTML(url)+"</code>", htmlOpts)
	}
	return c.Send(ConfigInstructions, MainMenu(), htmlOpts)
}

// ---------------------------------------------------------------------------
// /referral
// ---------------------------------------------------------------------------

// HandleReferral mints (or recovers) the user's personal referral code,
// composes the share URL, and shows the current referral stats.
func (h *Handlers) HandleReferral(c telebot.Context) error {
	user := h.userFromCtx(c)
	if user == nil {
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	ctx := context.Background()
	code, err := h.promoSvc.GenerateUserCode(ctx, user)
	if err != nil {
		h.logger.Error().Err(err).Str("user_id", user.ID.String()).Msg("generate user code")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	refs, days, err := h.referralSvc.GetStats(ctx, user.ID)
	if err != nil {
		h.logger.Error().Err(err).Str("user_id", user.ID.String()).Msg("get referral stats")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	botUsername := ""
	if b := c.Bot(); b != nil && b.Me != nil {
		botUsername = b.Me.Username
	}
	shareURL := fmt.Sprintf("https://t.me/%s?start=%s", botUsername, code.Code)
	return c.Send(ReferralMessage(code.Code, shareURL, refs, days), MainMenu(), htmlOpts)
}

// ---------------------------------------------------------------------------
// /redeem — start the promo redemption flow.
// ---------------------------------------------------------------------------

// HandleRedeemCode transitions the conversation into StateAwaitingPromoCode
// and prompts the user for their code. The next plain-text message is
// routed back here via HandleTextMessage → handlePromoCodeInput.
func (h *Handlers) HandleRedeemCode(c telebot.Context) error {
	chatID := chatIDFromCtx(c)
	if err := h.stateStore.Set(context.Background(), chatID, &ConversationState{Key: StateAwaitingPromoCode}); err != nil {
		h.logger.Error().Err(err).Int64("chat_id", chatID).Msg("set awaiting-promo state")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	return c.Send(EnterPromoCodePrompt, htmlOpts)
}

// ---------------------------------------------------------------------------
// OnText — generic free-text dispatcher.
// ---------------------------------------------------------------------------

// HandleTextMessage routes a free-text message based on the current FSM
// state. The promo flow is the only branch today; anything else just
// re-shows the main menu.
func (h *Handlers) HandleTextMessage(c telebot.Context) error {
	chatID := chatIDFromCtx(c)
	state, err := h.stateStore.Get(context.Background(), chatID)
	if err != nil {
		h.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("read state")
		state = &ConversationState{Key: StateIdle}
	}
	switch state.Key {
	case StateAwaitingPromoCode:
		return h.handlePromoCodeInput(c, c.Text())
	default:
		return c.Send("Pick an option below.", MainMenu(), htmlOpts)
	}
}

// handlePromoCodeInput is the meat of the promo redemption flow: lookup,
// classify, redeem (or reject), then ALWAYS reset state. The "always" is
// load-bearing — a user stuck in StateAwaitingPromoCode after a bad code
// would not be able to use any other command until the 10-minute TTL.
func (h *Handlers) handlePromoCodeInput(c telebot.Context, code string) error {
	chatID := chatIDFromCtx(c)
	defer func() {
		if err := h.stateStore.Reset(context.Background(), chatID); err != nil {
			h.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("reset state after promo flow")
		}
	}()

	normalized := strings.ToUpper(strings.TrimSpace(code))
	if normalized == "" {
		return c.Send(PromoNotFoundMessage, MainMenu(), htmlOpts)
	}

	ctx := context.Background()
	pc, err := h.promoSvc.RedeemCode(ctx, normalized)
	switch {
	case errors.Is(err, domain.ErrPromoInvalid):
		return c.Send(PromoNotFoundMessage, MainMenu(), htmlOpts)
	case errors.Is(err, domain.ErrPromoExpired):
		return c.Send(PromoExpiredMessage, MainMenu(), htmlOpts)
	case errors.Is(err, domain.ErrPromoExhausted):
		return c.Send(PromoExhaustedMessage, MainMenu(), htmlOpts)
	case err != nil:
		h.logger.Error().Err(err).Str("code", normalized).Msg("redeem promo")
		return c.Send(GenericErrorMessage, htmlOpts)
	}

	// Successful redemption: branch on the discount type.
	if pc.DiscountType == domain.DiscountTypeCreditDays {
		return c.Send(PromoIsReferralTrackingMessage, MainMenu(), htmlOpts)
	}

	user := h.userFromCtx(c)
	if user == nil {
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	sub, err := h.subSvc.CreateFromPromo(ctx, user.ID, pc)
	if err != nil {
		// CreateFromPromo returns a non-nil sub on partial-success
		// (provisioning failure after the DB commit). Treat that as
		// success from the user's perspective and let the recovery worker
		// reconcile the panel.
		if sub == nil {
			h.logger.Error().Err(err).Str("user_id", user.ID.String()).Msg("create subscription from promo")
			return c.Send(GenericErrorMessage, htmlOpts)
		}
		h.logger.Warn().Err(err).Str("user_id", user.ID.String()).Msg("partial provisioning after promo")
	}
	return c.Send(PromoRedeemedMessage(sub), MainMenu(), htmlOpts)
}

// ---------------------------------------------------------------------------
// /buy → plan picker → pay method → (stub) payment URL.
// ---------------------------------------------------------------------------

// HandleBuy shows the plan keyboard and transitions to the plan-select
// state so a subsequent unrelated callback can be detected as expired.
func (h *Handlers) HandleBuy(c telebot.Context) error {
	chatID := chatIDFromCtx(c)
	if err := h.stateStore.Set(context.Background(), chatID, &ConversationState{Key: StateAwaitingPlanSelect}); err != nil {
		h.logger.Error().Err(err).Int64("chat_id", chatID).Msg("set awaiting-plan state")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	return c.Send("Pick a plan:", PlanKeyboard(), htmlOpts)
}

// HandleMenuCallback dispatches the menu:* callback unique. The Callback's
// Data field carries which menu action the user picked.
func (h *Handlers) HandleMenuCallback(c telebot.Context) error {
	defer func() { _ = c.Respond() }()
	cb := c.Callback()
	if cb == nil {
		return nil
	}
	switch cb.Data {
	case MenuStatus:
		return h.HandleStatus(c)
	case MenuConfig:
		return h.HandleMyConfig(c)
	case MenuReferral:
		return h.HandleReferral(c)
	case MenuBuy:
		return h.HandleBuy(c)
	case MenuRedeem:
		return h.HandleRedeemCode(c)
	case MenuBack:
		return c.Send("Pick an option below.", MainMenu(), htmlOpts)
	default:
		h.logger.Warn().Str("data", cb.Data).Msg("unknown menu callback")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
}

// HandlePlanCallback persists the chosen plan and shows the pay-method
// keyboard. Unknown plan IDs are an explicit error rather than a silent
// fall-through — a typo or a stale keyboard should surface, not redirect.
func (h *Handlers) HandlePlanCallback(c telebot.Context) error {
	defer func() { _ = c.Respond() }()
	cb := c.Callback()
	if cb == nil {
		return nil
	}
	planID := strings.TrimSpace(cb.Data)
	if _, err := billing.PlanDuration(planID); err != nil {
		h.logger.Warn().Err(err).Str("plan", planID).Msg("unknown plan in callback")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	chatID := chatIDFromCtx(c)
	if err := h.stateStore.Set(context.Background(), chatID, &ConversationState{
		Key:    StateAwaitingPayMethod,
		PlanID: planID,
	}); err != nil {
		h.logger.Error().Err(err).Int64("chat_id", chatID).Msg("set awaiting-pay-method state")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	return c.Send("Choose how to pay:", PayMethodKeyboard(), htmlOpts)
}

// HandlePayMethodCallback finalises the purchase flow: it calls the chosen
// payment service to mint a checkout/invoice URL, then sends the user a
// PaymentLinkKeyboard with the URL button.
//
// State reset is in a defer at the top of the function (not on the happy
// path) — same Step 5 invariant as handlePromoCodeInput. An early error
// mid-function would otherwise pin the user in StateAwaitingPayMethod
// until the 10-minute TTL.
func (h *Handlers) HandlePayMethodCallback(c telebot.Context) error {
	defer func() { _ = c.Respond() }()
	chatID := chatIDFromCtx(c)
	defer func() {
		if err := h.stateStore.Reset(context.Background(), chatID); err != nil {
			h.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("reset state after pay-method")
		}
	}()

	cb := c.Callback()
	if cb == nil {
		return nil
	}

	state, err := h.stateStore.Get(context.Background(), chatID)
	if err != nil {
		// Redis errors are operator concerns, not "session expired".
		h.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("read pay-method state")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	if state.Key != StateAwaitingPayMethod || state.PlanID == "" {
		return c.Send(SessionExpiredMessage, MainMenu(), htmlOpts)
	}
	user := h.userFromCtx(c)
	if user == nil {
		return c.Send(GenericErrorMessage, htmlOpts)
	}

	method := strings.TrimSpace(cb.Data)
	var url string
	switch method {
	case PayStripe:
		url, err = h.stripeSvc.CreateCheckoutSession(context.Background(), user.ID, state.PlanID)
	case PayCrypto:
		url, err = h.btcpaySvc.CreateInvoice(context.Background(), user.ID, state.PlanID)
	default:
		h.logger.Warn().Str("method", method).Msg("unknown pay method in callback")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	if err != nil {
		h.logger.Error().Err(err).Str("plan", state.PlanID).Str("method", method).Msg("create payment link")
		return c.Send(GenericErrorMessage, htmlOpts)
	}
	return c.Send(PaymentLinkMessage(method, state.PlanID), PaymentLinkKeyboard(method, url), htmlOpts)
}

// escapeHTML is a tiny html.EscapeString wrapper so we can re-route through
// a custom escaper later (e.g. for telegram-specific entity rules). The
// stdlib version is fine for now.
func escapeHTML(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	)
	return r.Replace(s)
}
