// Package store: PostgreSQL-backed implementation of domain.ReferralRepository.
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

type referralRepository struct {
	pool *pgxpool.Pool
}

// NewReferralRepository constructs a pgx-backed ReferralRepository.
func NewReferralRepository(pool *pgxpool.Pool) domain.ReferralRepository {
	return &referralRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
func (r *referralRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

const referralSelect = `
SELECT id, referrer_user_id, referee_user_id, promo_code_id,
       converted_at, created_at
FROM referrals
`

// Create inserts a new referral edge.
func (r *referralRepository) Create(ctx context.Context, ref *domain.Referral) error {
	const q = `
		INSERT INTO referrals
			(id, referrer_user_id, referee_user_id, promo_code_id, converted_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`
	if ref.ID == uuid.Nil {
		ref.ID = uuid.New()
	}
	if ref.CreatedAt.IsZero() {
		ref.CreatedAt = time.Now().UTC()
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		ref.ID, ref.ReferrerUserID, ref.RefereeUserID, ref.PromoCodeID,
		ref.ConvertedAt, ref.CreatedAt,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create referral: %w", err)
	}
	return nil
}

// GetByRefereeID returns the referral edge whose referee_user_id matches.
func (r *referralRepository) GetByRefereeID(ctx context.Context, refereeUserID uuid.UUID) (*domain.Referral, error) {
	rows, err := r.q(ctx).Query(ctx, referralSelect+`WHERE referee_user_id = $1`, refereeUserID)
	if err != nil {
		return nil, fmt.Errorf("store: query referral by referee: %w", err)
	}
	ref, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.Referral])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan referral: %w", err)
	}
	return ref, nil
}

// MarkConverted stamps converted_at on the referral row.
func (r *referralRepository) MarkConverted(ctx context.Context, id uuid.UUID, at time.Time) error {
	const q = `UPDATE referrals SET converted_at = $1 WHERE id = $2`
	tag, err := r.q(ctx).Exec(ctx, q, at, id)
	if err != nil {
		return fmt.Errorf("store: mark referral converted: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// CountConvertedByReferrer returns the number of referrals by the given user
// whose converted_at is non-null.
func (r *referralRepository) CountConvertedByReferrer(ctx context.Context, referrerUserID uuid.UUID) (int, error) {
	const q = `
		SELECT COUNT(*)
		FROM referrals
		WHERE referrer_user_id = $1 AND converted_at IS NOT NULL
	`
	var n int
	if err := r.q(ctx).QueryRow(ctx, q, referrerUserID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count converted referrals: %w", err)
	}
	return n, nil
}

// ListReferrers returns the distinct set of referrer_user_id values across
// all converted referrals. Backs the monthly recurring-reward worker.
func (r *referralRepository) ListReferrers(ctx context.Context) ([]uuid.UUID, error) {
	const q = `
		SELECT DISTINCT referrer_user_id
		FROM referrals
		WHERE converted_at IS NOT NULL
	`
	rows, err := r.q(ctx).Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("store: list referrers: %w", err)
	}
	defer rows.Close()

	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan referrer id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate referrer ids: %w", err)
	}
	return ids, nil
}
