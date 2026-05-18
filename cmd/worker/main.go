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

	expiry := worker.NewExpiryChecker(subs, zl)
	cron := worker.NewReferralCron(referrals, zl)

	expiry.Start()
	cron.Start()
	log.Info("workers started")

	<-ctx.Done()
	log.Info("shutdown signal received, stopping workers")

	// Stop in REVERSE order: referral cron first (light work), expiry
	// checker second (may have in-flight items per tick — give it the
	// longer drain window between the two Stop calls).
	cron.Stop()
	expiry.Stop()
}
