// Package billing: SubscriptionService.Cancel unit tests.
//
// Cancel is the named admin entry point that wraps both the status flip and
// the deprovision. The admin user-delete handler MUST go through Cancel —
// not subRepo.UpdateStatus directly — so the deprovision side effect and
// the optimistic-lock contract are consistently applied.
package billing

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestCancel_ActiveSub_SetsCancelledAndDeprovisions: happy path. The
// subscription is found, UpdateStatus is called with the right (id, status,
// version), and the user is deprovisioned afterwards.
func TestCancel_ActiveSub_SetsCancelledAndDeprovisions(t *testing.T) {
	f := newFixture(t)
	// Deprovision needs accounts.GetByUserID; an empty list short-circuits
	// it cleanly so we don't have to stub the TransportClient mock (which
	// would panic on un-set methods).
	f.accounts.GetByUserIDFn = func(context.Context, uuid.UUID) ([]*domain.VPNAccount, error) {
		return nil, nil
	}
	f.accounts.DeactivateByUserIDFn = func(context.Context, uuid.UUID) error {
		return nil
	}

	subID := uuid.New()
	userID := uuid.New()
	f.subs.GetActiveByUserIDFn = func(_ context.Context, uid uuid.UUID) (*domain.Subscription, error) {
		if uid != userID {
			t.Errorf("GetActiveByUserID: got %s, want %s", uid, userID)
		}
		return &domain.Subscription{ID: subID, UserID: userID, Version: 3, EndsAt: time.Now().Add(time.Hour)}, nil
	}

	var (
		gotID      uuid.UUID
		gotStatus  domain.SubscriptionStatus
		gotVersion int
	)
	f.subs.UpdateStatusFn = func(_ context.Context, id uuid.UUID, status domain.SubscriptionStatus, version int) error {
		gotID, gotStatus, gotVersion = id, status, version
		return nil
	}

	if err := f.svc.Cancel(context.Background(), userID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if gotID != subID {
		t.Errorf("UpdateStatus id: got %s, want %s", gotID, subID)
	}
	if gotStatus != domain.SubscriptionStatusCancelled {
		t.Errorf("UpdateStatus status: got %q, want %q", gotStatus, domain.SubscriptionStatusCancelled)
	}
	if gotVersion != 3 {
		t.Errorf("UpdateStatus version: got %d, want 3", gotVersion)
	}
}

// TestCancel_NoActiveSub_ReturnsNil: idempotency. The user-delete flow may
// fire Cancel against a user who never had a sub; that must be a no-op,
// not a 500.
func TestCancel_NoActiveSub_ReturnsNil(t *testing.T) {
	f := newFixture(t)
	f.subs.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		return nil, domain.ErrNotFound
	}
	updateCalled := false
	f.subs.UpdateStatusFn = func(context.Context, uuid.UUID, domain.SubscriptionStatus, int) error {
		updateCalled = true
		return nil
	}

	if err := f.svc.Cancel(context.Background(), uuid.New()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if updateCalled {
		t.Error("UpdateStatus was called despite no active sub")
	}
}

// TestCancel_DeprovisionFailure_StillReturnsNil: the panel-side deprovision
// is best-effort. A failure there must not surface to the caller — DB-side
// state is the source of truth, the reconciliation worker handles drift.
// Same pattern as Expire.
func TestCancel_DeprovisionFailure_StillReturnsNil(t *testing.T) {
	f := newFixture(t)
	f.subs.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		return &domain.Subscription{ID: uuid.New(), Version: 0, EndsAt: time.Now().Add(time.Hour)}, nil
	}
	f.subs.UpdateStatusFn = func(context.Context, uuid.UUID, domain.SubscriptionStatus, int) error {
		return nil
	}
	// Make accounts.GetByUserID fail — DeprovisionUser wraps that, returns
	// non-nil. Cancel must still return nil to the caller.
	f.accounts.GetByUserIDFn = func(context.Context, uuid.UUID) ([]*domain.VPNAccount, error) {
		return nil, context.DeadlineExceeded
	}

	if err := f.svc.Cancel(context.Background(), uuid.New()); err != nil {
		t.Errorf("Cancel returned error despite best-effort deprovision: %v", err)
	}
}
