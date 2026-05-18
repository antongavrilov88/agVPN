// Package main is the entrypoint for the Telegram bot service.
//
// The bot's object graph is wired here by hand: pool → repos → cache →
// services. The order matters: each layer only depends on what's been built
// above it. ProvisioningService is the bridge between the store layer and
// the TransportClient (the marzban panel); SubscriptionService composes the
// provisioning service with the billing repos and the milestone callback
// from ReferralService.
//
// Keeping the wiring in one file means the entire dependency graph is
// auditable with a single grep — no DI container to read around.
package main

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/bot"
	"github.com/antongavrilov88/vpn-service/internal/identity"
	"github.com/antongavrilov88/vpn-service/internal/metrics"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
	"github.com/antongavrilov88/vpn-service/internal/store"
	"github.com/antongavrilov88/vpn-service/internal/transport"
	"github.com/antongavrilov88/vpn-service/pkg/config"
	"github.com/antongavrilov88/vpn-service/pkg/logger"
)

const serviceName = "bot"

func main() {
	cfg := config.MustLoad()
	log := logger.New(cfg.AppEnv).With("service", serviceName)
	zl := log.Zerolog()

	log.Info("starting bot")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := store.NewPostgresPool(ctx, cfg.Database)
	if err != nil {
		log.Fatal(err, "open postgres pool")
	}
	defer pool.Close()

	redisClient, err := store.NewRedisClient(ctx, cfg.Redis)
	if err != nil {
		log.Fatal(err, "open redis client")
	}
	defer func() { _ = redisClient.Close() }()

	// Repositories.
	userRepo := store.NewUserRepository(pool)
	subRepo := store.NewSubscriptionRepository(pool)
	promoRepo := store.NewPromoCodeRepository(pool)
	referralRepo := store.NewReferralRepository(pool)
	rewardRepo := store.NewReferralRewardRepository(pool)
	nodeRepo := store.NewVPNNodeRepository(pool)
	accountRepo := store.NewVPNAccountRepository(pool)
	userCache := store.NewUserCache(redisClient)
	transactor := store.NewTransactor(pool)

	// Transport + provisioning.
	marzban := transport.NewMarzbanClient(cfg.Marzban, zl)
	provisioning := transport.NewProvisioningService(nodeRepo, accountRepo, marzban, zl)

	// Domain services. ReferralService is constructed first so that
	// SubscriptionService can take it as its milestone callback — the
	// reverse order would require a setter or a circular nil-then-fix dance.
	users := identity.NewUserService(userRepo, userCache, referralRepo, promoRepo, transactor, zl)
	promos := promotions.NewPromoService(promoRepo, zl)
	referrals := promotions.NewReferralService(referralRepo, rewardRepo, subRepo, transactor, zl)
	subs := billing.NewSubscriptionService(subRepo, provisioning, referralRepo, rewardRepo, referrals, transactor, zl)

	// Payment services: the bot mints checkout / invoice URLs on
	// HandlePayMethodCallback. The webhook ingestion side of the same
	// services runs in cmd/admin — they share the SubscriptionService
	// instance only by happenstance of the cmd/* binaries being separate
	// processes, NOT through any cross-binary state.
	eventRepo := store.NewPaymentEventRepository(pool)
	// nil webhook counter: the bot binary never calls HandleWebhook (that
	// lives in cmd/admin), so the counter on these instances would never
	// increment anyway. Passing nil makes that intent explicit.
	stripeSvc := billing.NewStripeService(cfg.Stripe, cfg.Admin.BotUsername, subs, eventRepo, transactor, nil, zl)
	btcpaySvc := billing.NewBTCPayService(cfg.BTCPay, cfg.Admin.BTCPayWebhookSecret, cfg.Admin.BotUsername, subs, eventRepo, transactor, nil, zl)

	// Bot wiring: state store, handlers, telebot setup. The bot rate-limit
	// reaches into the same Redis client; the state store namespaces under
	// "bot:state:" so it can't collide with the cache or the rate-limit keys.
	stateStore := bot.NewStateStore(redisClient)
	handlers := bot.NewHandlers(users, subs, promos, referrals, provisioning, stripeSvc, btcpaySvc, stateStore, zl)

	// Bot metrics live alongside the bot binary; cmd/admin serves /metrics
	// for the shared registry, but each process owns its own collectors
	// (workers run in cmd/worker, bot lives here). Cross-process
	// aggregation is a Future Step concern.
	m := metrics.New()
	botSvc, err := bot.New(cfg.Telegram, users, handlers, redisClient, m, zl)
	if err != nil {
		log.Fatal(err, "construct bot")
	}

	go botSvc.Start()
	log.Info("bot poller started")

	<-ctx.Done()
	log.Info("shutdown signal received, stopping bot")
	botSvc.Stop()
}
