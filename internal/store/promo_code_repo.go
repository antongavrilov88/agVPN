// Package store: PostgreSQL-backed implementation of domain.PromoCodeRepository.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

type promoCodeRepository struct {
	pool *pgxpool.Pool
}

// NewPromoCodeRepository constructs a pgx-backed PromoCodeRepository.
func NewPromoCodeRepository(pool *pgxpool.Pool) domain.PromoCodeRepository {
	return &promoCodeRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
func (r *promoCodeRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

const promoCodeSelect = `
SELECT id, code, created_by_user_id, discount_type, discount_value,
       max_uses, uses_count, expires_at, created_at
FROM promo_codes
`

// Create inserts a new promo code. The DB UNIQUE constraint on code surfaces
// as ErrAlreadyExists on collision.
func (r *promoCodeRepository) Create(ctx context.Context, code *domain.PromoCode) error {
	const q = `
		INSERT INTO promo_codes
			(id, code, created_by_user_id, discount_type, discount_value,
			 max_uses, uses_count, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`
	if code.ID == uuid.Nil {
		code.ID = uuid.New()
	}
	if code.CreatedAt.IsZero() {
		code.CreatedAt = time.Now().UTC()
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		code.ID, code.Code, code.CreatedByUserID, code.DiscountType,
		code.DiscountValue, code.MaxUses, code.UsesCount, code.ExpiresAt,
		code.CreatedAt,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create promo code: %w", err)
	}
	return nil
}

// GetByCode fetches a promo code by its textual code.
func (r *promoCodeRepository) GetByCode(ctx context.Context, code string) (*domain.PromoCode, error) {
	rows, err := r.q(ctx).Query(ctx, promoCodeSelect+`WHERE code = $1`, code)
	if err != nil {
		return nil, fmt.Errorf("store: query promo code: %w", err)
	}
	pc, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.PromoCode])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan promo code: %w", err)
	}
	return pc, nil
}

// AtomicIncrement bumps uses_count by 1 in a single UPDATE that re-validates
// max_uses and expires_at. The predicate runs inside the same statement so
// concurrent redeemers can't both succeed past the cap.
//
// RETURNING gives us a Scan target — pgx.ErrNoRows in that path means the
// WHERE clause filtered the row out (cap hit, expired, or unknown id), which
// we report as ErrPromoExhausted.
func (r *promoCodeRepository) AtomicIncrement(ctx context.Context, id uuid.UUID) error {
	const q = `
		UPDATE promo_codes
		SET uses_count = uses_count + 1
		WHERE id = $1
		  AND (max_uses IS NULL OR uses_count < max_uses)
		  AND (expires_at IS NULL OR expires_at > NOW())
		RETURNING id
	`
	var returnedID uuid.UUID
	if err := r.q(ctx).QueryRow(ctx, q, id).Scan(&returnedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrPromoExhausted
		}
		return fmt.Errorf("store: atomic increment promo code: %w", err)
	}
	return nil
}

// List returns promo codes ordered most-recent-first for the admin dashboard.
func (r *promoCodeRepository) List(ctx context.Context, offset, limit int) ([]*domain.PromoCode, error) {
	rows, err := r.q(ctx).Query(ctx,
		promoCodeSelect+`ORDER BY created_at DESC OFFSET $1 LIMIT $2`,
		offset, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("store: query promo codes list: %w", err)
	}
	codes, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[domain.PromoCode])
	if err != nil {
		return nil, fmt.Errorf("store: scan promo codes list: %w", err)
	}
	return codes, nil
}

// DeleteIfUnused removes the row only when uses_count = 0. The predicate runs
// inside the DELETE so a concurrent AtomicIncrement either commits before us
// (we see 0 rows affected → ErrPromoInUse) or commits after us (it sees no
// matching row → ErrPromoExhausted). Either way exactly one operation wins —
// the same race-safety story as AtomicIncrement, just for the delete side.
//
// Returns:
//   - nil               on a successful delete,
//   - ErrPromoInUse     when the row exists but uses_count > 0,
//   - ErrNotFound       when no row exists for the supplied id.
func (r *promoCodeRepository) DeleteIfUnused(ctx context.Context, id uuid.UUID) error {
	const delQ = `DELETE FROM promo_codes WHERE id = $1 AND uses_count = 0`
	tag, err := r.q(ctx).Exec(ctx, delQ, id)
	if err != nil {
		return fmt.Errorf("store: delete promo code if unused: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	// Zero rows affected — disambiguate ErrNotFound from ErrPromoInUse with a
	// single follow-up existence check. We accept that this leaks a small
	// window where a concurrent insert could materialise the row, but that
	// can only happen if id is reused — which would be a separate bug.
	const existsQ = `SELECT 1 FROM promo_codes WHERE id = $1`
	var dummy int
	if err := r.q(ctx).QueryRow(ctx, existsQ, id).Scan(&dummy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return fmt.Errorf("store: probe promo code existence: %w", err)
	}
	return domain.ErrPromoInUse
}
