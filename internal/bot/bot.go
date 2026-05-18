// Package bot: telebot.v3 setup, middleware chain, and route registration.
//
// The Bot type owns the *telebot.Bot instance and the route → handler
// wiring. Construction is one-shot: NewBot returns a fully-wired bot ready
// to call Start() on. Stop() shuts the poller (or webhook) down cleanly so
// cmd/bot/main.go can integrate with signal.NotifyContext.
//
// Routing convention (matches handlers.go / keyboards.go):
//   - /start, /status, /config, /referral, /redeem, /buy → handler method.
//   - telebot.OnText            → HandleTextMessage (free-text catch-all).
//   - "\f" + CallbackUniqueMenu → HandleMenuCallback (dispatcher).
//   - "\f" + CallbackUniquePlan → HandlePlanCallback (dispatcher).
//   - "\f" + CallbackUniquePay  → HandlePayMethodCallback (dispatcher).
//
// Middleware chain:
//   - Global (b.Use): RecoverPanic → RateLimit.
//   - Per-route (passed to b.Handle): AutoRegister, attached to EVERY
//     route except /start. /start binds the referral itself and therefore
//     must NOT have a user pre-created by AutoRegister.
package bot

import (
	"fmt"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	telebot "gopkg.in/telebot.v3"

	"github.com/antongavrilov88/vpn-service/internal/identity"
	"github.com/antongavrilov88/vpn-service/internal/metrics"
	"github.com/antongavrilov88/vpn-service/pkg/config"
)

// rateLimitWindow is the period over which RateLimit counts requests. One
// minute matches the default the spec calls out and keeps the threshold
// readable: "20 per minute".
const rateLimitWindow = time.Minute

// rateLimitMax is the default request budget per chat per window.
const rateLimitMax = 20

// Bot wraps the telebot client + handlers so cmd/bot/main.go can manage
// lifecycle without learning telebot internals.
type Bot struct {
	tbot     *telebot.Bot
	handlers *Handlers
	logger   zerolog.Logger
}

// withMetrics decorates a telebot.HandlerFunc with a duration histogram
// observation labelled by handler name. Per the Step 7 design note, bot
// instrumentation MUST live at the registration site — telebot's
// dispatcher resolves handler identity AFTER the middleware chain, so a
// fourth middleware can't see which handler will run. Wrapping at the
// b.Handle(...) call site fixes the label statically.
//
// m may be nil (test wiring); the closure shortcuts in that case so the
// per-call overhead is one nil-check.
func withMetrics(name string, h telebot.HandlerFunc, m *metrics.Metrics) telebot.HandlerFunc {
	if m == nil {
		return h
	}
	return func(c telebot.Context) error {
		timer := prometheus.NewTimer(m.BotHandlerDuration.WithLabelValues(name))
		defer timer.ObserveDuration()
		return h(c)
	}
}

// New constructs a fully wired Bot. The supplied *Handlers carries every
// service the routes need; rdb is used by RateLimit (the bot's own state
// already has its own client via *StateStore, which is part of *Handlers).
func New(
	cfg config.TelegramConfig,
	userSvc *identity.UserService,
	h *Handlers,
	rdb *redis.Client,
	m *metrics.Metrics,
	logger zerolog.Logger,
) (*Bot, error) {
	poller, err := buildPoller(cfg)
	if err != nil {
		return nil, err
	}

	settings := telebot.Settings{
		Token:     cfg.BotToken,
		Poller:    poller,
		ParseMode: telebot.ModeHTML,
		OnError: func(err error, c telebot.Context) {
			lg := logger.With().Str("component", "bot.onerror").Logger()
			if c != nil {
				lg = lg.With().Int("update_id", c.Update().ID).Logger()
			}
			lg.Error().Err(err).Msg("handler returned error")
		},
	}
	tbot, err := telebot.NewBot(settings)
	if err != nil {
		return nil, fmt.Errorf("bot: telebot.NewBot: %w", err)
	}

	componentLogger := logger.With().Str("component", "bot").Logger()
	tbot.Use(
		RecoverPanic(componentLogger),
		RateLimit(rdb, rateLimitMax, rateLimitWindow, componentLogger),
	)

	autoReg := AutoRegister(userSvc, componentLogger)

	// /start is the only route without AutoRegister — it owns its own
	// RegisterOrGet so it can bind the referral code on first contact.
	tbot.Handle("/start", withMetrics("start", h.HandleStart, m))

	tbot.Handle("/status", withMetrics("status", h.HandleStatus, m), autoReg)
	tbot.Handle("/config", withMetrics("config", h.HandleMyConfig, m), autoReg)
	tbot.Handle("/referral", withMetrics("referral", h.HandleReferral, m), autoReg)
	tbot.Handle("/redeem", withMetrics("redeem", h.HandleRedeemCode, m), autoReg)
	tbot.Handle("/buy", withMetrics("buy", h.HandleBuy, m), autoReg)

	tbot.Handle(telebot.OnText, withMetrics("text", h.HandleTextMessage, m), autoReg)

	// Callback dispatchers. The "\f<unique>" endpoint matches every button
	// whose telebot.Btn.Unique field is <unique>; the dispatcher reads
	// c.Callback().Data to pick which action to run.
	tbot.Handle("\f"+CallbackUniqueMenu, withMetrics("cb_menu", h.HandleMenuCallback, m), autoReg)
	tbot.Handle("\f"+CallbackUniquePlan, withMetrics("cb_plan", h.HandlePlanCallback, m), autoReg)
	tbot.Handle("\f"+CallbackUniquePay, withMetrics("cb_pay", h.HandlePayMethodCallback, m), autoReg)

	return &Bot{tbot: tbot, handlers: h, logger: componentLogger}, nil
}

// buildPoller returns either a LongPoller or a Webhook depending on the
// config. The webhook branch only kicks in when both UseWebhook=true and
// a non-empty WebhookURL — MustLoad already enforces that pairing.
func buildPoller(cfg config.TelegramConfig) (telebot.Poller, error) {
	if !cfg.UseWebhook {
		return &telebot.LongPoller{Timeout: 10 * time.Second}, nil
	}
	if cfg.WebhookURL == "" {
		return nil, fmt.Errorf("bot: webhook URL is required when TELEGRAM_USE_WEBHOOK=true")
	}
	port := cfg.WebhookPort
	if port == 0 {
		port = 8443
	}
	return &telebot.Webhook{
		Listen:   ":" + strconv.Itoa(port),
		Endpoint: &telebot.WebhookEndpoint{PublicURL: cfg.WebhookURL},
	}, nil
}

// Start blocks until Stop is called or the poller errors. Run it on a
// goroutine from cmd/bot/main.go alongside signal.NotifyContext.
func (b *Bot) Start() { b.tbot.Start() }

// Stop ends the poller and returns; callers should defer Stop after Start.
func (b *Bot) Stop() { b.tbot.Stop() }

// Username returns the @-handle Telegram resolved at startup via getMe.
// cmd/bot/main.go compares this to cfg.Admin.BotUsername to detect drift:
// the env var feeds Stripe/BTCPay return URLs and admin-side redirects,
// while the live username feeds referral share links built off
// c.Bot().Me.Username. A rename in BotFather without updating the env
// silently mints broken payment-return URLs — the drift check fails fast
// so an operator notices at deploy time, not at a customer's first /buy.
func (b *Bot) Username() string {
	if b.tbot == nil || b.tbot.Me == nil {
		return ""
	}
	return b.tbot.Me.Username
}
