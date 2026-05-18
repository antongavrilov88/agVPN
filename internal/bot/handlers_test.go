// Package bot tests for the command/callback handlers.
//
// Test composition matches the project's other service-layer tests
// (billing/service_test.go, identity/service_test.go): we spin up the
// real concrete services (UserService, PromoService, ReferralService,
// SubscriptionService, ProvisioningService) on top of the repository
// mocks from internal/domain/mocks. This catches integration bugs that
// a fully-mocked handler test would miss (e.g. a missed tx, a wrong
// error-mapping at a service seam), without needing Docker.
//
// Redis (for the UserCache and StateStore) is provided by miniredis in
// the test process — same pattern as identity/service_test.go.
package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	telebot "gopkg.in/telebot.v3"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
	"github.com/antongavrilov88/vpn-service/internal/identity"
	"github.com/antongavrilov88/vpn-service/internal/promotions"
	"github.com/antongavrilov88/vpn-service/internal/store"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

// handlerFixture wires the full service graph against repo mocks and an
// in-process miniredis. Tests mutate the exposed mock Fn fields to dictate
// behaviour, then call methods on `h`.
type handlerFixture struct {
	h *Handlers

	users     *mocks.UserRepository
	subs      *mocks.SubscriptionRepository
	promos    *mocks.PromoCodeRepository
	referrals *mocks.ReferralRepository
	rewards   *mocks.ReferralRewardRepository
	nodes     *mocks.VPNNodeRepository
	accounts  *mocks.VPNAccountRepository
	tc        *mocks.TransportClientMock

	mr     *miniredis.Miniredis
	rdb    *redis.Client
	stateS *StateStore
}

func newHandlerFixture(t *testing.T) *handlerFixture {
	t.Helper()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := store.NewUserCache(rdb)
	stateStore := NewStateStore(rdb)

	users := &mocks.UserRepository{}
	subs := &mocks.SubscriptionRepository{}
	promos := &mocks.PromoCodeRepository{}
	referrals := &mocks.ReferralRepository{}
	rewards := &mocks.ReferralRewardRepository{}
	nodes := &mocks.VPNNodeRepository{}
	accounts := &mocks.VPNAccountRepository{}
	tc := &mocks.TransportClientMock{}
	tx := &mocks.Transactor{}

	userSvc := identity.NewUserService(users, cache, referrals, promos, tx, zerolog.Nop())
	promoSvc := promotions.NewPromoService(promos, zerolog.Nop())
	referralSvc := promotions.NewReferralService(referrals, rewards, subs, tx, zerolog.Nop())
	prov := transport.NewProvisioningService(nodes, accounts, tc, zerolog.Nop())
	subSvc := billing.NewSubscriptionService(subs, prov, referrals, rewards, referralSvc, tx, zerolog.Nop())

	// stripeSvc/btcpaySvc are nil because none of the handler tests in this
	// file exercise HandlePayMethodCallback; the payment services are
	// dereferenced only inside that handler. A dedicated test for it would
	// stub them via the same interface seam pattern stripe_service_test.go
	// uses, or use real services with mock subscription/event repos.
	h := NewHandlers(userSvc, subSvc, promoSvc, referralSvc, prov, nil, nil, stateStore, zerolog.Nop())

	return &handlerFixture{
		h: h, users: users, subs: subs, promos: promos, referrals: referrals,
		rewards: rewards, nodes: nodes, accounts: accounts, tc: tc,
		mr: mr, rdb: rdb, stateS: stateStore,
	}
}

// senderCtx builds a fakeContext with a populated Sender + Chat + Message
// matching what telebot would pass in for a private-chat update. The
// optional payload mirrors `/start <payload>`.
func senderCtx(telegramID int64, username, text, payload string) *fakeContext {
	c := newFakeContext()
	c.sender = &telebot.User{ID: telegramID, Username: username}
	c.chat = &telebot.Chat{ID: telegramID, Type: telebot.ChatPrivate}
	c.message = &telebot.Message{
		Sender:  c.sender,
		Chat:    c.chat,
		Text:    text,
		Payload: payload,
	}
	c.text = text
	return c
}

