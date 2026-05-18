package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

func TestReferralRepository_Lifecycle(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	users := NewUserRepository(testPool)
	promos := NewPromoCodeRepository(testPool)
	referrals := NewReferralRepository(testPool)

	referrer := &domain.User{TelegramID: 3001, Username: "referrer"}
	referee := &domain.User{TelegramID: 3002, Username: "referee"}
	if err := users.Create(ctx, referrer); err != nil {
		t.Fatalf("seed referrer: %v", err)
	}
	if err := users.Create(ctx, referee); err != nil {
		t.Fatalf("seed referee: %v", err)
	}

	promo := &domain.PromoCode{
		Code:            "REF-ABC",
		CreatedByUserID: &referrer.ID,
		DiscountType:    domain.DiscountTypeTrialDays,
		DiscountValue:   7,
	}
	if err := promos.Create(ctx, promo); err != nil {
		t.Fatalf("seed promo: %v", err)
	}

	ref := &domain.Referral{
		ReferrerUserID: referrer.ID,
		RefereeUserID:  referee.ID,
		PromoCodeID:    promo.ID,
	}
	if err := referrals.Create(ctx, ref); err != nil {
		t.Fatalf("create referral: %v", err)
	}

	got, err := referrals.GetByRefereeID(ctx, referee.ID)
	if err != nil {
		t.Fatalf("get by referee: %v", err)
	}
	if got.ReferrerUserID != referrer.ID || got.ConvertedAt != nil {
		t.Errorf("unexpected referral state: %+v", got)
	}

	if err := referrals.MarkConverted(ctx, ref.ID, time.Now().UTC()); err != nil {
		t.Fatalf("mark converted: %v", err)
	}

	count, err := referrals.CountConvertedByReferrer(ctx, referrer.ID)
	if err != nil {
		t.Fatalf("count converted: %v", err)
	}
	if count != 1 {
		t.Errorf("converted count: got %d, want 1", count)
	}

	if err := referrals.MarkConverted(ctx, uuid.New(), time.Now().UTC()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("mark converted on missing id: got %v, want ErrNotFound", err)
	}
}
