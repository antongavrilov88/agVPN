// Package main is the entrypoint for the background worker service.
//
// The worker shares the same store + service layout as the bot, but with a
// narrower set of services: it doesn't process new payments (no milestone
// trigger needed), so SubscriptionService is constructed with a nil
// MilestoneProcessor — Expire just runs UpdateStatus and tells
// ProvisioningService to disable the user.
//
// Workers run as ticker loops with `done chan struct{}` shutdown. The
// referral cron is stopped FIRST on shutdown, then the expiry checker —
// the latter has more in-flight items per tick, so it gets the longer
// drain window.
package main

import (
	"context"
	"os/signal"
	"syscall"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/metrics"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
	"github.com/antongavrilov88/vpn-service/internal/store"
	"github.com/antongavrilov88/vpn-service/internal/transport"
	"github.com/antongavrilov88/vpn-service/internal/worker"
	"github.com/antongavrilov88/vpn-service/pkg/config"
	"github.com/antongavrilov88/vpn-service/pkg/logger"
)

const serviceName = "worker"

func main() {
	cfg := config.MustLoad()
	log := logger.New(cfg.AppEnv).With("service", serviceName)
	zl := log.Zerolog()

	log.Info("starting worker")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := store.NewPostgresPool(ctx, cfg.Database)
	if err != nil {
		log.Fatal(err, "open postgres pool")
	}
	defer pool.Close()

	subRepo := store.NewSubscriptionRepository(pool)
	referralRepo := store.NewReferralRepository(pool)
	rewardRepo := store.NewReferralRewardRepository(pool)
	nodeRepo := store.NewVPNNodeRepository(pool)
	accountRepo := store.NewVPNAccountRepository(pool)
	transactor := store.NewTransactor(pool)

	marzban := transport.NewMarzbanClient(cfg.Marzban, zl)
	provisioning := transport.NewProvisioningService(nodeRepo, accountRepo, marzban, zl)

	// Worker has no payment intake → nil MilestoneProcessor is safe.
	// SubscriptionService.CreateFromPayment is the only caller that would
	// dereference it, and the worker doesn't invoke that path.
	subs := billing.NewSubscriptionService(subRepo, provisioning, referralRepo, rewardRepo, nil, transactor, zl)
	referrals := promotions.NewReferralService(referralRepo, rewardRepo, subRepo, transactor, zl)

	// Metrics live in the worker process too so HealthChecker can update
	// vpn_node_health_status and each worker can increment its *_runs_total
	// counter. The worker does NOT expose /metrics — cmd/admin serves it.
	// Cross-process scraping of worker metrics is a Future Step concern.
	m := metrics.New()

	expiry := worker.NewExpiryChecker(subs, m, zl)
	cron := worker.NewReferralCron(referrals, m, zl)
	health := worker.NewHealthChecker(nodeRepo, provisioning, m, zl)

	expiry.Start()
	cron.Start()
	health.Start()
	log.Info("workers started")

	<-ctx.Done()
	log.Info("shutdown signal received, stopping workers")

	// Stop order: cron first (light), then expiry (may have in-flight
	// items per tick), then health last — health has the shortest per-tick
	// work and finishes quickly, so giving it the tail of the drain window
	// minimises shutdown wall-time.
	cron.Stop()
	expiry.Stop()
	health.Stop()
}
