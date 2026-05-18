// Package worker: ReferralCron — fires ReferralService.ProcessRecurring
// once per 24-hour tick.
//
// The work is light per tick (a fan-out across distinct converted-referral
// referrers) and the side effects are idempotent within a calendar period,
// so a single daily tick is sufficient. ProcessRecurring itself is NOT
// idempotent within a calendar month — the caller (us) is responsible for
// invoking it once per period. Today that's a 24h ticker, and a single
// instance.
package worker

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/metrics"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
)

// recurringDriver is the subset of ReferralService the cron needs.
// Holding it as an interface internally lets tests stub it; the concrete
// *promotions.ReferralService satisfies it implicitly.
type recurringDriver interface {
	ProcessRecurring(ctx context.Context) error
}

const (
	referralCronBase   = 24 * time.Hour
	referralCronSpread = 30 * time.Minute
)

// ReferralCron drives ReferralService.ProcessRecurring on a daily ticker.
type ReferralCron struct {
	referralSvc recurringDriver
	metrics     *metrics.Metrics // nil-safe; tests may pass nil
	logger      zerolog.Logger
	done        chan struct{}
	wg          sync.WaitGroup
}

// NewReferralCron wires a ReferralCron over a ReferralService.
func NewReferralCron(referralSvc *promotions.ReferralService, m *metrics.Metrics, logger zerolog.Logger) *ReferralCron {
	return &ReferralCron{
		referralSvc: referralSvc,
		metrics:     m,
		logger:      logger.With().Str("component", "worker.referral").Logger(),
		done:        make(chan struct{}),
	}
}

// Start spawns the loop goroutine and returns immediately.
func (w *ReferralCron) Start() {
	w.wg.Add(1)
	go runLoop(w.done, &w.wg, referralCronBase, referralCronSpread, func() {
		w.runOnce(context.Background())
	})
	w.logger.Info().Msg("referral cron started")
}

// Stop signals shutdown and blocks until the loop goroutine exits.
func (w *ReferralCron) Stop() {
	close(w.done)
	w.wg.Wait()
	w.logger.Info().Msg("referral cron stopped")
}

// runOnce executes a single ProcessRecurring call. Factored out so tests
// can drive one iteration without spinning a ticker.
func (w *ReferralCron) runOnce(ctx context.Context) {
	if err := w.referralSvc.ProcessRecurring(ctx); err != nil {
		w.logger.Error().Err(err).Msg("process recurring referrals")
		if w.metrics != nil {
			w.metrics.ReferralCronRuns.WithLabelValues("error").Inc()
		}
		return
	}
	w.logger.Info().Msg("processed recurring referrals")
	if w.metrics != nil {
		w.metrics.ReferralCronRuns.WithLabelValues("success").Inc()
	}
}
