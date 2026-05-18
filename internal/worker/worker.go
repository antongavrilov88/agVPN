// Package worker hosts the long-running ticker loops that drive the
// scheduled side of the service:
//
//   - ExpiryChecker: sweeps active subscriptions whose ends_at has passed,
//     transitions them to Expired, and deprovisions the user on Marzban.
//   - ReferralCron: fires the monthly recurring drip across every
//     referrer with at least one converted referral.
//
// Workers belong here, NOT as goroutines in cmd/bot — the bot crashing must
// not stop scheduled jobs. Each worker is a ticker loop with a
// `done chan struct{}` shutdown rather than a context.WithCancel; the two
// have the same effect at this scale, but the channel is what every other
// long-running thing in this codebase uses and matches AGENTS.md's pattern.
//
// Between items within one tick, the loops do a non-blocking
// `select { case <-w.done: return; default: }` so a shutdown signal
// preempts a long work list rather than waiting for it to drain.
package worker

import (
	"math/rand"
	"sync"
	"time"
)

// jittered returns base ± [0, spread). Adding jitter to ticker intervals
// prevents thundering-herd alignment when multiple worker instances run
// concurrently (which they shouldn't at the moment, but defence in depth
// — and zero cost when there's only one).
func jittered(base, spread time.Duration) time.Duration {
	if spread <= 0 {
		return base
	}
	delta := time.Duration(rand.Int63n(int64(spread)*2)) - spread
	d := base + delta
	if d <= 0 {
		// Pathological case: very small base + large spread. Round to
		// something workable rather than returning a negative duration that
		// time.NewTicker will panic on.
		return base
	}
	return d
}

// workerStopper is the interface every worker satisfies: Start spawns the
// loop goroutine, Stop signals shutdown and blocks until the goroutine
// exits. cmd/worker/main.go uses the type implicitly — there's no central
// registry, just one call per worker.
type workerStopper interface {
	Start()
	Stop()
}

// runOnceFn is the per-tick work function. Factored out so tests can call
// it directly without waiting on the ticker.
type runOnceFn func()

// runLoop is the shared ticker loop body. It re-jitters every tick (not
// just at startup) so the interval drift survives long-running processes.
// done is closed by Stop; the wg is decremented in defer so callers
// observe completion.
func runLoop(done <-chan struct{}, wg *sync.WaitGroup, base, spread time.Duration, run runOnceFn) {
	defer wg.Done()
	ticker := time.NewTicker(jittered(base, spread))
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			ticker.Reset(jittered(base, spread))
			run()
		}
	}
}
