// Package admin: the fourth coordinating tier alongside transport / bot /
// worker. Domain packages still do NOT import each other; the admin package
// composes services (billing, transport.ProvisioningService) and repositories
// to drive operator-facing endpoints.
//
// Layout:
//
//   - middleware.go — RequireAPIKey (Bearer auth, constant-time compare) and
//                     requestLogger (method/path/status/duration).
//   - handlers.go   — AdminHandlers: every /admin/* operation.
//   - webhooks.go   — Stripe/BTCPay webhook handlers, migrated out of the
//                     deleted internal/webhook package.
//   - router.go     — http.ServeMux wiring + auth-split for the unified
//                     /admin + /webhooks + /health + /metrics surface.
//   - http.go       — shared writeJSON / writeError / writeFieldError helpers.
//
// Design invariants (also recorded in AGENTS.md):
//   - /admin/* MUST be gated on RequireAPIKey; webhooks self-authenticate by
//     signature; /health and /metrics are public.
//   - Pagination: limit capped at 200, page >= 1, defaults applied.
//   - JSON-only response bodies; Content-Type is always set.
//   - 422 errors carry {error, field}; 4xx/5xx without a field carry {error}.
//   - PingNode goes through *transport.ProvisioningService, never
//     TransportClient directly (preserves the repo+transport invariant).
package admin
