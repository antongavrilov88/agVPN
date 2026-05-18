// Package billing: StripeService unit tests.
//
// We inject seams for session creation, signature verification, the
// subscription creator, and the transactor — no Stripe global state, no DB,
// no network. The webhook idempotency test is the load-bearing one: it pins
// the Record → CreateFromPayment ordering inside a single tx and asserts
// the duplicate-delivery contract.
package billing

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stripe/stripe-go/v82"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
)

// passthroughTransactor invokes fn(ctx) directly. The Stripe tests don't
// need to assert on commit vs rollback semantics — they assert on observable
// side effects (Record called once, CreateFromPayment called once). The
// transactor's job here is just to thread ctx into fn.
type passthroughTransactor struct{}

func (passthroughTransactor) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// trackingTransactor records whether fn returned an error (i.e. the tx would
// have rolled back) so a single test can assert on "Record was committed
// only if the tx succeeded".
type trackingTransactor struct {
	lastFnErr error
	callCount int32
}

func (t *trackingTransactor) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	atomic.AddInt32(&t.callCount, 1)
	t.lastFnErr = fn(ctx)
	return t.lastFnErr
}

// fakeSubCreator counts CreateFromPayment invocations and lets tests inject
// the return value (or an error). Only used in the Stripe tests.
type fakeSubCreator struct {
	calls      int32
	lastUserID uuid.UUID
	lastPlanID string
	lastRef    string
	err        error
}

func (f *fakeSubCreator) CreateFromPayment(_ context.Context, userID uuid.UUID, planID string, _ domain.PaymentProvider, paymentRef string) (*domain.Subscription, error) {
	atomic.AddInt32(&f.calls, 1)
	f.lastUserID = userID
	f.lastPlanID = planID
	f.lastRef = paymentRef
	if f.err != nil {
		return nil, f.err
	}
	return &domain.Subscription{ID: uuid.New(), UserID: userID, PlanID: planID}, nil
}

// stripeFixture wires a StripeService entirely out of seams so each test
// controls every call site.
type stripeFixture struct {
	svc        *StripeService
	subCreator *fakeSubCreator
	eventRepo  *mocks.PaymentEventRepository
	tx         *trackingTransactor
}

func newStripeFixture(t *testing.T) *stripeFixture {
	t.Helper()
	subCreator := &fakeSubCreator{}
	eventRepo := &mocks.PaymentEventRepository{}
	tx := &trackingTransactor{}
	svc := &StripeService{
		secretKey:     "sk_test",
		webhookSecret: "whsec_test",
		botUsername:   "agvpn_test_bot",
		subSvc:        subCreator,
		eventRepo:     eventRepo,
		transactor:    tx,
		logger:        zerolog.Nop(),
		createSession: nil, // per-test
		verifyEvent:   nil, // per-test
	}
	return &stripeFixture{svc: svc, subCreator: subCreator, eventRepo: eventRepo, tx: tx}
}

// makeCheckoutSessionCompletedEvent builds a stripe.Event JSON-encoding a
// CheckoutSession with the given session ID and metadata. The verifier seam
// receives this directly (no real signature check).
func makeCheckoutSessionCompletedEvent(sessionID string, metadata map[string]string) stripe.Event {
	sess := stripe.CheckoutSession{ID: sessionID, Metadata: metadata}
	raw, _ := json.Marshal(sess)
	return stripe.Event{
		ID:   "evt_" + sessionID,
		Type: stripeCheckoutCompleted,
		Data: &stripe.EventData{Raw: raw},
	}
}

