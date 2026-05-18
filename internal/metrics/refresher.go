// SubscriptionGaugeRefresher keeps ActiveSubscriptions fresh on its own
// 30-second ticker. See doc.go for why this is dedicated rather than
// piggybacking on ExpiryChecker.
package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// gaugeRefreshInterval is the cadence at which ActiveSubscriptions is
// re-read from the database. Chosen for "right now" semantics on the
// status board — anything sub-minute is responsive enough for a human
// operator, and the COUNT query is cheap (indexed by status). No jitter:
// only one instance refreshes, no fleet alignment to defend against.
const gaugeRefreshInterval = 30 * time.Second

// SubscriptionGaugeRefresher polls SubscriptionRepository.CountByStatus
// and updates the ActiveSubscriptions gauge. Same Start/Stop lifecycle
// shape as worker.ExpiryChecker so cmd/admin/main.go can defer Stop
// idiomatically.
type SubscriptionGaugeRefresher struct {
	subRepo domain.SubscriptionRepository
	metrics *Metrics
	logger  zerolog.Logger
	done    chan struct{}
	wg      sync.WaitGroup
}

// NewSubscriptionGaugeRefresher wires a refresher. Stop is safe to call
// before Start, or after a Start that hasn't yet returned — the channel
// receive in the loop handles both.
func NewSubscriptionGaugeRefresher(
	subRepo domain.SubscriptionRepository,
	metrics *Metrics,
	logger zerolog.Logger,
) *SubscriptionGaugeRefresher {
	return &SubscriptionGaugeRefresher{
		subRepo: subRepo,
		metrics: metrics,
		logger:  logger.With().Str("component", "metrics.refresher").Logger(),
		done:    make(chan struct{}),
	}
}

// Start spawns the loop goroutine. It runs one immediate refresh before
// entering the ticker so /metrics is non-empty on the first scrape rather
// than reporting 0 until the first tick fires.
func (r *SubscriptionGaugeRefresher) Start() {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.refresh(context.Background())
		ticker := time.NewTicker(gaugeRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-r.done:
				return
			case <-ticker.C:
				r.refresh(context.Background())
			}
		}
	}()
	r.logger.Info().Msg("subscription gauge refresher started")
}

// Stop signals shutdown and blocks until the loop exits.
func (r *SubscriptionGaugeRefresher) Stop() {
	close(r.done)
	r.wg.Wait()
	r.logger.Info().Msg("subscription gauge refresher stopped")
}

// refresh issues the COUNT query and updates the gauge. Errors are logged
// at warn — a transient DB hiccup must not crash the refresher; the next
// tick will retry.
func (r *SubscriptionGaugeRefresher) refresh(ctx context.Context) {
	n, err := r.subRepo.CountByStatus(ctx, domain.SubscriptionStatusActive)
	if err != nil {
		r.logger.Warn().Err(err).Msg("refresh active subscriptions gauge")
		return
	}
	r.metrics.ActiveSubscriptions.Set(float64(n))
}
