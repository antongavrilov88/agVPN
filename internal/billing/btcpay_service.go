// Package billing: BTCPayService — invoice creation and webhook ingestion
// for the BTCPay Server payment provider.
//
// Two API calls against BTCPay's Greenfield API (v1):
//
//   - POST /api/v1/stores/{storeId}/invoices  → CreateInvoice
//   - GET  /api/v1/stores/{storeId}/invoices/{invoiceId} → fetched inside
//     HandleWebhook because BTCPay's webhook payload only carries
//     {type, invoiceId} — metadata supplied at invoice creation is NOT
//     echoed on the delivery, so we have to fetch it.
//
// We deliberately do NOT use the official BTCPay Go SDK — it's incomplete
// and not production-ready as of writing. A 10-second-timeout net/http
// client is sufficient; the same pattern is used by MarzbanClient.
//
// Webhook idempotency is the same Record → CreateFromPayment inside a single
// transactor.WithTx pattern as StripeService. See stripe_service.go for the
// full rationale; the key invariant is that any other ordering races.
//
// HMAC verification uses hmac.Equal for constant-time comparison. We
// lowercase the supplied signature header before the compare because
// hex.EncodeToString returns lowercase and some BTCPay versions ship a
// mixed-case signature — a correct HMAC would silently fail on byte
// equality without normalisation.
package billing

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/pkg/config"
)

const (
	btcpayProvider             = "btcpay"
	btcpayCurrency             = "USD"
	btcpayInvoiceSettledEvent  = "InvoiceSettled"
	btcpayCheckoutExpiryMins   = 30
	btcpayHTTPTimeout          = 10 * time.Second
	btcpaySigHeader            = "BTCPay-Sig" // Go canonicalises; matches BTCPAY-SIG on the wire.
	btcpaySigPrefix            = "sha256="
)

// BTCPayService owns BTCPay invoice creation and webhook ingestion.
type BTCPayService struct {
	baseURL       string
	apiKey        string
	storeID       string
	webhookSecret string
	botUsername   string
	httpClient    *http.Client
	subSvc        subscriptionCreator
	eventRepo     domain.PaymentEventRepository
	transactor    domain.Transactor
	logger        zerolog.Logger
	// webhookEvents may be nil in tests; production wires the
	// *metrics.Metrics.WebhookEvents CounterVec.
	webhookEvents webhookOutcomeCounter
}

// NewBTCPayService wires a BTCPayService. The webhookSecret comes from
// AdminConfig (a separate env var, BTCPAY_WEBHOOK_SECRET); BTCPayConfig
// only carries the API access credentials.
//
// webhookEvents is allowed to be nil so tests can skip the metrics surface;
// production callers MUST pass m.WebhookEvents so success / duplicate /
// error are distinguishable.
func NewBTCPayService(
	cfg config.BTCPayConfig,
	webhookSecret string,
	botUsername string,
	subSvc *SubscriptionService,
	eventRepo domain.PaymentEventRepository,
	transactor domain.Transactor,
	webhookEvents *prometheus.CounterVec,
	logger zerolog.Logger,
) *BTCPayService {
	var counter webhookOutcomeCounter
	if webhookEvents != nil {
		counter = webhookEvents
	}
	return &BTCPayService{
		baseURL:       strings.TrimRight(cfg.URL, "/"),
		apiKey:        cfg.APIKey,
		storeID:       cfg.StoreID,
		webhookSecret: webhookSecret,
		botUsername:   botUsername,
		httpClient:    &http.Client{Timeout: btcpayHTTPTimeout},
		subSvc:        subSvc,
		eventRepo:     eventRepo,
		transactor:    transactor,
		logger:        logger.With().Str("component", "btcpay").Logger(),
		webhookEvents: counter,
	}
}

// recordOutcome mirrors StripeService.recordOutcome — see the rationale
// note there for why this is NOT a defer.
func (s *BTCPayService) recordOutcome(status string) {
	if s.webhookEvents == nil {
		return
	}
	s.webhookEvents.WithLabelValues(btcpayProvider, status).Inc()
}