func TestCreateCheckoutSession_Success(t *testing.T) {
	fx := newStripeFixture(t)

	var captured *stripe.CheckoutSessionParams
	fx.svc.createSession = func(params *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		captured = params
		return &stripe.CheckoutSession{URL: "https://checkout.stripe.com/c/pay/cs_test_123"}, nil
	}

	userID := uuid.New()
	before := time.Now().Add(stripeCheckoutExpiryMins * time.Minute).Unix()
	got, err := fx.svc.CreateCheckoutSession(context.Background(), userID, "1m")
	after := time.Now().Add(stripeCheckoutExpiryMins * time.Minute).Unix()
	if err != nil {
		t.Fatalf("CreateCheckoutSession: %v", err)
	}
	if got != "https://checkout.stripe.com/c/pay/cs_test_123" {
		t.Errorf("session URL = %q", got)
	}
	if captured == nil {
		t.Fatal("createSession not called")
	}
	if captured.ExpiresAt == nil {
		t.Fatal("ExpiresAt not set")
	}
	if *captured.ExpiresAt < before || *captured.ExpiresAt > after+5 {
		// ±5s window absorbs slow CI runners between the two time.Now() calls.
		t.Errorf("ExpiresAt = %d, want within [%d, %d+5]", *captured.ExpiresAt, before, after)
	}
	if got, want := captured.Metadata["user_id"], userID.String(); got != want {
		t.Errorf("metadata user_id = %q, want %q", got, want)
	}
	if captured.Metadata["plan_id"] != "1m" {
		t.Errorf("metadata plan_id = %q", captured.Metadata["plan_id"])
	}
	if want := int64(PlanPriceCents["1m"]); captured.LineItems[0].PriceData.UnitAmount == nil || *captured.LineItems[0].PriceData.UnitAmount != want {
		t.Errorf("UnitAmount mismatch")
	}
}

func TestCreateCheckoutSession_UnknownPlan(t *testing.T) {
	fx := newStripeFixture(t)
	fx.svc.createSession = func(*stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		t.Fatal("createSession should not be called for unknown plan")
		return nil, nil
	}
	if _, err := fx.svc.CreateCheckoutSession(context.Background(), uuid.New(), "999m"); err == nil {
		t.Fatal("want error for unknown plan, got nil")
	}
}

func TestHandleWebhook_ValidEvent_CreatesSubscription(t *testing.T) {
	fx := newStripeFixture(t)
	fx.svc.transactor = passthroughTransactor{}

	userID := uuid.New()
	event := makeCheckoutSessionCompletedEvent("cs_test_abc", map[string]string{
		"user_id": userID.String(),
		"plan_id": "3m",
	})
	fx.svc.verifyEvent = func([]byte, string, string) (stripe.Event, error) { return event, nil }

	if err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig"); err != nil {
		t.Fatalf("HandleWebhook: %v", err)
	}
	if got := atomic.LoadInt32(&fx.subCreator.calls); got != 1 {
		t.Fatalf("CreateFromPayment calls = %d, want 1", got)
	}
	if fx.subCreator.lastUserID != userID {
		t.Errorf("userID = %s, want %s", fx.subCreator.lastUserID, userID)
	}
	if fx.subCreator.lastPlanID != "3m" {
		t.Errorf("planID = %s", fx.subCreator.lastPlanID)
	}
	if fx.subCreator.lastRef != "cs_test_abc" {
		t.Errorf("paymentRef = %s", fx.subCreator.lastRef)
	}
}

func TestHandleWebhook_InvalidSignature(t *testing.T) {
	fx := newStripeFixture(t)
	fx.svc.verifyEvent = func([]byte, string, string) (stripe.Event, error) {
		return stripe.Event{}, errors.New("signature mismatch")
	}
	err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig")
	if !errors.Is(err, domain.ErrWebhookSignature) {
		t.Fatalf("err = %v, want ErrWebhookSignature", err)
	}
	if atomic.LoadInt32(&fx.subCreator.calls) != 0 {
		t.Error("CreateFromPayment called despite signature failure")
	}
}