// withBot attaches a Bot whose Me.Username is set — required by handlers
// that build share URLs from c.Bot().Me.Username.
func (c *fakeContext) withBot(t *testing.T, username string) *fakeContext {
	t.Helper()
	b, err := offlineBot(username)
	if err != nil {
		t.Fatalf("offlineBot: %v", err)
	}
	c.bot = b
	return c
}

// ---------------------------------------------------------------------------
// HandleStart
// ---------------------------------------------------------------------------

// TestHandleStart_NoReferral: a /start with no payload registers the user
// without a referral code and sends the standard welcome plus MainMenu.
func TestHandleStart_NoReferral(t *testing.T) {
	f := newHandlerFixture(t)
	f.users.GetByTelegramIDFn = func(context.Context, int64) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}
	createCalls := 0
	var lastRefCode string
	f.users.CreateFn = func(_ context.Context, u *domain.User) error {
		createCalls++
		u.ID = uuid.New()
		return nil
	}
	f.promos.GetByCodeFn = func(_ context.Context, code string) (*domain.PromoCode, error) {
		lastRefCode = code
		t.Errorf("promo lookup should not happen for empty payload, got code %q", code)
		return nil, nil
	}

	c := senderCtx(1001, "alice", "/start", "")
	if err := f.h.HandleStart(c); err != nil {
		t.Fatalf("HandleStart: %v", err)
	}
	if createCalls != 1 {
		t.Errorf("expected 1 user create, got %d", createCalls)
	}
	if lastRefCode != "" {
		t.Errorf("expected no referral lookup, got %q", lastRefCode)
	}
	if !c.sentAny(WelcomeMessage) {
		t.Errorf("expected WelcomeMessage in sends, got: %v", c.sentTexts())
	}
}

// TestHandleStart_WithValidReferral: a /start with a valid code creates
// the user, attaches the referral edge, and sends the referred-welcome.
func TestHandleStart_WithValidReferral(t *testing.T) {
	f := newHandlerFixture(t)
	referrerID := uuid.New()

	f.users.GetByTelegramIDFn = func(context.Context, int64) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}
	f.users.CreateFn = func(_ context.Context, u *domain.User) error {
		u.ID = uuid.New()
		return nil
	}
	f.promos.GetByCodeFn = func(_ context.Context, code string) (*domain.PromoCode, error) {
		if code != "REFCODE" {
			t.Errorf("looked up code %q, want REFCODE", code)
		}
		return &domain.PromoCode{ID: uuid.New(), Code: "REFCODE", CreatedByUserID: &referrerID}, nil
	}
	refCreates := 0
	f.referrals.CreateFn = func(context.Context, *domain.Referral) error {
		refCreates++
		return nil
	}

	c := senderCtx(1002, "bob", "/start REFCODE", "REFCODE")
	if err := f.h.HandleStart(c); err != nil {
		t.Fatalf("HandleStart: %v", err)
	}
	if refCreates != 1 {
		t.Errorf("expected 1 referral edge, got %d", refCreates)
	}
	if !c.sentAny(WelcomeReferredMessage) {
		t.Errorf("expected WelcomeReferredMessage in sends, got: %v", c.sentTexts())
	}
}

// TestHandleStart_WithInvalidReferral: /start with an unknown referral
// code surfaces InvalidReferralWelcome AND still creates the user (so the
// user can keep using the bot without retrying /start).
func TestHandleStart_WithInvalidReferral(t *testing.T) {
	f := newHandlerFixture(t)
	f.users.GetByTelegramIDFn = func(context.Context, int64) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}
	createCalls := 0
	f.users.CreateFn = func(_ context.Context, u *domain.User) error {
		createCalls++
		u.ID = uuid.New()
		return nil
	}
	f.promos.GetByCodeFn = func(context.Context, string) (*domain.PromoCode, error) {
		return nil, domain.ErrNotFound
	}

	c := senderCtx(1003, "carol", "/start BOGUS", "BOGUS")
	if err := f.h.HandleStart(c); err != nil {
		t.Fatalf("HandleStart: %v", err)
	}
	if createCalls < 1 {
		t.Errorf("user should still be created on invalid referral, got %d creates", createCalls)
	}
	if !c.sentAny(InvalidReferralWelcome) {
		t.Errorf("expected InvalidReferralWelcome, got sends: %v", c.sentTexts())
	}
}

