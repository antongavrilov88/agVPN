// Integration tests for the Step 7 repository additions. Like every other
// test in this package, they spin up a real Postgres via testcontainers
// (see helpers_test.go) and skip cleanly if Docker is unavailable.
//
// What each test pins:
//
//   - TestDeleteIfUnused_AtomicWithConcurrentIncrement
//       The predicate-in-DELETE invariant. Concurrent AtomicIncrement and
//       DeleteIfUnused MUST not both succeed. Whichever loses must return
//       a sensible domain error.
//
//   - TestDeleteIfInactive_ActiveNode_ReturnsErrNodeActive
//       Pins the second instance of the predicate-in-DELETE pattern.
//
//   - TestListWithActiveEnd_LeftJoinShape
//       Pins the N+1-avoidance LEFT JOIN: users WITH an active sub have a
//       populated ActiveEndsAt; users WITHOUT one have nil.
package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

func TestDeleteIfUnused_AtomicWithConcurrentIncrement(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	repo := NewPromoCodeRepository(testPool)
	max := 5
	pc := &domain.PromoCode{
		Code:          "RACECODE",
		DiscountType:  domain.DiscountTypeTrialDays,
		DiscountValue: 7,
		MaxUses:       &max,
	}
	if err := repo.Create(ctx, pc); err != nil {
		t.Fatalf("create promo: %v", err)
	}

	// Two goroutines race: one increments, one deletes. The increment can
	// fire BEFORE the delete (delete then sees uses_count>0 → ErrPromoInUse)
	// or AFTER it (increment sees no row → ErrPromoExhausted). Either is
	// acceptable; both succeeding is the bug we're guarding against.
	var (
		wg       sync.WaitGroup
		incErr   error
		delErr   error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		incErr = repo.AtomicIncrement(ctx, pc.ID)
	}()
	go func() {
		defer wg.Done()
		delErr = repo.DeleteIfUnused(ctx, pc.ID)
	}()
	wg.Wait()

	// Exactly one of the two outcomes:
	//   (a) increment succeeded (incErr=nil), delete saw uses_count=1 → ErrPromoInUse.
	//   (b) delete succeeded (delErr=nil), increment saw no row → ErrPromoExhausted.
	switch {
	case incErr == nil && errors.Is(delErr, domain.ErrPromoInUse):
		// (a) — increment won
	case delErr == nil && errors.Is(incErr, domain.ErrPromoExhausted):
		// (b) — delete won
	case incErr == nil && delErr == nil:
		t.Fatal("BOTH operations succeeded — predicate-in-DELETE/UPDATE invariant is broken")
	default:
		t.Fatalf("unexpected outcome: incErr=%v, delErr=%v", incErr, delErr)
	}
}

func TestDeleteIfInactive_ActiveNode_ReturnsErrNodeActive(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	repo := NewVPNNodeRepository(testPool)
	node := &domain.VPNNode{
		Name:         "active-node",
		Region:       "DE",
		MarzbanURL:   "http://node-active",
		IsActive:     true,
		HealthStatus: domain.HealthStatusHealthy,
	}
	if err := repo.Create(ctx, node); err != nil {
		t.Fatalf("create node: %v", err)
	}

	if err := repo.DeleteIfInactive(ctx, node.ID); !errors.Is(err, domain.ErrNodeActive) {
		t.Errorf("delete active node: got %v, want ErrNodeActive", err)
	}

	// Now flip inactive and confirm the delete works.
	if err := repo.SetActive(ctx, node.ID, false); err != nil {
		t.Fatalf("set inactive: %v", err)
	}
	if err := repo.DeleteIfInactive(ctx, node.ID); err != nil {
		t.Errorf("delete inactive node: got %v, want nil", err)
	}
}

func TestDeleteIfInactive_NotFound_ReturnsErrNotFound(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	repo := NewVPNNodeRepository(testPool)
	if err := repo.DeleteIfInactive(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("delete unknown node: got %v, want ErrNotFound", err)
	}
}

func TestListWithActiveEnd_LeftJoinShape(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	userRepo := NewUserRepository(testPool)
	subRepo := NewSubscriptionRepository(testPool)

	withSub := &domain.User{TelegramID: 100, Username: "with"}
	withoutSub := &domain.User{TelegramID: 101, Username: "without"}
	if err := userRepo.Create(ctx, withSub); err != nil {
		t.Fatalf("create user with: %v", err)
	}
	if err := userRepo.Create(ctx, withoutSub); err != nil {
		t.Fatalf("create user without: %v", err)
	}

	endsAt := time.Now().UTC().Add(48 * time.Hour)
	sub := &domain.Subscription{
		UserID:          withSub.ID,
		Status:          domain.SubscriptionStatusActive,
		PlanID:          "1month",
		StartsAt:        time.Now().UTC(),
		EndsAt:          endsAt,
		PaymentProvider: domain.PaymentProviderStripe,
		PaymentRef:      "test",
	}
	if err := subRepo.Create(ctx, sub); err != nil {
		t.Fatalf("create sub: %v", err)
	}

	rows, err := userRepo.ListWithActiveEnd(ctx, 0, 50)
	if err != nil {
		t.Fatalf("list with active end: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows: got %d, want 2", len(rows))
	}

	byID := map[uuid.UUID]domain.UserWithActiveEnd{rows[0].ID: rows[0], rows[1].ID: rows[1]}

	got := byID[withSub.ID]
	if got.ActiveEndsAt == nil {
		t.Error("user with active sub: ActiveEndsAt is nil")
	} else if got.ActiveEndsAt.Unix() != endsAt.Unix() {
		t.Errorf("ActiveEndsAt: got %v, want %v", got.ActiveEndsAt, endsAt)
	}

	got = byID[withoutSub.ID]
	if got.ActiveEndsAt != nil {
		t.Errorf("user without active sub: ActiveEndsAt should be nil, got %v", got.ActiveEndsAt)
	}
}

func TestPromoCodeRepository_List_ReturnsRowsOrderedByCreatedAtDesc(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	repo := NewPromoCodeRepository(testPool)
	// Use back-dated CreatedAt so the ORDER BY can be exercised
	// deterministically without depending on clock resolution.
	older := &domain.PromoCode{
		Code:          "OLDER",
		DiscountType:  domain.DiscountTypeTrialDays,
		DiscountValue: 7,
		CreatedAt:     time.Now().Add(-time.Hour).UTC(),
	}
	newer := &domain.PromoCode{
		Code:          "NEWER",
		DiscountType:  domain.DiscountTypeTrialDays,
		DiscountValue: 7,
		CreatedAt:     time.Now().UTC(),
	}
	if err := repo.Create(ctx, older); err != nil {
		t.Fatalf("create older: %v", err)
	}
	if err := repo.Create(ctx, newer); err != nil {
		t.Fatalf("create newer: %v", err)
	}

	got, err := repo.List(ctx, 0, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("rows: got %d, want 2", len(got))
	}
	if got[0].Code != "NEWER" || got[1].Code != "OLDER" {
		t.Errorf("order: got %s,%s, want NEWER,OLDER", got[0].Code, got[1].Code)
	}
}