func TestHandleWebhook_Idempotent_RecordReturnsAlreadyExists(t *testing.T) {
	fx := newStripeFixture(t)
	fx.svc.transactor = passthroughTransactor{}

	userID := uuid.New()
	event := makeCheckoutSessionCompletedEvent("cs_dup_1", map[string]string{
		"user_id": userID.String(),
		"plan_id": "1m",
	})
	fx.svc.verifyEvent = func([]byte, string, string) (stripe.Event, error) { return event, nil }

	// First call: Record succeeds, CreateFromPayment runs.
	if err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig"); err != nil {
		t.Fatalf("first HandleWebhook: %v", err)
	}

	// Second call: Record returns ErrAlreadyExists (duplicate delivery).
	fx.eventRepo.RecordFn = func(context.Context, *domain.PaymentEvent) error {
		return domain.ErrAlreadyExists
	}
	if err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig"); err != nil {
		t.Fatalf("duplicate HandleWebhook: %v", err)
	}

	// CreateFromPayment must have been called EXACTLY once across both deliveries.
	if got := atomic.LoadInt32(&fx.subCreator.calls); got != 1 {
		t.Errorf("CreateFromPayment calls = %d, want 1 (duplicate webhook is a no-op)", got)
	}
}

func TestHandleWebhook_CreateFailureRollsBackEventRecord(t *testing.T) {
	fx := newStripeFixture(t)

	userID := uuid.New()
	event := makeCheckoutSessionCompletedEvent("cs_fail_1", map[string]string{
		"user_id": userID.String(),
		"plan_id": "6m",
	})
	fx.svc.verifyEvent = func([]byte, string, string) (stripe.Event, error) { return event, nil }

	var recordCalled int32
	fx.eventRepo.RecordFn = func(context.Context, *domain.PaymentEvent) error {
		atomic.AddInt32(&recordCalled, 1)
		return nil
	}
	subErr := errors.New("downstream sub creation blew up")
	fx.subCreator.err = subErr

	err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig")
	if err == nil || !strings.Contains(err.Error(), "downstream sub creation blew up") {
		t.Fatalf("err = %v, want wrap of subErr", err)
	}
	if atomic.LoadInt32(&recordCalled) != 1 {
		t.Errorf("Record calls = %d, want 1 (it ran before the failure)", recordCalled)
	}
	// trackingTransactor records the inner fn's return error → outer WithTx
	// surfaces it → real tx would roll back. The contract is: Record's row
	// is only persisted when the tx commits, and the tx commits only when fn
	// returns nil. Here fn returned an error → no commit → no persisted row.
	if fx.tx.lastFnErr == nil {
		t.Error("transactor saw nil fn error; expected propagation of subErr")
	}
}

func TestHandleWebhook_UnknownEventType(t *testing.T) {
	fx := newStripeFixture(t)
	fx.svc.transactor = passthroughTransactor{}

	other := stripe.Event{
		ID:   "evt_other",
		Type: "customer.created",
		Data: &stripe.EventData{Raw: []byte("{}")},
	}
	fx.svc.verifyEvent = func([]byte, string, string) (stripe.Event, error) { return other, nil }

	var recordCalled int32
	fx.eventRepo.RecordFn = func(context.Context, *domain.PaymentEvent) error {
		atomic.AddInt32(&recordCalled, 1)
		return nil
	}

	if err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig"); err != nil {
		t.Fatalf("HandleWebhook on unknown type: %v", err)
	}
	if atomic.LoadInt32(&recordCalled) != 0 {
		t.Error("Record called for unrelated event type")
	}
	if atomic.LoadInt32(&fx.subCreator.calls) != 0 {
		t.Error("CreateFromPayment called for unrelated event type")
	}
}

func TestHandleWebhook_MissingMetadata(t *testing.T) {
	fx := newStripeFixture(t)
	event := makeCheckoutSessionCompletedEvent("cs_no_meta", map[string]string{
		// user_id missing entirely.
		"plan_id": "1m",
	})
	fx.svc.verifyEvent = func([]byte, string, string) (stripe.Event, error) { return event, nil }

	if err := fx.svc.HandleWebhook(context.Background(), []byte("{}"), "sig"); err == nil {
		t.Fatal("want error for missing metadata, got nil")
	}
	if atomic.LoadInt32(&fx.subCreator.calls) != 0 {
		t.Error("CreateFromPayment called despite missing metadata")
	}
}