// ---------------------------------------------------------------------------
// HandleStatus
// ---------------------------------------------------------------------------

// TestHandleStatus_ActiveSub: an active sub renders StatusMessage with the
// formatted days-remaining; the MainMenu keyboard is attached.
func TestHandleStatus_ActiveSub(t *testing.T) {
	f := newHandlerFixture(t)
	user := &domain.User{ID: uuid.New(), TelegramID: 1004, Username: "dave"}

	f.subs.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		return &domain.Subscription{
			Status: domain.SubscriptionStatusActive,
			PlanID: billing.Plan1Month,
			EndsAt: time.Now().Add(10*24*time.Hour + time.Hour),
		}, nil
	}

	c := senderCtx(1004, "dave", "/status", "")
	c.Set(ctxKeyUser, user)
	if err := f.h.HandleStatus(c); err != nil {
		t.Fatalf("HandleStatus: %v", err)
	}
	if !c.sentAny("10") || !c.sentAny("Status") {
		t.Errorf("StatusMessage should include the days count and 'Status'; got: %v", c.sentTexts())
	}
}

// TestHandleStatus_NoSub: ErrNotFound is translated to NoSubscriptionMessage
// plus the BuyMenu keyboard.
func TestHandleStatus_NoSub(t *testing.T) {
	f := newHandlerFixture(t)
	user := &domain.User{ID: uuid.New(), TelegramID: 1005, Username: "ed"}

	f.subs.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		return nil, domain.ErrNotFound
	}

	c := senderCtx(1005, "ed", "/status", "")
	c.Set(ctxKeyUser, user)
	if err := f.h.HandleStatus(c); err != nil {
		t.Fatalf("HandleStatus: %v", err)
	}
	if !c.sentAny(NoSubscriptionMessage) {
		t.Errorf("expected NoSubscriptionMessage, got: %v", c.sentTexts())
	}
}

// ---------------------------------------------------------------------------
// handlePromoCodeInput
// ---------------------------------------------------------------------------

// TestHandlePromoCodeInput_ValidTrialCode: a trial-days promo flows into
// CreateFromPromo and the success message; state is reset afterward.
func TestHandlePromoCodeInput_ValidTrialCode(t *testing.T) {
	f := newHandlerFixture(t)
	user := &domain.User{ID: uuid.New(), TelegramID: 1006, Username: "fran"}

	codeID := uuid.New()
	f.promos.GetByCodeFn = func(_ context.Context, code string) (*domain.PromoCode, error) {
		if code != "TRIAL7" {
			t.Errorf("looked up %q, want TRIAL7", code)
		}
		return &domain.PromoCode{ID: codeID, Code: "TRIAL7", DiscountType: domain.DiscountTypeTrialDays, DiscountValue: 7}, nil
	}
	f.promos.AtomicIncrementFn = func(context.Context, uuid.UUID) error { return nil }
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		return nil
	}
	// Provisioning fan-out: at least one healthy node + a create-user stub.
	f.nodes.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) {
		return []*domain.VPNNode{{ID: uuid.New(), Name: "n1", MarzbanURL: "http://n1", IsActive: true, HealthStatus: domain.HealthStatusHealthy}}, nil
	}
	f.tc.CreateUserFn = func(context.Context, string, domain.CreateUserRequest) (string, error) {
		return "sub://n1", nil
	}
	f.accounts.CreateFn = func(_ context.Context, a *domain.VPNAccount) error {
		a.ID = uuid.New()
		return nil
	}

	c := senderCtx(1006, "fran", "trial7", "")
	c.Set(ctxKeyUser, user)
	if err := f.stateS.Set(context.Background(), 1006, &ConversationState{Key: StateAwaitingPromoCode}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := f.h.HandleTextMessage(c); err != nil {
		t.Fatalf("HandleTextMessage: %v", err)
	}
	if !c.sentAny("Promo code redeemed") {
		t.Errorf("expected PromoRedeemedMessage in sends, got: %v", c.sentTexts())
	}
	// State must be reset on success.
	got, err := f.stateS.Get(context.Background(), 1006)
	if err != nil || got.Key != StateIdle {
		t.Errorf("state should be reset to Idle, got (%v, %v)", got, err)
	}
}

