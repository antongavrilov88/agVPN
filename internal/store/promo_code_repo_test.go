package store

import (
	"context"
	"errors"
	"testing"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// TestPromoCodeRepository_AtomicIncrement_Exhausted seeds a promo with
// max_uses=1, redeems it once successfully, then asserts the second redemption
// returns ErrPromoExhausted. The check that the increment+predicate run in a
// single statement is the whole point of this test.
func TestPromoCodeRepository_AtomicIncrement_Exhausted(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	repo := NewPromoCodeRepository(testPool)

	maxUses := 1
	promo := &domain.PromoCode{
		Code:          "WELCOME",
		DiscountType:  domain.DiscountTypeTrialDays,
		DiscountValue: 7,
		MaxUses:       &maxUses,
	}
	if err := repo.Create(ctx, promo); err != nil {
		t.Fatalf("create promo: %v", err)
	}

	if err := repo.AtomicIncrement(ctx, promo.ID); err != nil {
		t.Fatalf("first increment: %v", err)
	}

	if err := repo.AtomicIncrement(ctx, promo.ID); !errors.Is(err, domain.ErrPromoExhausted) {
		t.Errorf("second increment: expected ErrPromoExhausted, got %v", err)
	}

	stored, err := repo.GetByCode(ctx, promo.Code)
	if err != nil {
		t.Fatalf("get after exhaustion: %v", err)
	}
	if stored.UsesCount != 1 {
		t.Errorf("uses_count: got %d, want 1", stored.UsesCount)
	}
}
