// Metrics tests pin three load-bearing properties:
//   - WebhookEvents counter increments are visible at /metrics.
//   - NodeHealthStatus gauge transitions are visible at /metrics.
//   - The scoped registry does NOT include Go runtime collectors — if anyone
//     switches to prometheus.DefaultRegisterer this test fails immediately.
package metrics

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// TestMetrics_WebhookEventCounter increments stripe-success twice, scrapes,
// regexes for vpn_webhook_events_total{provider="stripe",status="success"} 2.
func TestMetrics_WebhookEventCounter(t *testing.T) {
	m := New()
	m.WebhookEvents.WithLabelValues("stripe", "success").Inc()
	m.WebhookEvents.WithLabelValues("stripe", "success").Inc()

	body := scrape(t, m)
	// Label order is alphabetical in the Prometheus text format.
	want := regexp.MustCompile(`vpn_webhook_events_total\{provider="stripe",status="success"\} 2`)
	if !want.MatchString(body) {
		t.Errorf("counter not visible in /metrics output:\n%s", body)
	}
}

// TestMetrics_NodeHealthGauge_Transitions sets a node up, then down. Both
// reads should reflect the latest Set call.
func TestMetrics_NodeHealthGauge_Transitions(t *testing.T) {
	m := New()
	m.NodeHealthStatus.WithLabelValues("DE-1").Set(1)
	if !regexp.MustCompile(`vpn_node_health_status\{node="DE-1"\} 1`).MatchString(scrape(t, m)) {
		t.Fatal("expected healthy=1 transition")
	}
	m.NodeHealthStatus.WithLabelValues("DE-1").Set(0)
	if !regexp.MustCompile(`vpn_node_health_status\{node="DE-1"\} 0`).MatchString(scrape(t, m)) {
		t.Fatal("expected down=0 transition")
	}
}

// TestMetrics_CustomRegistry_NoRuntimeCollectors pins the scoped-registry
// invariant. The default prometheus registry auto-registers go_goroutines /
// go_memstats_* — if anyone replaces NewRegistry() with the global default,
// this test catches it.
func TestMetrics_CustomRegistry_NoRuntimeCollectors(t *testing.T) {
	m := New()
	body := scrape(t, m)
	for _, forbidden := range []string{"go_goroutines", "go_memstats_", "process_cpu_seconds_total"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("scoped registry leaked runtime collector %q:\n%s", forbidden, body)
		}
	}
}

// scrape calls the metrics handler and returns the response body.
func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/metrics", nil)
	m.Handler().ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("metrics handler status: %d", rr.Code)
	}
	return rr.Body.String()
}