// TestHandlePromoCodeInput_Exhausted: an exhausted code surfaces the
// dedicated message and resets state.
func TestHandlePromoCodeInput_Exhausted(t *testing.T) {
	f := newHandlerFixture(t)
	user := &domain.User{ID: uuid.New(), TelegramID: 1007, Username: "gabe"}

	limit := 1
	used := 1
	f.promos.GetByCodeFn = func(context.Context, string) (*domain.PromoCode, error) {
		return &domain.PromoCode{
			ID:           uuid.New(),
			Code:         "GONE",
			DiscountType: domain.DiscountTypeTrialDays,
			MaxUses:      &limit,
			UsesCount:    used,
		}, nil
	}
	// AtomicIncrement should not be reached because IsUsable() returns false
	// (max_uses reached) and PromoService.RedeemCode short-circuits to
	// ErrPromoExhausted via the pre-check. Setting it anyway means a
	// regression in the pre-check would surface as a wrong message rather
	// than a panic from the un-set mock.
	f.promos.AtomicIncrementFn = func(context.Context, uuid.UUID) error {
		return domain.ErrPromoExhausted
	}

	c := senderCtx(1007, "gabe", "GONE", "")
	c.Set(ctxKeyUser, user)
	_ = f.stateS.Set(context.Background(), 1007, &ConversationState{Key: StateAwaitingPromoCode})
	if err := f.h.HandleTextMessage(c); err != nil {
		t.Fatalf("HandleTextMessage: %v", err)
	}
	if !c.sentAny(PromoExhaustedMessage) {
		t.Errorf("expected PromoExhaustedMessage, got: %v", c.sentTexts())
	}
	got, _ := f.stateS.Get(context.Background(), 1007)
	if got.Key != StateIdle {
		t.Errorf("state should be reset to Idle, got %s", got.Key)
	}
}

// TestHandlePromoCodeInput_ReferralCodeRejected: a credit-days code (the
// referral-tracking flavour) is recognised as such and the user is told
// the dedicated explanation message — they do NOT get a subscription.
func TestHandlePromoCodeInput_ReferralCodeRejected(t *testing.T) {
	f := newHandlerFixture(t)
	user := &domain.User{ID: uuid.New(), TelegramID: 1008, Username: "hank"}

	f.promos.GetByCodeFn = func(context.Context, string) (*domain.PromoCode, error) {
		return &domain.PromoCode{
			ID:           uuid.New(),
			Code:         "FRIEND",
			DiscountType: domain.DiscountTypeCreditDays,
		}, nil
	}
	f.promos.AtomicIncrementFn = func(context.Context, uuid.UUID) error { return nil }
	f.subs.CreateFn = func(context.Context, *domain.Subscription) error {
		t.Errorf("CreateFromPromo should NOT be invoked for a credit-days code")
		return nil
	}

	c := senderCtx(1008, "hank", "FRIEND", "")
	c.Set(ctxKeyUser, user)
	_ = f.stateS.Set(context.Background(), 1008, &ConversationState{Key: StateAwaitingPromoCode})
	if err := f.h.HandleTextMessage(c); err != nil {
		t.Fatalf("HandleTextMessage: %v", err)
	}
	if !c.sentAny(PromoIsReferralTrackingMessage) {
		t.Errorf("expected PromoIsReferralTrackingMessage, got: %v", c.sentTexts())
	}
}

// Silence unused-import warnings on the way to GREEN.
var (
	_ = strings.TrimSpace
	_ = errors.Is
)
