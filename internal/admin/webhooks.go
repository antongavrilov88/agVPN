// Stripe + BTCPay webhook receivers, migrated out of the deleted
// internal/webhook package (Step 7 rolled everything behind a single
// router). The handlers themselves are unchanged in shape — read-body,
// read-signature, delegate to billing.<provider>Service, map error → status.
package admin

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// stripeHandler is the subset of billing.StripeService the HTTP layer uses.
// Holding it as an interface lets tests stub the single method.
type stripeHandler interface {
	HandleWebhook(ctx context.Context, payload []byte, signature string) error
}

// btcpayHandler mirrors stripeHandler for BTCPay.
type btcpayHandler interface {
	HandleWebhook(ctx context.Context, payload []byte, sigHeader string) error
}

// WebhookHandlers owns the Stripe + BTCPay receivers. Construction is
// one-shot; the methods are mounted on the router in NewRouter.
//
// Counter increments live INSIDE billing.{StripeService,BTCPayService}
// rather than here. That's how the three-way success / duplicate / error
// split survives: only the service can distinguish "duplicate webhook"
// (ErrAlreadyExists from Record, which the service swallows and returns
// nil for) from "first delivery, processed cleanly". The HTTP layer only
// sees nil-or-error.
type WebhookHandlers struct {
	stripe stripeHandler
	btcpay btcpayHandler
	logger zerolog.Logger
}

// NewWebhookHandlers wires the receivers.
func NewWebhookHandlers(
	stripe *billing.StripeService,
	btcpay *billing.BTCPayService,
	logger zerolog.Logger,
) *WebhookHandlers {
	return &WebhookHandlers{
		stripe: stripe,
		btcpay: btcpay,
		logger: logger.With().Str("component", "webhook").Logger(),
	}
}

// HandleStripe maps Stripe-Signature header → billing.StripeService.HandleWebhook.
//
// Error mapping:
//   - ErrWebhookSignature → 400 (Stripe sees 4xx, stops retrying — payload
//     is not authentic; retrying won't help).
//   - any other error    → 500 (Stripe retries; an operator notices the
//     spike via WebhookEvents{status="error"}).
//   - nil                → 200; Stripe stops retrying.
func (h *WebhookHandlers) HandleStripe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	// MaxBytesReader (not io.LimitReader) so oversize payloads return 413
	// rather than being truncated into a misleading signature failure.
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.logger.Warn().Str("provider", "stripe").Msg("body exceeds limit")
			writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
			return
		}
		h.logger.Warn().Err(err).Msg("read stripe body")
		writeError(w, http.StatusBadRequest, "read body")
		return
	}
	sig := r.Header.Get(stripeSigHeader)
	if err := h.stripe.HandleWebhook(r.Context(), body, sig); err != nil {
		h.mapAndWriteError(w, "stripe", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// HandleBTCPay mirrors HandleStripe against the BTCPay-Sig header.
func (h *WebhookHandlers) HandleBTCPay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.logger.Warn().Str("provider", "btcpay").Msg("body exceeds limit")
			writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
			return
		}
		h.logger.Warn().Err(err).Msg("read btcpay body")
		writeError(w, http.StatusBadRequest, "read body")
		return
	}
	sig := r.Header.Get(btcpaySigHeader)
	if err := h.btcpay.HandleWebhook(r.Context(), body, sig); err != nil {
		h.mapAndWriteError(w, "btcpay", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// mapAndWriteError centralises the ErrWebhookSignature → 400 / everything
// else → 500 mapping. The underlying error is logged but never echoed to
// the client (provider-side debugging happens via deliveries, not bodies).
func (h *WebhookHandlers) mapAndWriteError(w http.ResponseWriter, provider string, err error) {
	if errors.Is(err, domain.ErrWebhookSignature) {
		h.logger.Warn().Str("provider", provider).Msg("invalid webhook signature")
		writeError(w, http.StatusBadRequest, "invalid signature")
		return
	}
	h.logger.Error().Err(err).Str("provider", provider).Msg("webhook processing")
	writeError(w, http.StatusInternalServerError, "internal error")
}

// HandleHealth is the public liveness check — trivial body matching what
// k8s/load balancers expect.
func HandleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
