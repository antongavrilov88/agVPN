// Package main is the entrypoint for the admin HTTP service.
//
// Admin owns the public HTTP edge for payment-provider webhooks today and
// will gain operator-only /admin/* routes in a later step. The split is
// deliberate: /webhooks/* and /health are public (webhooks authenticate via
// payload signature); /admin/* will gate on auth middleware.
//
// Wiring mirrors cmd/bot/main.go's style: build pool, repos, transport,
// services, then webhook.New. Admin doesn't connect to Telegram (the bot
// binary owns that connection), so the Stripe/BTCPay return URLs need the
// bot username at config-load time — supplied via TELEGRAM_BOT_USERNAME.
package main

import (
	"context"
	"os/signal"
	"syscall"
	"time"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
	"github.com/antongavrilov88/vpn-service/internal/store"
	"github.com/antongavrilov88/vpn-service/internal/transport"
	"github.com/antongavrilov88/vpn-service/internal/webhook"
	"github.com/antongavrilov88/vpn-service/pkg/config"
	"github.com/antongavrilov88/vpn-service/pkg/logger"
)

const (
	serviceName     = "admin"
	shutdownTimeout = 30 * time.Second
)

func main() {
	cfg := config.MustLoad()
	log := logger.New(cfg.AppEnv).With("service", serviceName)
	zl := log.Zerolog()

	log.Info("starting admin")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := store.NewPostgresPool(ctx, cfg.Database)
	if err != nil {
		log.Fatal(err, "open postgres pool")
	}
	defer pool.Close()

	// Repositories. Admin doesn't touch promo codes or users directly; the
	// payment flow only writes payment_events + subscriptions and may invoke
	// referrals/rewards via SubscriptionService.CreateFromPayment.
	subRepo := store.NewSubscriptionRepository(pool)
	referralRepo := store.NewReferralRepository(pool)
	rewardRepo := store.NewReferralRewardRepository(pool)
	nodeRepo := store.NewVPNNodeRepository(pool)
	accountRepo := store.NewVPNAccountRepository(pool)
	eventRepo := store.NewPaymentEventRepository(pool)
	transactor := store.NewTransactor(pool)

	// Transport + provisioning — needed because SubscriptionService.
	// CreateFromPayment fans out to provisioning.ProvisionUser after the
	// payment commits. We pay for the marzban dependency here even though
	// the immediate code path is HTTP-only.
	marzban := transport.NewMarzbanClient(cfg.Marzban, zl)
	provisioning := transport.NewProvisioningService(nodeRepo, accountRepo, marzban, zl)

	// Domain services. ReferralService acts as the MilestoneProcessor for
	// SubscriptionService — same wiring shape as cmd/bot/main.go.
	referrals := promotions.NewReferralService(referralRepo, rewardRepo, subRepo, transactor, zl)
	subs := billing.NewSubscriptionService(subRepo, provisioning, referralRepo, rewardRepo, referrals, transactor, zl)

	stripeSvc := billing.NewStripeService(cfg.Stripe, cfg.Admin.BotUsername, subs, eventRepo, transactor, zl)
	btcpaySvc := billing.NewBTCPayService(cfg.BTCPay, cfg.Admin.BTCPayWebhookSecret, cfg.Admin.BotUsername, subs, eventRepo, transactor, zl)

	srv := webhook.New(cfg.Admin.Port, stripeSvc, btcpaySvc, zl)
	if err := srv.Start(); err != nil {
		log.Fatal(err, "start webhook server")
	}

	<-ctx.Done()
	log.Info("shutdown signal received, stopping admin")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Stop(shutdownCtx); err != nil {
		log.Error(err, "webhook server shutdown")
	}
}
