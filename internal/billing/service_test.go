// Package billing tests for SubscriptionService.
//
// We compose a real *transport.ProvisioningService over mock repos +
// mock TransportClient because SubscriptionService takes the concrete
// type. The TransportClient mock panics on un-stubbed methods, so any
// surprise outbound call shows up as a clean failure.
package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

// healthyNode returns a single-healthy-node ListActiveFn closure.
func healthyNode() *domain.VPNNode {
	return &domain.VPNNode{
		ID:           uuid.New(),
		Name:         "n1",
		MarzbanURL:   "http://n1",
		IsActive:     true,
		HealthStatus: domain.HealthStatusHealthy,
	}
}

type fixture struct {
	svc          *SubscriptionService
	subs         *mocks.SubscriptionRepository
	referrals    *mocks.ReferralRepository
	rewards      *mocks.ReferralRewardRepository
	tc           *mocks.TransportClientMock
	accounts     *mocks.VPNAccountRepository
	nodes        *mocks.VPNNodeRepository
	milestone    *fakeMilestone
}

type fakeMilestone struct {
	calls []uuid.UUID
}

func (f *fakeMilestone) ProcessMilestone(_ context.Context, referrerUserID uuid.UUID) error {
	f.calls = append(f.calls, referrerUserID)
	return nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	subs := &mocks.SubscriptionRepository{}
	referrals := &mocks.ReferralRepository{}
	rewards := &mocks.ReferralRewardRepository{}
	accounts := &mocks.VPNAccountRepository{}
	nodes := &mocks.VPNNodeRepository{}
	tc := &mocks.TransportClientMock{}
	tx := &mocks.Transactor{}
	milestone := &fakeMilestone{}

	prov := transport.NewProvisioningService(nodes, accounts, tc, zerolog.Nop())
	svc := NewSubscriptionService(subs, prov, referrals, rewards, milestone, tx, zerolog.Nop())

	return &fixture{
		svc: svc, subs: subs, referrals: referrals, rewards: rewards,
		tc: tc, accounts: accounts, nodes: nodes, milestone: milestone,
	}
}

// stubProvisioningHappyPath wires the transport+repo mocks so
// ProvisionUser returns one account, no error.
func (f *fixture) stubProvisioningHappyPath() {
	node := healthyNode()
	f.nodes.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) {
		return []*domain.VPNNode{node}, nil
	}
	f.tc.CreateUserFn = func(_ context.Context, nodeURL string, _ domain.CreateUserRequest) (string, error) {
		return "sub://" + nodeURL, nil
	}
	f.accounts.CreateFn = func(_ context.Context, a *domain.VPNAccount) error {
		a.ID = uuid.New()
		return nil
	}
}

// TestCreateFromPromo_ProvisionsCalled: subscription created + provisioning
// invoked exactly once.
func TestCreateFromPromo_ProvisionsCalled(t *testing.T) {
	f := newFixture(t)
	f.stubProvisioningHappyPath()

	createCalls := 0
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		createCalls++
		s.ID = uuid.New()
		return nil
	}

	createUserCalls := 0
	prevFn := f.tc.CreateUserFn
	f.tc.CreateUserFn = func(ctx context.Context, nodeURL string, req domain.CreateUserRequest) (string, error) {
		createUserCalls++
		return prevFn(ctx, nodeURL, req)
	}

	code := &domain.PromoCode{ID: uuid.New(), Code: "TRIAL7", DiscountValue: 7}
	sub, err := f.svc.CreateFromPromo(context.Background(), uuid.New(), code)
	if err != nil {
		t.Fatalf("CreateFromPromo: %v", err)
	}
	if sub == nil || createCalls != 1 {
		t.Errorf("subscription create: got %d calls, want 1", createCalls)
	}
	if createUserCalls != 1 {
		t.Errorf("transport CreateUser: got %d calls, want 1", createUserCalls)
	}
}