// btcpayInvoiceCreate is the request body for POST .../invoices. The fields
// are exactly what we send — BTCPay accepts additional fields but defining a
// typed struct keeps the field names checked and makes the wire format
// easy to read in test fixtures.
type btcpayInvoiceCreate struct {
	Amount   string            `json:"amount"`
	Currency string            `json:"currency"`
	Metadata map[string]string `json:"metadata"`
	Checkout btcpayCheckout    `json:"checkout"`
}

type btcpayCheckout struct {
	RedirectURL           string `json:"redirectURL"`
	RedirectAutomatically bool   `json:"redirectAutomatically"`
	ExpirationMinutes     int    `json:"expirationMinutes"`
}

// btcpayInvoiceResponse mirrors only the fields we consume on the response —
// checkout URL on create, metadata on the GET-by-id call inside the webhook.
type btcpayInvoiceResponse struct {
	ID           string            `json:"id"`
	CheckoutLink string            `json:"checkoutLink"`
	Status       string            `json:"status"`
	Metadata     map[string]string `json:"metadata"`
}

// btcpayWebhookPayload is the on-the-wire webhook event. BTCPay only sends
// {type, invoiceId, deliveryId, webhookId, storeId, ...} — notably NOT the
// invoice metadata. We fetch the invoice via GET to pick up metadata.
type btcpayWebhookPayload struct {
	Type      string `json:"type"`
	InvoiceID string `json:"invoiceId"`
}

