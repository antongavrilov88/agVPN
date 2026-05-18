// Package worker: ExpiryChecker tests.
//
// We exercise runOnce directly with a stub expirySource — the ticker
// machinery doesn't need to be tested, only the per-tick behaviour.
package worker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// fakeExpirySource is a hand-rolled stub of expirySource. Per-call hooks
// let each test dictate behaviour without sharing state across tests.
type fakeExpirySource struct {
	listFn   func(ctx context.Context, before time.Time) ([]*domain.Subscription, error)
	expireFn func(ctx context.Context, sub *domain.Subscription) error

	listCalls   int32
	expireCalls int32
	expireIDs   []uuid.UUID
	mu          sync.Mutex
}

func (f *fakeExpirySource) ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error) {
	atomic.AddInt32(&f.listCalls, 1)
	if f.listFn != nil {
		return f.listFn(ctx, before)
	}
	return nil, nil
}

func (f *fakeExpirySource) Expire(ctx context.Context, sub *domain.Subscription) error {
	atomic.AddInt32(&f.expireCalls, 1)
	f.mu.Lock()
	f.expireIDs = append(f.expireIDs, sub.ID)
	f.mu.Unlock()
	if f.expireFn != nil {
		return f.expireFn(ctx, sub)
	}
	return nil
}

func newCheckerWithStub(stub *fakeExpirySource) *ExpiryChecker {
	return &ExpiryChecker{
		subSvc: stub,
		logger: zerolog.Nop(),
		done:   make(chan struct{}),
	}
}

func TestExpiryChecker_CallsExpireForEachExpiredSub(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	stub := &fakeExpirySource{
		listFn: func(context.Context, time.Time) ([]*domain.Subscription, error) {
			return []*domain.Subscription{
				{ID: ids[0]}, {ID: ids[1]}, {ID: ids[2]},
			}, nil
		},
	}
	w := newCheckerWithStub(stub)
	w.runOnce(context.Background())
	if got := atomic.LoadInt32(&stub.expireCalls); got != 3 {
		t.Fatalf("Expire calls = %d, want 3", got)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	for i, want := range ids {
		if stub.expireIDs[i] != want {
			t.Errorf("Expire[%d] id = %s, want %s", i, stub.expireIDs[i], want)
		}
	}
}

func TestExpiryChecker_ContinuesAfterSingleExpireError(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	stub := &fakeExpirySource{
		listFn: func(context.Context, time.Time) ([]*domain.Subscription, error) {
			return []*domain.Subscription{
				{ID: ids[0]}, {ID: ids[1]}, {ID: ids[2]},
			}, nil
		},
		expireFn: func(_ context.Context, sub *domain.Subscription) error {
			if sub.ID == ids[0] {
				return errors.New("boom")
			}
			return nil
		},
	}
	w := newCheckerWithStub(stub)
	w.runOnce(context.Background())
	// First call errored — but the next two should still have been attempted.
	if got := atomic.LoadInt32(&stub.expireCalls); got != 3 {
		t.Fatalf("Expire calls = %d, want 3 (errors don't abort the sweep)", got)
	}
}

func TestExpiryChecker_StopReturnsBeforeFinishingList(t *testing.T) {
	// runOnce loops, checking w.done before each Expire. We close done
	// AFTER the first Expire so the second iteration's select hits the done
	// branch and returns. This shows shutdown responsiveness mid-list.
	w := newCheckerWithStub(nil) // stub assigned below to capture w.done
	expiredCount := int32(0)
	stub := &fakeExpirySource{
		listFn: func(context.Context, time.Time) ([]*domain.Subscription, error) {
			return []*domain.Subscription{
				{ID: uuid.New()}, {ID: uuid.New()}, {ID: uuid.New()},
			}, nil
		},
		expireFn: func(context.Context, *domain.Subscription) error {
			if atomic.AddInt32(&expiredCount, 1) == 1 {
				// After the first Expire, signal shutdown. The next loop
				// iteration's select will see w.done closed.
				close(w.done)
			}
			return nil
		},
	}
	w.subSvc = stub
	w.runOnce(context.Background())
	if got := atomic.LoadInt32(&stub.expireCalls); got != 1 {
		t.Fatalf("Expire calls = %d, want 1 (loop should bail after shutdown signal)", got)
	}
}

func TestExpiryChecker_ListErrorIsLoggedNotPropagated(t *testing.T) {
	// The runOnce signature returns no error — failures must surface via
	// log + continue, not by killing the worker. Verify that a list
	// failure does NOT trigger any Expire calls.
	stub := &fakeExpirySource{
		listFn: func(context.Context, time.Time) ([]*domain.Subscription, error) {
			return nil, errors.New("connection refused")
		},
	}
	w := newCheckerWithStub(stub)
	w.runOnce(context.Background())
	if got := atomic.LoadInt32(&stub.expireCalls); got != 0 {
		t.Errorf("Expire called after list failure: %d", got)
	}
}
