// Package main is the entrypoint for the admin HTTP service.
//
// cmd/admin owns one unified HTTP edge: payment webhooks, the operator
// /admin/* surface, /health, and /metrics. The internal/webhook package
// was folded into internal/admin in Step 7 — the Server wrap was thin and
// kept a separate package half-empty; lifecycle (http.Server + Shutdown)
// now lives here.
//
// Auth split is route-pattern-driven inside internal/admin/router.go:
//   - /webhooks/*  → signature-verified internally; public.
//   - /health      → public.
//   - /metrics     → public (Prometheus scrape); restrict at the network
//                    layer (compose network / firewall) for production.
//   - /admin/*     → RequireAPIKey (Bearer).
package main

import (
	"context"
	"errors"
	"net/http"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/antongavrilov88/vpn-service/internal/admin"
	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/metrics"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
	"github.com/antongavrilov88/vpn-service/internal/store"
	"github.com/antongavrilov88/vpn-service/internal/transport"
	"github.com/antongavrilov88/vpn-service/pkg/config"
	"github.com/antongavrilov88/vpn-service/pkg/logger"
)

const (
	serviceName     = "admin"
	shutdownTimeout = 15 * time.Second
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

	// Metrics is built first so every collector site downstream can hold
	// a reference. The scoped registry is exposed via metrics.Handler(),
	// mounted at GET /metrics in the router.
	m := metrics.New()

	// Repositories — Step 7 adds userRepo and promoRepo to the cmd/admin
	// wiring because the new /admin/users and /admin/promo-codes routes
	// need them (Step 6 wiring skipped them as cmd/admin had no use then).
	userRepo := store.NewUserRepository(pool)
	subRepo := store.NewSubscriptionRepository(pool)
	referralRepo := store.NewReferralRepository(pool)
	rewardRepo := store.NewReferralRewardRepository(pool)
	nodeRepo := store.NewVPNNodeRepository(pool)
	accountRepo := store.NewVPNAccountRepository(pool)
	promoRepo := store.NewPromoCodeRepository(pool)
	eventRepo := store.NewPaymentEventRepository(pool)
	transactor := store.NewTransactor(pool)

	marzban := transport.NewMarzbanClient(cfg.Marzban, zl)
	provisioning := transport.NewProvisioningService(nodeRepo, accountRepo, marzban, zl)

	referrals := promotions.NewReferralService(referralRepo, rewardRepo, subRepo, transactor, zl)
	subs := billing.NewSubscriptionService(subRepo, provisioning, referralRepo, rewardRepo, referrals, transactor, zl)

	stripeSvc := billing.NewStripeService(cfg.Stripe, cfg.Admin.BotUsername, subs, eventRepo, transactor, m.WebhookEvents, zl)
	btcpaySvc := billing.NewBTCPayService(cfg.BTCPay, cfg.Admin.BTCPayWebhookSecret, cfg.Admin.BotUsername, subs, eventRepo, transactor, m.WebhookEvents, zl)

	adminHandlers := admin.NewAdminHandlers(userRepo, subRepo, nodeRepo, promoRepo, accountRepo, subs, provisioning, zl)
	webhookHandlers := admin.NewWebhookHandlers(stripeSvc, btcpaySvc, zl)

	router := admin.NewRouter(admin.RouterDeps{
		Cfg:             cfg.Admin,
		Logger:          zl,
		Handlers:        adminHandlers,
		WebhookHandlers: webhookHandlers,
		Metrics:         m.Handler(),
	})

	// ActiveSubscriptions gauge gets its own 30-second ticker — see
	// internal/metrics/refresher.go for the why-not-piggyback rationale.
	gaugeRefresher := metrics.NewSubscriptionGaugeRefresher(subRepo, m, zl)
	gaugeRefresher.Start()

	srv := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Admin.Port),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Info("admin server listening on " + srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err, "listen and serve")
		}
	}()

	<-ctx.Done()
	log.Info("shutdown signal received, stopping admin")

	// Stop the refresher BEFORE the HTTP server so the final /metrics scrape
	// (if any) lands on a consistent set of collectors. 15 seconds total
	// drain budget keeps shutdown bounded under k8s SIGKILL.
	gaugeRefresher.Stop()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error(err, "admin server shutdown")
	}
}
