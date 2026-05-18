// Package promotions: PromoService — promo-code redemption and per-user
// referral-code minting.
//
// RedeemCode runs GetByCode → IsUsable check (for nice error mapping) →
// AtomicIncrement (the actual race-safe claim). The IsUsable check is NOT
// the guarantee — AtomicIncrement's predicate is. The pre-check just lets
// us return a more specific error (Expired vs Exhausted) than "Exhausted
// for everything that doesn't increment".
//
// GenerateUserCode uses deterministic-id-via-create-then-recover: compute a
// stable code from the user, try Create, and on ErrAlreadyExists fall back
// to GetByCode. This avoids the SELECT-then-INSERT race a "check first"
// approach would carry, AND keeps the PromoCodeRepository interface
// minimal (no GetByCreatedByUserID needed).
package promotions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// maxGeneratedCodeLen caps the on-disk code length. 20 chars fits comfortably
// in marketing collateral (QR codes, copy-paste links) while still leaving
// 12 chars of suffix after the 8-char UUID prefix and the dash separator.
const maxGeneratedCodeLen = 20

// PromoService owns promo-code redemption and the per-user referral-code
// lifecycle. It does not own subscriptions — billing layers consume the
// PromoCode returned by RedeemCode to decide what to grant.
type PromoService struct {
	promoCodes domain.PromoCodeRepository
	logger     zerolog.Logger
}

// NewPromoService wires PromoService. Only the promo-code repository is
// required — rewards and transactor were intentionally dropped because no
// method needs them (referral reward grants live in ReferralService, and
// neither RedeemCode nor GenerateUserCode performs a multi-write op).
func NewPromoService(
	promoCodes domain.PromoCodeRepository,
	logger zerolog.Logger,
) *PromoService {
	return &PromoService{
		promoCodes: promoCodes,
		logger:     logger.With().Str("component", "promotions").Logger(),
	}
}

// RedeemCode validates and atomically claims a promo-code slot. The
// returned PromoCode carries the discount type and value so the calling
// billing flow knows what to grant.
//
// Error mapping:
//   - unknown code     → ErrPromoInvalid
//   - past expires_at  → ErrPromoExpired
//   - max_uses reached → ErrPromoExhausted (raised either by the pre-check
//     OR by AtomicIncrement losing the race for the last slot)
func (s *PromoService) RedeemCode(ctx context.Context, code string) (*domain.PromoCode, error) {
	pc, err := s.promoCodes.GetByCode(ctx, code)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrPromoInvalid
		}
		return nil, fmt.Errorf("promotions: lookup code: %w", err)
	}

	// Pre-check is for error specificity only — the atomic guarantee is in
	// the UPDATE predicate. A concurrent redeemer can still race us past
	// the cap; AtomicIncrement returns ErrPromoExhausted in that case.
	if !pc.IsUsable() {
		if pc.ExpiresAt != nil && !pc.ExpiresAt.After(time.Now()) {
			return nil, domain.ErrPromoExpired
		}
		return nil, domain.ErrPromoExhausted
	}

	if err := s.promoCodes.AtomicIncrement(ctx, pc.ID); err != nil {
		// AtomicIncrement returns ErrPromoExhausted for any predicate
		// failure (cap reached OR expired between check and increment).
		// We propagate as-is — both cases are "you can't have this code".
		return nil, err
	}
	pc.UsesCount++
	return pc, nil
}

// GenerateUserCode returns the user's personal referral code, creating it
// on first call. The code is deterministic in (user.ID, user.Username):
// "<8-char UUID prefix>-<sanitized username uppercase>", capped at 20
// chars. discount_value=0 because the code itself is just a referral
// tracking handle — rewards are granted separately via ReferralService.
func (s *PromoService) GenerateUserCode(ctx context.Context, user *domain.User) (*domain.PromoCode, error) {
	code := buildUserCode(user)
	userID := user.ID
	candidate := &domain.PromoCode{
		Code:            code,
		CreatedByUserID: &userID,
		DiscountType:    domain.DiscountTypeCreditDays,
		DiscountValue:   0,
	}

	err := s.promoCodes.Create(ctx, candidate)
	if err == nil {
		return candidate, nil
	}
	if !errors.Is(err, domain.ErrAlreadyExists) {
		return nil, fmt.Errorf("promotions: create user code: %w", err)
	}

	// Already exists — that's the idempotent re-entry path, fetch and return.
	existing, getErr := s.promoCodes.GetByCode(ctx, code)
	if getErr != nil {
		return nil, fmt.Errorf("promotions: recover existing user code: %w", getErr)
	}
	return existing, nil
}

// buildUserCode produces the deterministic per-user referral code.
// Sanitization keeps [A-Z0-9] only — the UUID prefix already supplies the
// uniqueness budget, so stripping punctuation costs nothing.
func buildUserCode(user *domain.User) string {
	prefix := strings.ReplaceAll(user.ID.String(), "-", "")
	if len(prefix) >= 8 {
		prefix = prefix[:8]
	}
	prefix = strings.ToUpper(prefix)

	suffix := sanitizeUsername(user.Username)
	if suffix == "" {
		return prefix
	}

	full := prefix + "-" + suffix
	if len(full) > maxGeneratedCodeLen {
		full = full[:maxGeneratedCodeLen]
	}
	return full
}

func sanitizeUsername(u string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(u) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		}
	}
	return b.String()
}
