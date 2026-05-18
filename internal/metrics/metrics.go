// Prometheus metrics container. See doc.go for the two design invariants
// (custom registry + dedicated gauge refresh ticker).
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// metricNamespace prefixes every collector name so /metrics output can be
// filtered without depending on each metric's name fingerprint.
const metricNamespace = "vpn"

// Metrics is the bundle every instrumentation site references. Constructors
// in cmd/admin and cmd/worker build one and pass it around — no global state.
type Metrics struct {
	// ActiveSubscriptions reflects the count of subscriptions with
	// status='active' right now. Refreshed by SubscriptionGaugeRefresher
	// every 30 seconds — NOT by the hourly expiry sweep (see doc.go).
	ActiveSubscriptions prometheus.Gauge

	// WebhookEvents counts inbound payment webhook deliveries. The status
	// label distinguishes success / duplicate / error so the alert rules
	// can fire on error spikes without paging on routine duplicates.
	WebhookEvents *prometheus.CounterVec

	// NodeHealthStatus is 1 when the node is currently flagged Healthy, 0
	// when Down. Labelled by node name (not id) so dashboards stay readable.
	NodeHealthStatus *prometheus.GaugeVec

	// BotHandlerDuration is observed per Telegram handler at the
	// registration site in internal/bot/bot.go (see Step 7 design note).
	// Instrumenting in middleware would lose the handler label — telebot
	// resolves handler identity AFTER the middleware chain.
	BotHandlerDuration *prometheus.HistogramVec

	// Per-worker tick counters. The status label is success | error.
	ExpiryCheckerRuns *prometheus.CounterVec
	ReferralCronRuns  *prometheus.CounterVec
	HealthCheckerRuns *prometheus.CounterVec

	// Registry is the scoped registry every collector is registered against.
	// Exposed so callers (and tests) can build a promhttp handler from the
	// same registry that the collectors live in.
	Registry *prometheus.Registry
}

// New builds a Metrics with all collectors registered against a fresh
// prometheus.NewRegistry. Deliberately NOT prometheus.DefaultRegisterer
// (see doc.go for the test-isolation rationale).
func New() *Metrics {
	reg := prometheus.NewRegistry()

	m := &Metrics{
		Registry: reg,
		ActiveSubscriptions: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: metricNamespace,
			Name:      "active_subscriptions",
			Help:      "Number of subscriptions with status='active' as of the most recent refresh tick.",
		}),
		WebhookEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricNamespace,
			Name:      "webhook_events_total",
			Help:      "Inbound payment webhook deliveries by provider and processing status.",
		}, []string{"provider", "status"}),
		NodeHealthStatus: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: metricNamespace,
			Name:      "node_health_status",
			Help:      "Per-node health: 1=healthy, 0=down.",
		}, []string{"node"}),
		BotHandlerDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: metricNamespace,
			Name:      "bot_handler_duration_seconds",
			Help:      "Telegram handler execution time, observed at the registration site.",
			Buckets:   prometheus.DefBuckets,
		}, []string{"handler"}),
		ExpiryCheckerRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricNamespace,
			Name:      "expiry_checker_runs_total",
			Help:      "Expiry checker tick results.",
		}, []string{"status"}),
		ReferralCronRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricNamespace,
			Name:      "referral_cron_runs_total",
			Help:      "Referral cron tick results.",
		}, []string{"status"}),
		HealthCheckerRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: metricNamespace,
			Name:      "health_checker_runs_total",
			Help:      "Health checker tick results.",
		}, []string{"status"}),
	}

	// scoped registry — see Step 7 design note
	reg.MustRegister(
		m.ActiveSubscriptions,
		m.WebhookEvents,
		m.NodeHealthStatus,
		m.BotHandlerDuration,
		m.ExpiryCheckerRuns,
		m.ReferralCronRuns,
		m.HealthCheckerRuns,
	)
	return m
}

// Handler returns the http.Handler that serves the scoped registry. The
// HandlerOpts.Registry field also instruments the /metrics endpoint
// itself (handler-internal errors land in the same registry).
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{
		Registry:      m.Registry,
		ErrorHandling: promhttp.ContinueOnError,
	})
}