// TestCreateFromPayment_NewSub_MarksReferralConverted: new user, no
// existing sub, has a pending referral → mark converted + fire milestone.
func TestCreateFromPayment_NewSub_MarksReferralConverted(t *testing.T) {
	f := newFixture(t)
	f.stubProvisioningHappyPath()

	userID := uuid.New()
	referrerID := uuid.New()
	referralID := uuid.New()

	f.subs.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		return nil, domain.ErrNotFound
	}
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		return nil
	}
	f.referrals.GetByRefereeIDFn = func(_ context.Context, refereeID uuid.UUID) (*domain.Referral, error) {
		if refereeID != userID {
			return nil, domain.ErrNotFound
		}
		return &domain.Referral{ID: referralID, ReferrerUserID: referrerID, RefereeUserID: refereeID}, nil
	}
	markCalls := 0
	f.referrals.MarkConvertedFn = func(_ context.Context, id uuid.UUID, _ time.Time) error {
		markCalls++
		if id != referralID {
			t.Errorf("MarkConverted id mismatch: got %s, want %s", id, referralID)
		}
		return nil
	}

	_, err := f.svc.CreateFromPayment(context.Background(), userID, Plan1Month, domain.PaymentProviderStripe, "pi_123")
	if err != nil {
		t.Fatalf("CreateFromPayment: %v", err)
	}
	if markCalls != 1 {
		t.Errorf("MarkConverted: got %d calls, want 1", markCalls)
	}
	if len(f.milestone.calls) != 1 || f.milestone.calls[0] != referrerID {
		t.Errorf("milestone calls: got %v, want [%s]", f.milestone.calls, referrerID)
	}
}

// TestCreateFromPayment_OptimisticLockRetry: ExtendEndsAt returns
// ErrVersionConflict twice, succeeds on the third attempt.
func TestCreateFromPayment_OptimisticLockRetry(t *testing.T) {
	f := newFixture(t)
	f.stubProvisioningHappyPath()

	userID := uuid.New()
	subID := uuid.New()
	existing := &domain.Subscription{
		ID:       subID,
		UserID:   userID,
		Status:   domain.SubscriptionStatusActive,
		EndsAt:   time.Now().Add(48 * time.Hour),
		Version:  3,
	}

	// Every GetActiveByUserID returns the row with the version it currently
	// has — but ExtendEndsAt bumps the "real" version on the wire, so the
	// retry path needs to re-read and pick up the bumped value. Model the
	// shared row through a closure pointer.
	current := existing
	f.subs.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		cp := *current
		return &cp, nil
	}

	extendCalls := 0
	f.subs.ExtendEndsAtFn = func(_ context.Context, _ uuid.UUID, _ time.Time, version int) error {
		extendCalls++
		if extendCalls < 3 {
			// Simulate concurrent writer: bump version on the shared row.
			current.Version++
			return domain.ErrVersionConflict
		}
		if version != current.Version {
			t.Errorf("final attempt version: got %d, want %d", version, current.Version)
		}
		return nil
	}

	if _, err := f.svc.CreateFromPayment(context.Background(), userID, Plan1Month, domain.PaymentProviderStripe, "pi_x"); err != nil {
		t.Fatalf("CreateFromPayment: %v", err)
	}
	if extendCalls != 3 {
		t.Errorf("ExtendEndsAt calls: got %d, want 3", extendCalls)
	}
}

// Sanity guard: maxOptimisticRetries shouldn't be quietly reduced below 3
// or the retry test above stops being meaningful.
func TestRetryBudgetIsAtLeastThree(t *testing.T) {
	if maxOptimisticRetries < 3 {
		t.Fatalf("maxOptimisticRetries=%d, want >=3", maxOptimisticRetries)
	}
}

// Smoke: PlanDuration returns error on unknown plan id.
func TestPlanDuration_Unknown(t *testing.T) {
	if _, err := PlanDuration("garbage"); err == nil {
		t.Errorf("PlanDuration(\"garbage\") should error, got nil")
	}
	if _, err := PlanDuration(Plan3Month); err != nil {
		t.Errorf("PlanDuration(%q): %v", Plan3Month, err)
	}
}

// Make the linter happy about errors being explicitly referenced.
var _ = errors.Is
