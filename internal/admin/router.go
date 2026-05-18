// Unified router for cmd/admin. Folds webhooks + health + metrics + admin
// behind one http.ServeMux. The Go 1.22 method+path pattern syntax supports
// {id}-style path parameters natively, so no external router dep.
//
// Auth split is route-pattern-driven:
//   - /admin/*       → RequireAPIKey
//   - /webhooks/*    → public (Stripe/BTCPay sign their own payloads)
//   - /health        → public
//   - /metrics       → public; gated at the network layer for prod
//
// requestLogger wraps EVERYTHING except /metrics — webhooks are the
// loudest, most failure-prone routes; losing method/path/status/duration
// there is exactly the visibility we need. /metrics is excluded because
// Prometheus scrapes it every 15s and the log spam isn't useful.
package admin

import (
	"net/http"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/pkg/config"
)

// RouterDeps bundles every input NewRouter needs. Keeps the wiring call in
// cmd/admin/main.go a single literal rather than a long positional list.
type RouterDeps struct {
	Cfg             config.AdminConfig
	Logger          zerolog.Logger
	Handlers        *AdminHandlers
	WebhookHandlers *WebhookHandlers
	Metrics         http.Handler // promhttp handler from internal/metrics
}

// NewRouter builds the http.Handler. Construction is one-shot; the returned
// Handler is safe to mount under http.Server.
func NewRouter(deps RouterDeps) http.Handler {
	mux := http.NewServeMux()

	logged := requestLogger(deps.Logger)
	auth := RequireAPIKey(deps.Cfg.APIKey)

	// --- Public routes (signature/network-gated, logged) ---
	mux.Handle("POST /webhooks/stripe", logged(http.HandlerFunc(deps.WebhookHandlers.HandleStripe)))
	mux.Handle("POST /webhooks/btcpay", logged(http.HandlerFunc(deps.WebhookHandlers.HandleBTCPay)))
	mux.Handle("GET /health", logged(http.HandlerFunc(HandleHealth)))

	// /metrics is the deliberate carve-out from requestLogger: Prometheus
	// scrapes every 15s and the noise drowns out useful logs.
	mux.Handle("GET /metrics", deps.Metrics)

	// --- Admin routes (api-key + logged) ---
	// adminMW composes RequireAPIKey THEN requestLogger so the log line
	// includes the 401 status when auth fails.
	adminMW := func(h http.HandlerFunc) http.Handler {
		return logged(auth(http.HandlerFunc(h)))
	}

	mux.Handle("GET /admin/users", adminMW(deps.Handlers.ListUsers))
	mux.Handle("GET /admin/users/{id}", adminMW(deps.Handlers.GetUser))
	mux.Handle("DELETE /admin/users/{id}", adminMW(deps.Handlers.DeleteUser))

	mux.Handle("GET /admin/subscriptions", adminMW(deps.Handlers.ListSubscriptions))
	mux.Handle("POST /admin/subscriptions/grant", adminMW(deps.Handlers.GrantSubscription))

	mux.Handle("GET /admin/nodes", adminMW(deps.Handlers.ListNodes))
	mux.Handle("POST /admin/nodes", adminMW(deps.Handlers.CreateNode))
	mux.Handle("PUT /admin/nodes/{id}/active", adminMW(deps.Handlers.SetNodeActive))
	mux.Handle("DELETE /admin/nodes/{id}", adminMW(deps.Handlers.DeleteNode))

	mux.Handle("GET /admin/promo-codes", adminMW(deps.Handlers.ListPromoCodes))
	mux.Handle("POST /admin/promo-codes", adminMW(deps.Handlers.CreatePromoCode))
	mux.Handle("DELETE /admin/promo-codes/{id}", adminMW(deps.Handlers.DeletePromoCode))

	mux.Handle("GET /admin/stats", adminMW(deps.Handlers.GetStats))

	return mux
}
