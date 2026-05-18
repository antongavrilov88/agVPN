// Package billing: StripeService — one-time checkout sessions and webhook
// ingestion for the Stripe payment provider.
//
// Two methods:
//
//   - CreateCheckoutSession produces the URL the user opens in their browser.
//     We use Stripe Checkout in `payment` mode (one-time payment); the
//     service manages its own subscription state in Postgres, so Stripe
//     Subscriptions are deliberately NOT used.
//
//   - HandleWebhook ingests the checkout.session.completed callback. The
//     load-bearing invariant here is idempotency under Stripe's
//     at-least-once delivery: we wrap Record + CreateFromPayment in a
//     single transactor.WithTx, where the UNIQUE (provider, event_id)
//     constraint on payment_events is the lock. A duplicate webhook
//     re-runs Record, trips the constraint, and the handler returns nil
//     (no second subscription). The naive "IsProcessed → CreateFromPayment
//     → Record" ordering has a window between the check and the insert that
//     two webhook deliveries can both pass — do not reintroduce it.
package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"github.com/stripe/stripe-go/v82"
	"github.com/stripe/stripe-go/v82/checkout/session"
	"github.com/stripe/stripe-go/v82/webhook"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/pkg/config"
)

const (
	stripeProvider           = "stripe"
	stripeCheckoutCompleted  = "checkout.session.completed"
	stripeCheckoutExpiryMins = 30
	stripeCurrency           = "usd"
)

// stripeSessionCreator is the seam the service uses to create checkout
// sessions. The real implementation is session.New; tests substitute a stub.
// Keeping this as a typed function value (rather than mocking the whole
// package-level client) means we don't pay for Stripe's global SetBackend
// machinery in tests, and the test surface stays narrow.
type stripeSessionCreator func(params *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error)

// stripeEventVerifier mirrors webhook.ConstructEvent so tests can inject a
// pre-built stripe.Event without computing a valid signature.
type stripeEventVerifier func(payload []byte, signature, secret string) (stripe.Event, error)

// subscriptionCreator is the subset of SubscriptionService the payment
// services call. Holding it as an interface lets tests stub a single
// method without standing up the whole SubscriptionService dependency
// graph (provisioning, referrals, rewards, milestones).
// *SubscriptionService satisfies this implicitly via Go's structural typing.
type subscriptionCreator interface {
	CreateFromPayment(ctx context.Context, userID uuid.UUID, planID string, provider domain.PaymentProvider, paymentRef string) (*domain.Subscription, error)
}

// webhookOutcomeCounter is the metric-counter seam StripeService and
// BTCPayService both write through. Holding it as an interface (not the
// concrete prometheus type) keeps test wiring simple: tests pass nil, and
// the increment site short-circuits cleanly.
type webhookOutcomeCounter interface {
	WithLabelValues(lvs ...string) prometheus.Counter
}

// StripeService owns Stripe Checkout creation and webhook ingestion.
type StripeService struct {
	secretKey     string
	webhookSecret string
	botUsername   string
	subSvc        subscriptionCreator
	eventRepo     domain.PaymentEventRepository
	transactor    domain.Transactor
	logger        zerolog.Logger
	// webhookEvents may be nil in tests; production wires the
	// *metrics.Metrics.WebhookEvents CounterVec.
	webhookEvents webhookOutcomeCounter

	createSession stripeSessionCreator
	verifyEvent   stripeEventVerifier
}

// NewStripeService wires a StripeService. The Stripe SDK uses a package-level
// API key, so we set it here at construction time — services that share the
// process all talk to the same Stripe account.
//
// webhookEvents is allowed to be nil so tests can skip the metrics surface;
// production callers MUST pass m.WebhookEvents so success / duplicate /
// error are distinguishable by label.
func NewStripeService(
	cfg config.StripeConfig,
	botUsername string,
	subSvc *SubscriptionService,
	eventRepo domain.PaymentEventRepository,
	transactor domain.Transactor,
	webhookEvents *prometheus.CounterVec,
	logger zerolog.Logger,
) *StripeService {
	stripe.Key = cfg.SecretKey
	var counter webhookOutcomeCounter
	if webhookEvents != nil {
		counter = webhookEvents
	}
	return &StripeService{
		secretKey:     cfg.SecretKey,
		webhookSecret: cfg.WebhookSecret,
		botUsername:   botUsername,
		subSvc:        subSvc,
		eventRepo:     eventRepo,
		transactor:    transactor,
		logger:        logger.With().Str("component", "stripe").Logger(),
		webhookEvents: counter,
		createSession: session.New,
		verifyEvent:   webhook.ConstructEvent,
	}
}

// recordOutcome increments the WebhookEvents counter at the given status.
// Skips when no counter was injected (test wiring with nil). NOT a defer —
// per the Step 7 instrumentation note, a panic mid-flow must not be
// counted as success or error.
func (s *StripeService) recordOutcome(status string) {
	if s.webhookEvents == nil {
		return
	}
	s.webhookEvents.WithLabelValues(stripeProvider, status).Inc()
}

