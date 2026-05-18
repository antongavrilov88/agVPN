package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestSubscriptionRepository_OptimisticLock verifies the optimistic-lock
// contract: two concurrent UpdateStatus calls against the same row, both
// passing the same expected version, must produce exactly one success and
// one ErrVersionConflict. Postgres serialises row-level UPDATEs, so the
// second writer sees the bumped version and its WHERE clause filters out.
func TestSubscriptionRepository_OptimisticLock(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	users := NewUserRepository(testPool)
	subs := NewSubscriptionRepository(testPool)

	user := &domain.User{TelegramID: 2002, Username: "bob"}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	sub := &domain.Subscription{
		UserID:          user.ID,
		Status:          domain.SubscriptionStatusActive,
		PlanID:          "monthly",
		StartsAt:        time.Now().Add(-time.Hour),
		EndsAt:          time.Now().Add(30 * 24 * time.Hour),
		PaymentProvider: domain.PaymentProviderStripe,
		PaymentRef:      "pi_test",
		Version:         0,
	}
	if err := subs.Create(ctx, sub); err != nil {
		t.Fatalf("seed subscription: %v", err)
	}

	const racers = 2
	var wg sync.WaitGroup
	results := make([]error, racers)
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx] = subs.UpdateStatus(ctx, sub.ID, domain.SubscriptionStatusCancelled, 0)
		}(i)
	}
	close(start)
	wg.Wait()

	var successes, conflicts int
	for _, err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, domain.ErrVersionConflict):
			conflicts++
		default:
			t.Fatalf("unexpected update error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Errorf("want exactly 1 success + 1 conflict, got %d success, %d conflict", successes, conflicts)
	}

	final, err := subs.GetByID(ctx, sub.ID)
	if err != nil {
		t.Fatalf("get final: %v", err)
	}
	if final.Status != domain.SubscriptionStatusCancelled {
		t.Errorf("final status: got %s, want cancelled", final.Status)
	}
	if final.Version != 1 {
		t.Errorf("final version: got %d, want 1", final.Version)
	}

	// A subsequent UpdateStatus at the new version must succeed.
	if err := subs.UpdateStatus(ctx, sub.ID, domain.SubscriptionStatusExpired, 1); err != nil {
		t.Errorf("update at fresh version: %v", err)
	}

	// A UpdateStatus at a stale version must conflict.
	if err := subs.UpdateStatus(ctx, sub.ID, domain.SubscriptionStatusActive, 1); !errors.Is(err, domain.ErrVersionConflict) {
		t.Errorf("expected version conflict, got %v", err)
	}
}
