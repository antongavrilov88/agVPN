// Package store: PostgreSQL-backed implementation of domain.ReferralRewardRepository.
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

type referralRewardRepository struct {
	pool *pgxpool.Pool
}

// NewReferralRewardRepository constructs a pgx-backed ReferralRewardRepository.
func NewReferralRewardRepository(pool *pgxpool.Pool) domain.ReferralRewardRepository {
	return &referralRewardRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
func (r *referralRewardRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

// Create inserts a new reward grant.
func (r *referralRewardRepository) Create(ctx context.Context, reward *domain.ReferralReward) error {
	const q = `
		INSERT INTO referral_rewards
			(id, user_id, trigger_type, days_granted, source_referral_id, granted_at)
		VALUES ($1, $2, $3, $4, $5, $6)
	`
	if reward.ID == uuid.Nil {
		reward.ID = uuid.New()
	}
	if reward.GrantedAt.IsZero() {
		reward.GrantedAt = time.Now().UTC()
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		reward.ID, reward.UserID, reward.TriggerType, reward.DaysGranted,
		reward.SourceReferralID, reward.GrantedAt,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create referral reward: %w", err)
	}
	return nil
}

// SumGrantedDaysByUserID returns the total days_granted across all rewards
// for the user. Missing user → 0.
func (r *referralRewardRepository) SumGrantedDaysByUserID(ctx context.Context, userID uuid.UUID) (int, error) {
	const q = `
		SELECT COALESCE(SUM(days_granted), 0)
		FROM referral_rewards
		WHERE user_id = $1
	`
	var total int
	if err := r.q(ctx).QueryRow(ctx, q, userID).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: sum referral reward days: %w", err)
	}
	return total, nil
}
