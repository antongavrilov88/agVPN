// HealthChecker — per-tick Pings against every active VPN node, with
// symmetric flap-suppression thresholds.
//
// Why this lives next to ExpiryChecker/ReferralCron: it is another ticker
// loop owned by cmd/worker, NOT a goroutine in cmd/admin. The bot crashing
// must not stop scheduled jobs (AGENTS.md §5), and the health checker is
// a scheduled job.
//
// The transport-blast-radius invariant from AGENTS.md applies: this worker
// does NOT hold a domain.TransportClient directly. Pings go through
// transport.ProvisioningService.PingNode (the §0.1 wrapper). If you find
// yourself wanting to inject TransportClient here, stop and add a method
// to ProvisioningService instead.
package worker

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/metrics"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

const (
	// healthCheckInterval is the cadence at which every active node is
	// pinged. 60 seconds keeps the "node went down" detection window
	// tight without blasting the panel fleet. No jitter — single instance,
	// no fleet alignment to defend against.
	healthCheckInterval = 60 * time.Second

	// flapThreshold is the number of consecutive same-result ticks required
	// to flip a node's stored HealthStatus. Symmetric for both directions:
	// 3 consecutive failures to mark Down, 3 consecutive successes to mark
	// Healthy. Prevents a single network blip from triggering an alert.
	flapThreshold = 3
)

// nodeProber is the subset of transport.ProvisioningService the health
// checker needs. Holding it as an interface lets tests stub a single
// method; *transport.ProvisioningService satisfies it implicitly.
type nodeProber interface {
	PingNode(ctx context.Context, marzbanURL string) error
}

// HealthChecker drives per-node reachability probes on a ticker.
type HealthChecker struct {
	nodeRepo domain.VPNNodeRepository
	provSvc  nodeProber
	metrics  *metrics.Metrics
	logger   zerolog.Logger
	done     chan struct{}
	wg       sync.WaitGroup

	// failures and successes track consecutive same-result counts per node.
	// Symmetric thresholds prevent flapping in BOTH directions. The maps
	// are in-memory and per-process; worker restarts reset the counters
	// to 0 — acceptable, restart noise is far less common than steady state.
	failures  map[uuid.UUID]int
	successes map[uuid.UUID]int
}

// NewHealthChecker wires a HealthChecker. metrics may be nil in tests;
// production wiring always passes a non-nil *metrics.Metrics so the
// vpn_node_health_status gauge reflects the latest probe result.
func NewHealthChecker(
	nodeRepo domain.VPNNodeRepository,
	provSvc *transport.ProvisioningService,
	m *metrics.Metrics,
	logger zerolog.Logger,
) *HealthChecker {
	return &HealthChecker{
		nodeRepo:  nodeRepo,
		provSvc:   provSvc,
		metrics:   m,
		logger:    logger.With().Str("component", "worker.health").Logger(),
		done:      make(chan struct{}),
		failures:  make(map[uuid.UUID]int),
		successes: make(map[uuid.UUID]int),
	}
}

// Start spawns the loop goroutine and returns. Same shape as ExpiryChecker.
func (w *HealthChecker) Start() {
	w.wg.Add(1)
	go runLoop(w.done, &w.wg, healthCheckInterval, 0, func() {
		w.runOnce(context.Background())
	})
	w.logger.Info().Msg("health checker started")
}

// Stop signals shutdown and blocks until the loop exits.
func (w *HealthChecker) Stop() {
	close(w.done)
	w.wg.Wait()
	w.logger.Info().Msg("health checker stopped")
}

// runOnce executes a single tick: list active nodes, ping each, update the
// flap counters, and persist a HealthStatus change when the symmetric
// threshold is crossed.
//
// Counter writes go through nodeRepo.UpdateHealth; the gauge writes go
// through metrics.NodeHealthStatus directly. Both are updated EVERY tick
// regardless of whether the threshold was crossed — the gauge reflects
// "what we observed right now", not "the persisted state".
//
// HealthCheckerRuns counter is incremented at the end of the tick — same
// "not in a defer" policy as ExpiryChecker.
func (w *HealthChecker) runOnce(ctx context.Context) {
	nodes, err := w.nodeRepo.ListActive(ctx)
	if err != nil {
		w.logger.Error().Err(err).Msg("list active nodes")
		if w.metrics != nil {
			w.metrics.HealthCheckerRuns.WithLabelValues("error").Inc()
		}
		return
	}
	for _, node := range nodes {
		w.probe(ctx, node)
	}
	if w.metrics != nil {
		w.metrics.HealthCheckerRuns.WithLabelValues("success").Inc()
	}
}

// probe handles one (Ping → counters → conditional UpdateHealth + gauge)
// sequence for a single node. Pulled out so the loop body in runOnce
// stays readable.
func (w *HealthChecker) probe(ctx context.Context, node *domain.VPNNode) {
	err := w.provSvc.PingNode(ctx, node.MarzbanURL)
	now := time.Now().UTC()

	if err == nil {
		// Success path: reset the failure counter, bump the success counter,
		// flip to Healthy if we've crossed the threshold AND the persisted
		// status is not already Healthy.
		w.failures[node.ID] = 0
		w.successes[node.ID]++
		if w.metrics != nil {
			w.metrics.NodeHealthStatus.WithLabelValues(node.Name).Set(1)
		}
		if w.successes[node.ID] >= flapThreshold && node.HealthStatus != domain.HealthStatusHealthy {
			if err := w.nodeRepo.UpdateHealth(ctx, node.ID, domain.HealthStatusHealthy, now); err != nil {
				w.logger.Warn().Err(err).Str("node", node.Name).Msg("persist healthy transition")
				return
			}
			w.logger.Info().Str("node", node.Name).Msg("node flipped to healthy")
			w.successes[node.ID] = 0
		}
		return
	}

	// Failure path: mirror image of success.
	w.successes[node.ID] = 0
	w.failures[node.ID]++
	if w.metrics != nil {
		w.metrics.NodeHealthStatus.WithLabelValues(node.Name).Set(0)
	}
	if w.failures[node.ID] >= flapThreshold && node.HealthStatus != domain.HealthStatusDown {
		if upErr := w.nodeRepo.UpdateHealth(ctx, node.ID, domain.HealthStatusDown, now); upErr != nil {
			w.logger.Warn().Err(upErr).Str("node", node.Name).Msg("persist down transition")
			return
		}
		w.logger.Warn().Err(err).Str("node", node.Name).Msg("node flipped to down")
		w.failures[node.ID] = 0
	}
}
