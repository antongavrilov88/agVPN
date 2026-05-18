// Package webhook: HTTP edge for payment-provider callbacks.
//
// Lives behind cmd/admin. Two route-level concerns we want to keep separate
// going forward:
//
//   - /health and /webhooks/* are PUBLIC: webhooks authenticate via payload
//     signature (Stripe-Signature, BTCPay-Sig), not transport-level auth.
//   - Future /admin/* routes will be operator-only and gate on auth
//     middleware. The split is documented in AGENTS.md so a future
//     contributor doesn't accidentally add unauthenticated /admin/* routes.
//
// The handler body is intentionally small. All payment-provider knowledge
// (signature verification, idempotency, subscription writes) lives in the
// billing.StripeService / BTCPayService — this layer maps HTTP request →
// service call → HTTP response, and nothing more.
package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// maxBodyBytes caps the size of inbound webhook payloads. Stripe and BTCPay
// both stay well under this; the limit prevents memory exhaustion from a
// hostile or buggy client that opens a connection and streams indefinitely.
// LimitReader silently truncates rather than rejecting — the load-bearing
// rejection is the signature verification, which fails on a truncated body.
const maxBodyBytes = 65536

const (
	stripeSigHeader = "Stripe-Signature"
	btcpaySigHeader = "BTCPay-Sig"
)

// stripeHandler is the subset of billing.StripeService the HTTP layer uses.
// Holding it as an interface lets webhook tests stub a single method.
type stripeHandler interface {
	HandleWebhook(ctx context.Context, payload []byte, signature string) error
}

// btcpayHandler mirrors stripeHandler for BTCPay.
type btcpayHandler interface {
	HandleWebhook(ctx context.Context, payload []byte, sigHeader string) error
}

// Server is the public HTTP edge for cmd/admin. Construction is one-shot;
// Start spawns the listener goroutine; Stop drains gracefully via
// http.Server.Shutdown.
type Server struct {
	port   int
	stripe stripeHandler
	btcpay btcpayHandler
	logger zerolog.Logger
	srv    *http.Server
}

// New constructs the Server. It does NOT bind a port — Start does that.
func New(port int, stripe *billing.StripeService, btcpay *billing.BTCPayService, logger zerolog.Logger) *Server {
	return &Server{
		port:   port,
		stripe: stripe,
		btcpay: btcpay,
		logger: logger.With().Str("component", "webhook").Logger(),
	}
}

// Start binds the listener on a goroutine and returns immediately. Errors
// from ListenAndServe surface via the logger; callers detect "server died"
// by the process exiting on signal handling, not by this return value.
func (s *Server) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/webhooks/stripe", s.handleStripeWebhook)
	mux.HandleFunc("/webhooks/btcpay", s.handleBTCPayWebhook)

	s.srv = &http.Server{
		Addr:              ":" + strconv.Itoa(s.port),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := s.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error().Err(err).Msg("listen and serve")
		}
	}()
	s.logger.Info().Int("port", s.port).Msg("webhook server started")
	return nil
}

// Stop drains in-flight requests and returns when shutdown is complete.
// The caller controls the drain budget via the supplied context.
func (s *Server) Stop(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	if err := s.srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("webhook: shutdown: %w", err)
	}
	return nil
}

// handleHealth is intentionally trivial — body matches what k8s/load
// balancers expect, no business logic.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleStripeWebhook reads the body (capped), reads the signature header,
// delegates to billing.StripeService.HandleWebhook, and maps the error to
// an HTTP status. ErrWebhookSignature → 400 so Stripe stops retrying;
// anything else → 500 so Stripe retries.
func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		s.logger.Warn().Err(err).Msg("read stripe body")
		writeError(w, http.StatusBadRequest, "read body")
		return
	}
	sig := r.Header.Get(stripeSigHeader)
	if err := s.stripe.HandleWebhook(r.Context(), body, sig); err != nil {
		s.mapAndWriteError(w, "stripe", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleBTCPayWebhook mirrors handleStripeWebhook against the BTCPay
// signature header.
func (s *Server) handleBTCPayWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		s.logger.Warn().Err(err).Msg("read btcpay body")
		writeError(w, http.StatusBadRequest, "read body")
		return
	}
	sig := r.Header.Get(btcpaySigHeader)
	if err := s.btcpay.HandleWebhook(r.Context(), body, sig); err != nil {
		s.mapAndWriteError(w, "btcpay", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// mapAndWriteError centralises the ErrWebhookSignature → 400 / everything
// else → 500 mapping. We log the underlying error but expose only the
// generic provider name to the client — webhook callers shouldn't see our
// internal error strings.
func (s *Server) mapAndWriteError(w http.ResponseWriter, provider string, err error) {
	if errors.Is(err, domain.ErrWebhookSignature) {
		s.logger.Warn().Str("provider", provider).Msg("invalid webhook signature")
		writeError(w, http.StatusBadRequest, "invalid signature")
		return
	}
	s.logger.Error().Err(err).Str("provider", provider).Msg("webhook processing")
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