// CreateCheckoutSession returns the Stripe-hosted checkout URL for a plan.
// The session expires in 30 minutes (Stripe's minimum) to match the bot's
// payment-link copy — otherwise the bot is lying about the expiry window.
func (s *StripeService) CreateCheckoutSession(_ context.Context, userID uuid.UUID, planID string) (string, error) {
	cents, ok := PlanPriceCents[planID]
	if !ok {
		return "", fmt.Errorf("stripe: unknown plan %q", planID)
	}
	successURL := fmt.Sprintf("https://t.me/%s?start=payment_success", s.botUsername)
	cancelURL := fmt.Sprintf("https://t.me/%s?start=payment_cancel", s.botUsername)

	params := &stripe.CheckoutSessionParams{
		Mode: stripe.String(string(stripe.CheckoutSessionModePayment)),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
					Currency:   stripe.String(stripeCurrency),
					UnitAmount: stripe.Int64(cents),
					ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
						Name: stripe.String("agVPN — " + planID),
					},
				},
				Quantity: stripe.Int64(1),
			},
		},
		Metadata: map[string]string{
			"user_id": userID.String(),
			"plan_id": planID,
		},
		SuccessURL: stripe.String(successURL),
		CancelURL:  stripe.String(cancelURL),
		ExpiresAt:  stripe.Int64(time.Now().Add(stripeCheckoutExpiryMins * time.Minute).Unix()),
	}

	sess, err := s.createSession(params)
	if err != nil {
		return "", fmt.Errorf("stripe: create checkout session: %w", err)
	}
	return sess.URL, nil
}

// HandleWebhook verifies the Stripe signature, decodes the event, and (for
// checkout.session.completed) writes the payment_events row + creates the
// subscription in a single transaction.
//
// Error mapping for the HTTP layer (Part D):
//   - signature failure       → domain.ErrWebhookSignature (→ HTTP 400)
//   - anything else, non-nil  → fmt.Errorf'd                (→ HTTP 500)
//   - nil                     → 200; Stripe stops retrying
func (s *StripeService) HandleWebhook(ctx context.Context, payload []byte, signature string) error {
	event, err := s.verifyEvent(payload, signature, s.webhookSecret)
	if err != nil {
		s.recordOutcome("error")
		// Wrap, don't replace — debugging needs the underlying message,
		// caller branches on errors.Is(..., ErrWebhookSignature).
		return fmt.Errorf("stripe: verify signature: %w: %v", domain.ErrWebhookSignature, err)
	}

	if string(event.Type) != stripeCheckoutCompleted {
		// All other event types are ignored — Stripe fires many we don't
		// subscribe to. Returning nil makes them 200 OK no-ops. NOT
		// recorded as success because nothing was processed — events we
		// don't subscribe to aren't actionable for an operator.
		return nil
	}

	var sess stripe.CheckoutSession
	if err := json.Unmarshal(event.Data.Raw, &sess); err != nil {
		s.recordOutcome("error")
		return fmt.Errorf("stripe: unmarshal checkout session: %w", err)
	}

	userID, planID, err := extractStripeMetadata(sess.Metadata)
	if err != nil {
		s.recordOutcome("error")
		// Missing/malformed metadata is a hard error, NOT idempotent-success.
		// Returning nil here would tell Stripe "all good" while we silently
		// drop a payment. 500 makes Stripe retry; an operator alarms on the
		// repeated failures and digs in.
		s.logger.Error().Str("event_id", event.ID).Str("type", string(event.Type)).Err(err).Msg("invalid metadata")
		return fmt.Errorf("stripe: extract metadata: %w", err)
	}

	s.logger.Info().
		Str("event_id", event.ID).
		Str("session_id", sess.ID).
		Str("user_id", userID.String()).
		Str("plan_id", planID).
		Msg("processing checkout.session.completed")

	// outcome captures the status to record AFTER the tx completes (or
	// errors). Per the instrumentation note, we record explicitly at the
	// end, not via defer — a panic during the tx must not be counted.
	outcome := "error"
	txErr := s.transactor.WithTx(ctx, func(txCtx context.Context) error {
		recErr := s.eventRepo.Record(txCtx, &domain.PaymentEvent{
			Provider: stripeProvider,
			EventID:  sess.ID,
			UserID:   &userID,
			PlanID:   planID,
		})
		if errors.Is(recErr, domain.ErrAlreadyExists) {
			// Duplicate webhook — someone else already processed this
			// session. Idempotent no-op, NOT an error.
			s.logger.Info().Str("session_id", sess.ID).Msg("duplicate webhook, no-op")
			outcome = "duplicate"
			return nil
		}
		if recErr != nil {
			return fmt.Errorf("stripe: record event: %w", recErr)
		}

		if _, err := s.subSvc.CreateFromPayment(txCtx, userID, planID, domain.PaymentProviderStripe, sess.ID); err != nil {
			// Rolls back the Record above — Stripe's next retry will re-attempt
			// the whole flow cleanly because no event row was committed.
			return fmt.Errorf("stripe: create subscription: %w", err)
		}
		outcome = "success"
		return nil
	})
	s.recordOutcome(outcome)
	return txErr
}

// extractStripeMetadata pulls user_id (UUID) and plan_id from a Stripe
// Checkout session's metadata map. Both keys are required; we set them in
// CreateCheckoutSession, so missing/malformed values represent either a
// tampered session or a payment created outside our flow — neither is
// recoverable here.
func extractStripeMetadata(md map[string]string) (uuid.UUID, string, error) {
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
