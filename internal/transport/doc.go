// Package transport is the HTTP boundary of the service in both directions:
//
//   - Inbound: payment webhook handlers (Stripe, BTCPay), health probes, and
//     the admin API surface. Handlers are kept thin and delegate to the
//     domain packages.
//
//   - Outbound: typed clients for external panels (currently Marzban). These
//     implement port interfaces declared in internal/domain (e.g.
//     domain.TransportClient) so the domain stays panel-agnostic — this is
//     the Anti-Corruption Layer pattern.
//
// Either direction has the same brief: translate between domain types and
// over-the-wire JSON, and keep the foreign vocabulary contained here.
package transport
