// Package billing: SubscriptionService.Grant unit tests.
//
// Grant is the named entry point for admin-issued free time. Tests pin three
// load-bearing invariants:
//   - The PaymentRef shape MUST be "admin:grant:<reason>" so audit logs can
//     identify operator grants by simple substring search.
//   - days <= 0 and empty reason MUST surface as domain.ErrGrantInvalid so
//     the admin handler can map to HTTP 422.
//   - Provisioning runs post-commit with the freshly-computed EndsAt.
package billing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestGrant_Success_PaymentRefShape: happy path. Pins payment_ref +
// payment_provider so downstream callers (audit grep, the admin handler's
// "reason" parse) cannot accidentally regress to a different shape.
func TestGrant_Success_PaymentRefShape(t *testing.T) {
	f := newFixture(t)
	f.stubProvisioningHappyPath()

	var captured *domain.Subscription
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		captured = s
		return nil
	}

	userID := uuid.New()
	sub, err := f.svc.Grant(context.Background(), userID, 14, "vip-onboarding")
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if sub == nil {
		t.Fatal("Grant: nil subscription")
	}
	if captured == nil {
		t.Fatal("Create was not called")
	}

	if captured.PaymentRef != "admin:grant:vip-onboarding" {
		t.Errorf("payment_ref: got %q, want %q", captured.PaymentRef, "admin:grant:vip-onboarding")
	}
	if captured.PaymentProvider != domain.PaymentProviderPromo {
		t.Errorf("payment_provider: got %q, want %q", captured.PaymentProvider, domain.PaymentProviderPromo)
	}
	if captured.PlanID != grantPlanID {
		t.Errorf("plan_id: got %q, want %q", captured.PlanID, grantPlanID)
	}
	if captured.Status != domain.SubscriptionStatusActive {
		t.Errorf("status: got %q, want %q", captured.Status, domain.SubscriptionStatusActive)
	}
	if captured.UserID != userID {
		t.Errorf("user_id: got %s, want %s", captured.UserID, userID)
	}

	// EndsAt should be roughly 14 days after StartsAt — accept any window
	// up to 1 minute drift to keep the test resistant to clock jitter.
	want := captured.StartsAt.AddDate(0, 0, 14)
	if delta := captured.EndsAt.Sub(want); delta > time.Minute || delta < -time.Minute {
		t.Errorf("ends_at: got %v, want ~%v (delta %v)", captured.EndsAt, want, delta)
	}
}

// TestGrant_DoesNotFireMilestone: admin grants are not "paid". Even if a
// referral exists for this user, the milestone callback MUST stay quiet.
func TestGrant_DoesNotFireMilestone(t *testing.T) {
	f := newFixture(t)
	f.stubProvisioningHappyPath()
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		return nil
	}

	if _, err := f.svc.Grant(context.Background(), uuid.New(), 7, "test"); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if len(f.milestone.calls) != 0 {
		t.Errorf("milestone fired %d times, want 0", len(f.milestone.calls))
	}
}

// TestGrant_InvalidDays_ReturnsErrGrantInvalid: days=0 and days=-1 both
// fail at the validation seam, BEFORE the DB is touched.
func TestGrant_InvalidDays_ReturnsErrGrantInvalid(t *testing.T) {
	f := newFixture(t)
	called := false
	f.subs.CreateFn = func(context.Context, *domain.Subscription) error {
		called = true
		return nil
	}

	for _, days := range []int{0, -1, -1000} {
		_, err := f.svc.Grant(context.Background(), uuid.New(), days, "reason")
		if !errors.Is(err, domain.ErrGrantInvalid) {
			t.Errorf("days=%d: want ErrGrantInvalid, got %v", days, err)
		}
	}
	if called {
		t.Error("subRepo.Create was called despite validation failure")
	}
}

// TestGrant_EmptyReason_ReturnsErrGrantInvalid: reason must be non-empty.
// The payment_ref shape ("admin:grant:") becomes useless without a reason
// suffix, so we refuse rather than write a stub-shaped row.
func TestGrant_EmptyReason_ReturnsErrGrantInvalid(t *testing.T) {
	f := newFixture(t)
	called := false
	f.subs.CreateFn = func(context.Context, *domain.Subscription) error {
		called = true
		return nil
	}

	_, err := f.svc.Grant(context.Background(), uuid.New(), 14, "")
	if !errors.Is(err, domain.ErrGrantInvalid) {
		t.Errorf("want ErrGrantInvalid, got %v", err)
	}
	if called {
		t.Error("subRepo.Create was called with empty reason")
	}
}

// TestGrant_ProvisionsAfterCommit: ProvisionUser is invoked AFTER Create
// returns nil, and with the freshly-computed EndsAt.
func TestGrant_ProvisionsAfterCommit(t *testing.T) {
	f := newFixture(t)
	f.stubProvisioningHappyPath()

	var subCreatedAt time.Time
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		subCreatedAt = time.Now()
		return nil
	}

	var provExpiresAt time.Time
	originalCreateUser := f.tc.CreateUserFn
	f.tc.CreateUserFn = func(ctx context.Context, nodeURL string, req domain.CreateUserRequest) (string, error) {
		provExpiresAt = req.ExpiresAt
		return originalCreateUser(ctx, nodeURL, req)
	}

	sub, err := f.svc.Grant(context.Background(), uuid.New(), 30, "test")
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if provExpiresAt.IsZero() {
		t.Fatal("CreateUser was not called — provisioning did not run")
	}
	if !provExpiresAt.Equal(sub.EndsAt) {
		t.Errorf("provision EndsAt mismatch: prov=%v, sub=%v", provExpiresAt, sub.EndsAt)
	}
	if subCreatedAt.IsZero() {
		t.Error("subscription was not created before provisioning")
	}
}

// TestGrant_ProvisionFailure_ReturnsRowAndWrapsError: provisioning failure
// after commit yields a non-nil sub + a wrapped error, matching
// CreateFromPromo's shape. ErrNoActiveNode must be visible via errors.Is so
// the admin handler can map to 503.
func TestGrant_ProvisionFailure_ReturnsRowAndWrapsError(t *testing.T) {
	f := newFixture(t)
	f.subs.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		return nil
	}
	// No healthy nodes — ProvisionUser returns ErrNoActiveNode.
	f.nodes.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) {
		return nil, nil
	}

	sub, err := f.svc.Grant(context.Background(), uuid.New(), 30, "test")
	if sub == nil {
		t.Fatal("expected non-nil sub on provisioning failure (row was committed)")
	}
	if !errors.Is(err, domain.ErrNoActiveNode) {
		t.Errorf("error chain missing ErrNoActiveNode: %v", err)
	}
	if !strings.Contains(err.Error(), "provision") {
		t.Errorf("error message missing 'provision' marker: %v", err)
	}
}
