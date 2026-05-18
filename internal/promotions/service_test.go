// Package promotions tests for PromoService.
package promotions

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
)

// TestRedeemCode_Success runs the happy path: code exists, is usable, and
// the atomic increment claims the slot.
func TestRedeemCode_Success(t *testing.T) {
	promos := &mocks.PromoCodeRepository{}
	cap10 := 10
	promos.GetByCodeFn = func(_ context.Context, code string) (*domain.PromoCode, error) {
		return &domain.PromoCode{
			ID:            uuid.New(),
			Code:          code,
			DiscountType:  domain.DiscountTypeTrialDays,
			DiscountValue: 7,
			MaxUses:       &cap10,
			UsesCount:     3,
		}, nil
	}
	incrementCalls := 0
	promos.AtomicIncrementFn = func(_ context.Context, _ uuid.UUID) error {
		incrementCalls++
		return nil
	}

	svc := NewPromoService(promos, zerolog.Nop())
	pc, err := svc.RedeemCode(context.Background(), "WELCOME7")
	if err != nil {
		t.Fatalf("RedeemCode: %v", err)
	}
	if pc.DiscountValue != 7 {
		t.Errorf("discount value: got %d, want 7", pc.DiscountValue)
	}
	if incrementCalls != 1 {
		t.Errorf("AtomicIncrement calls: got %d, want 1", incrementCalls)
	}
}

// TestRedeemCode_Exhausted: the atomic increment loses the race and the
// exhausted error must propagate.
func TestRedeemCode_Exhausted(t *testing.T) {
	promos := &mocks.PromoCodeRepository{}
	cap5 := 5
	promos.GetByCodeFn = func(_ context.Context, _ string) (*domain.PromoCode, error) {
		return &domain.PromoCode{
			ID:        uuid.New(),
			MaxUses:   &cap5,
			UsesCount: 4, // looks usable to the pre-check; race kills the increment
		}, nil
	}
	promos.AtomicIncrementFn = func(context.Context, uuid.UUID) error {
		return domain.ErrPromoExhausted
	}

	svc := NewPromoService(promos, zerolog.Nop())
	_, err := svc.RedeemCode(context.Background(), "X")
	if !errors.Is(err, domain.ErrPromoExhausted) {
		t.Errorf("want ErrPromoExhausted, got %v", err)
	}
}

// TestGenerateUserCode_Idempotent: first call creates the code; second call
// hits ErrAlreadyExists and recovers via GetByCode, returning the same row.
func TestGenerateUserCode_Idempotent(t *testing.T) {
	promos := &mocks.PromoCodeRepository{}
	user := &domain.User{ID: uuid.New(), Username: "ivan"}

	var stored *domain.PromoCode
	promos.CreateFn = func(_ context.Context, c *domain.PromoCode) error {
		if stored != nil {
			return domain.ErrAlreadyExists
		}
		c.ID = uuid.New()
		stored = c
		return nil
	}
	promos.GetByCodeFn = func(_ context.Context, code string) (*domain.PromoCode, error) {
		if stored == nil || stored.Code != code {
			return nil, domain.ErrNotFound
		}
		return stored, nil
	}

	svc := NewPromoService(promos, zerolog.Nop())

	first, err := svc.GenerateUserCode(context.Background(), user)
	if err != nil {
		t.Fatalf("first GenerateUserCode: %v", err)
	}

	second, err := svc.GenerateUserCode(context.Background(), user)
	if err != nil {
		t.Fatalf("second GenerateUserCode: %v", err)
	}

	if first.Code != second.Code {
		t.Errorf("codes diverged across calls: %q vs %q", first.Code, second.Code)
	}
	if first.ID != second.ID {
		t.Errorf("IDs diverged across calls: %s vs %s", first.ID, second.ID)
	}
}
