// Package worker: ExpiryChecker — periodically expires subscriptions past
// their ends_at.
//
// The loop runs every ~hour (jittered ±5min). On each tick it pulls every
// active sub whose ends_at < now, calls SubscriptionService.Expire on each.
// Errors on one row don't kill the loop — we log and continue, because a
// broken row should not block the rest of the sweep.
//
// Shutdown responsiveness: between items in one tick's work list, a
// non-blocking select on `done` lets a SIGTERM preempt the iteration
// rather than blocking until every row has been processed.
package worker

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/metrics"
)

// expirySource is the subset of SubscriptionService the checker needs.
// Holding it as an interface internally lets tests stub the two methods
// without standing up the full SubscriptionService dependency graph.
// *billing.SubscriptionService satisfies this implicitly.
type expirySource interface {
	ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error)
	Expire(ctx context.Context, sub *domain.Subscription) error
}

// expiryBase is the nominal sweep interval. We sweep once an hour because
// the user-visible side effect is small (a subscription that should be
// Expired stays Active for at most one hour past its ends_at) and the
// query is cheap.
const (
	expiryBase   = time.Hour
	expirySpread = 5 * time.Minute
)

// ExpiryChecker drives the expiry sweep on a ticker.
type ExpiryChecker struct {
	subSvc  expirySource
	metrics *metrics.Metrics // nil-safe; tests pass nil to skip recording
	logger  zerolog.Logger
	done    chan struct{}
	wg      sync.WaitGroup
}

// NewExpiryChecker wires an ExpiryChecker over a SubscriptionService.
// metrics may be nil — useful in tests where the instrumentation outputs
// aren't being asserted on. Production wiring (cmd/worker/main.go) always
// passes a non-nil *metrics.Metrics.
func NewExpiryChecker(subSvc *billing.SubscriptionService, m *metrics.Metrics, logger zerolog.Logger) *ExpiryChecker {
	return &ExpiryChecker{
		subSvc:  subSvc,
		metrics: m,
		logger:  logger.With().Str("component", "worker.expiry").Logger(),
		done:    make(chan struct{}),
	}
}

// Start spawns the loop goroutine and returns immediately.
func (w *ExpiryChecker) Start() {
	w.wg.Add(1)
	go runLoop(w.done, &w.wg, expiryBase, expirySpread, func() {
		w.runOnce(context.Background())
	})
	w.logger.Info().Msg("expiry checker started")
}

// Stop signals shutdown and blocks until the loop goroutine exits.
func (w *ExpiryChecker) Stop() {
	close(w.done)
	w.wg.Wait()
	w.logger.Info().Msg("expiry checker stopped")
}

// runOnce executes a single sweep. Factored out so tests can drive a single
// iteration deterministically (no ticker) and assert on per-row behaviour.
//
// The status counter is incremented after the work completes — never via a
// defer, per the Step 7 instrumentation note: a panic mid-tick must NOT be
// counted as either success or error, since the result is undefined.
func (w *ExpiryChecker) runOnce(ctx context.Context) {
	subs, err := w.subSvc.ListExpiring(ctx, time.Now().UTC())
	if err != nil {
		w.logger.Error().Err(err).Msg("list expiring subscriptions")
		if w.metrics != nil {
			w.metrics.ExpiryCheckerRuns.WithLabelValues("error").Inc()
		}
		return
	}
	for _, sub := range subs {
		// Shutdown responsiveness mid-list: if a SIGTERM arrives during a
		// long work list, the non-blocking select preempts the iteration.
		select {
		case <-w.done:
			return
		default:
		}
		if err := w.subSvc.Expire(ctx, sub); err != nil {
			w.logger.Error().Err(err).Str("sub_id", sub.ID.String()).Msg("expire subscription")
			continue
		}
		w.logger.Info().Str("sub_id", sub.ID.String()).Msg("expired subscription")
	}
	if w.metrics != nil {
		w.metrics.ExpiryCheckerRuns.WithLabelValues("success").Inc()
	}
}
