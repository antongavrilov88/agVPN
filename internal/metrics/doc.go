// Package metrics: Prometheus collectors + the HTTP handler that serves
// /metrics, plus the SubscriptionGaugeRefresher that keeps the
// ActiveSubscriptions gauge fresh on its own 30-second ticker.
//
// Two design invariants pinned by tests in this package:
//
//   - Custom registry, NOT the package-global prometheus default. The
//     default global auto-registers Go runtime collectors (go_goroutines,
//     go_memstats_*) and pollutes test snapshots — fine for one-off apps,
//     wrong for a service whose /metrics output is regex-asserted in CI.
//     TestMetrics_CustomRegistry_NoRuntimeCollectors fails if anyone
//     "fixes" this back to the default registry.
//
//   - ActiveSubscriptions is refreshed by its own 30-second ticker, NOT by
//     piggybacking on ExpiryChecker's hourly sweep. Tying the gauge to the
//     expiry sweep would give a 60-minute staleness window — too long for
//     a "right now" status board.
package metrics