// CreateInvoice returns the BTCPay checkout URL for a plan.
//
// The integer-division-to-string conversion in this function is the ONLY
// place money touches anything but int64 cents. We do NOT use floats here:
// `cents/100` + `cents%100` are both integer operations, formatted via %d.
// Stays compliant with the int64-cents project rule (AGENTS.md §5).
func (s *BTCPayService) CreateInvoice(ctx context.Context, userID uuid.UUID, planID string) (string, error) {
	cents, ok := PlanPriceCents[planID]
	if !ok {
		return "", fmt.Errorf("btcpay: unknown plan %q", planID)
	}
	amount := fmt.Sprintf("%d.%02d", cents/100, cents%100)
	redirectURL := fmt.Sprintf("https://t.me/%s?start=payment_success", s.botUsername)

	reqBody := btcpayInvoiceCreate{
		Amount:   amount,
		Currency: btcpayCurrency,
		Metadata: map[string]string{
			"user_id": userID.String(),
			"plan_id": planID,
		},
		Checkout: btcpayCheckout{
			RedirectURL:           redirectURL,
			RedirectAutomatically: true,
			ExpirationMinutes:     btcpayCheckoutExpiryMins,
		},
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("btcpay: marshal invoice request: %w", err)
	}

	url := fmt.Sprintf("%s/api/v1/stores/%s/invoices", s.baseURL, s.storeID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("btcpay: build invoice request: %w", err)
	}
	req.Header.Set("Authorization", "token "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("btcpay: invoice create transport: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("btcpay: invoice create returned %d: %s", resp.StatusCode, body)
	}

	var inv btcpayInvoiceResponse
	if err := json.NewDecoder(resp.Body).Decode(&inv); err != nil {
		return "", fmt.Errorf("btcpay: decode invoice response: %w", err)
	}
	if inv.CheckoutLink == "" {
		return "", fmt.Errorf("btcpay: invoice response has empty checkoutLink")
	}
	return inv.CheckoutLink, nil
}

// HandleWebhook verifies the BTCPay HMAC, decodes the {type, invoiceId}
// payload, fetches the invoice for its metadata (BTCPay does NOT echo it on
// the webhook), then runs the same Record → CreateFromPayment-in-one-tx
// pattern as Stripe.
func (s *BTCPayService) HandleWebhook(ctx context.Context, payload []byte, sigHeader string) error {
	if err := s.verifyHMAC(payload, sigHeader); err != nil {
		s.recordOutcome("error")
		return err // already wraps ErrWebhookSignature
	}

	var evt btcpayWebhookPayload
	if err := json.Unmarshal(payload, &evt); err != nil {
		s.recordOutcome("error")
		return fmt.Errorf("btcpay: unmarshal webhook: %w", err)
	}

	if evt.Type != btcpayInvoiceSettledEvent {
		// InvoiceCreated, InvoiceProcessing, InvoiceExpired, InvoiceInvalid,
		// InvoicePaymentSettled (per-payment), InvoiceReceivedPayment — none
		// of those should grant a subscription. Settlement is the gate.
		// Not counted: we don't subscribe to them and they aren't actionable.
		return nil
	}

	inv, err := s.fetchInvoice(ctx, evt.InvoiceID)
	if err != nil {
		s.recordOutcome("error")
		return fmt.Errorf("btcpay: fetch invoice %s: %w", evt.InvoiceID, err)
	}
	userID, planID, err := extractBTCPayMetadata(inv.Metadata)
	if err != nil {
		s.recordOutcome("error")
		s.logger.Error().Str("invoice_id", evt.InvoiceID).Err(err).Msg("invalid metadata")
		return fmt.Errorf("btcpay: extract metadata: %w", err)
	}

	s.logger.Info().
		Str("invoice_id", evt.InvoiceID).
		Str("user_id", userID.String()).
		Str("plan_id", planID).
		Msg("processing InvoiceSettled")

	outcome := "error"
	txErr := s.transactor.WithTx(ctx, func(txCtx context.Context) error {
		recErr := s.eventRepo.Record(txCtx, &domain.PaymentEvent{
			Provider: btcpayProvider,
			EventID:  evt.InvoiceID,
			UserID:   &userID,
			PlanID:   planID,
		})
		if errors.Is(recErr, domain.ErrAlreadyExists) {
			s.logger.Info().Str("invoice_id", evt.InvoiceID).Msg("duplicate webhook, no-op")
			outcome = "duplicate"
			return nil
		}
		if recErr != nil {
			return fmt.Errorf("btcpay: record event: %w", recErr)
		}
		if _, err := s.subSvc.CreateFromPayment(txCtx, userID, planID, domain.PaymentProviderBTCPay, evt.InvoiceID); err != nil {
			return fmt.Errorf("btcpay: create subscription: %w", err)
		}
		outcome = "success"
		return nil
	})
	s.recordOutcome(outcome)
	return txErr
}

// verifyHMAC checks the BTCPay-Sig header against an HMAC-SHA256 of the
// payload using the webhook secret. Both sides are lowercased before
// hmac.Equal because BTCPay versions have varied on signature case while
// hex.EncodeToString always produces lowercase — without normalisation a
// correct HMAC may fail bytes-equal on a case mismatch.
func (s *BTCPayService) verifyHMAC(payload []byte, sigHeader string) error {
	mac := hmac.New(sha256.New, []byte(s.webhookSecret))
	mac.Write(payload)
	expected := btcpaySigPrefix + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(strings.ToLower(expected)), []byte(strings.ToLower(sigHeader))) {
		return fmt.Errorf("btcpay: %w", domain.ErrWebhookSignature)
	}
	return nil
}

// fetchInvoice retrieves a single invoice by ID. The webhook payload does
// not echo metadata, so we use this to pick up user_id / plan_id.
func (s *BTCPayService) fetchInvoice(ctx context.Context, invoiceID string) (*btcpayInvoiceResponse, error) {
	url := fmt.Sprintf("%s/api/v1/stores/%s/invoices/%s", s.baseURL, s.storeID, invoiceID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "token "+s.apiKey)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("transport: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, body)
	}
	var inv btcpayInvoiceResponse
	if err := json.NewDecoder(resp.Body).Decode(&inv); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &inv, nil
}

func extractBTCPayMetadata(md map[string]string) (uuid.UUID, string, error) {
	userIDStr, ok := md["user_id"]
	if !ok || userIDStr == "" {
		return uuid.Nil, "", fmt.Errorf("missing user_id metadata")
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("parse user_id %q: %w", userIDStr, err)
	}
	planID, ok := md["plan_id"]
	if !ok || planID == "" {
		return uuid.Nil, "", fmt.Errorf("missing plan_id metadata")
	}
	return userID, planID, nil
}
