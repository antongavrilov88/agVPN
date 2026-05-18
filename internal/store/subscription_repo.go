// Package store: PostgreSQL-backed implementation of domain.SubscriptionRepository.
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

type subscriptionRepository struct {
	pool *pgxpool.Pool
}

// NewSubscriptionRepository constructs a pgx-backed SubscriptionRepository.
func NewSubscriptionRepository(pool *pgxpool.Pool) domain.SubscriptionRepository {
	return &subscriptionRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
func (r *subscriptionRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

// subscriptionSelect normalises the nullable payment_ref column to a
// guaranteed-non-NULL projection so the string scan target is safe.
const subscriptionSelect = `
SELECT id, user_id, status, plan_id, starts_at, ends_at,
       payment_provider, COALESCE(payment_ref, '') AS payment_ref,
       version, created_at
FROM subscriptions
`

// Create inserts a new subscription. Allocates ID/created_at if absent and
// defaults version to 0.
func (r *subscriptionRepository) Create(ctx context.Context, sub *domain.Subscription) error {
	const q = `
		INSERT INTO subscriptions
			(id, user_id, status, plan_id, starts_at, ends_at,
			 payment_provider, payment_ref, version, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`
	if sub.ID == uuid.Nil {
		sub.ID = uuid.New()
	}
	if sub.CreatedAt.IsZero() {
		sub.CreatedAt = time.Now().UTC()
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		sub.ID, sub.UserID, sub.Status, sub.PlanID,
		sub.StartsAt, sub.EndsAt, sub.PaymentProvider, sub.PaymentRef,
		sub.Version, sub.CreatedAt,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create subscription: %w", err)
	}
	return nil
}

// GetActiveByUserID returns the user's currently-active subscription, or
// ErrNotFound if none. If multiple active rows somehow exist, returns the
// one with the latest ends_at.
func (r *subscriptionRepository) GetActiveByUserID(ctx context.Context, userID uuid.UUID) (*domain.Subscription, error) {
	rows, err := r.q(ctx).Query(ctx,
		subscriptionSelect+`
			WHERE user_id = $1 AND status = $2 AND ends_at > NOW()
			ORDER BY ends_at DESC
			LIMIT 1
		`, userID, domain.SubscriptionStatusActive)
	if err != nil {
		return nil, fmt.Errorf("store: query active subscription: %w", err)
	}
	sub, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.Subscription])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan subscription: %w", err)
	}
	return sub, nil
}

// GetByID fetches a subscription by primary key.
func (r *subscriptionRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.Subscription, error) {
	rows, err := r.q(ctx).Query(ctx, subscriptionSelect+`WHERE id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("store: query subscription by id: %w", err)
	}
	sub, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.Subscription])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan subscription: %w", err)
	}
	return sub, nil
}

// UpdateStatus performs an optimistic-lock update. Postgres serialises
// concurrent UPDATEs against the same row, so the second writer sees the
// freshly-incremented version and its WHERE clause matches zero rows.
func (r *subscriptionRepository) UpdateStatus(
	ctx context.Context,
	id uuid.UUID,
	status domain.SubscriptionStatus,
	version int,
) error {
	const q = `
		UPDATE subscriptions
		SET status = $1, version = version + 1
		WHERE id = $2 AND version = $3
	`
	tag, err := r.q(ctx).Exec(ctx, q, status, id, version)
	if err != nil {
		return fmt.Errorf("store: update subscription status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrVersionConflict
	}
	return nil
}

// ExtendEndsAt performs an optimistic-lock update that pushes ends_at
// forward and bumps the version counter. Same race-safety story as
// UpdateStatus: a concurrent writer at the same expected version loses.
func (r *subscriptionRepository) ExtendEndsAt(
	ctx context.Context,
	id uuid.UUID,
	newEndsAt time.Time,
	version int,
) error {
	const q = `
		UPDATE subscriptions
		SET ends_at = $1, version = version + 1
		WHERE id = $2 AND version = $3
	`
	tag, err := r.q(ctx).Exec(ctx, q, newEndsAt, id, version)
	if err != nil {
		return fmt.Errorf("store: extend subscription ends_at: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrVersionConflict
	}
	return nil
}

// ListExpiring returns active subscriptions whose ends_at falls before the
// supplied cutoff. Used by the expiry sweeper.
func (r *subscriptionRepository) ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error) {
	rows, err := r.q(ctx).Query(ctx,
		subscriptionSelect+`
			WHERE status = $1 AND ends_at < $2
			ORDER BY ends_at ASC
		`, domain.SubscriptionStatusActive, before)
	if err != nil {
		return nil, fmt.Errorf("store: query expiring subscriptions: %w", err)
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[domain.Subscription])
	if err != nil {
		return nil, fmt.Errorf("store: scan expiring subscriptions: %w", err)
	}
	return subs, nil
}

// List returns subscriptions for the admin dashboard. If status is empty the
// filter is dropped; otherwise rows are filtered by status. Ordered by
// created_at DESC so the most recent activity sits at the top.
func (r *subscriptionRepository) List(
	ctx context.Context,
	status domain.SubscriptionStatus,
	offset, limit int,
) ([]*domain.Subscription, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if status == "" {
		rows, err = r.q(ctx).Query(ctx,
			subscriptionSelect+`ORDER BY created_at DESC OFFSET $1 LIMIT $2`,
			offset, limit,
		)
	} else {
		rows, err = r.q(ctx).Query(ctx,
			subscriptionSelect+`WHERE status = $1 ORDER BY created_at DESC OFFSET $2 LIMIT $3`,
			status, offset, limit,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("store: query subscriptions list: %w", err)
	}
	subs, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[domain.Subscription])
	if err != nil {
		return nil, fmt.Errorf("store: scan subscriptions list: %w", err)
	}
	return subs, nil
}

// CountByStatus returns the number of subscriptions in the given status.
func (r *subscriptionRepository) CountByStatus(ctx context.Context, status domain.SubscriptionStatus) (int, error) {
	const q = `SELECT COUNT(*) FROM subscriptions WHERE status = $1`
	var n int
	if err := r.q(ctx).QueryRow(ctx, q, status).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count subscriptions by status: %w", err)
	}
	return n, nil
}

// CountExpiringBetween returns the number of active subscriptions whose
// ends_at falls between from and to (inclusive on both ends).
func (r *subscriptionRepository) CountExpiringBetween(ctx context.Context, from, to time.Time) (int, error) {
	const q = `
		SELECT COUNT(*) FROM subscriptions
		WHERE status = $1 AND ends_at BETWEEN $2 AND $3
	`
	var n int
	if err := r.q(ctx).QueryRow(ctx, q, domain.SubscriptionStatusActive, from, to).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count expiring between: %w", err)
	}
	return n, nil
}
