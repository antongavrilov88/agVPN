// Package store: PostgreSQL-backed implementation of domain.UserRepository.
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

type userRepository struct {
	pool *pgxpool.Pool
}

// NewUserRepository constructs a pgx-backed UserRepository. Returns the
// interface type so callers depend only on the contract in domain.
func NewUserRepository(pool *pgxpool.Pool) domain.UserRepository {
	return &userRepository{pool: pool}
}

// q returns the executor to use for this call: the in-flight transaction if
// the caller has wrapped ctx via store.ContextWithTx, otherwise the pool.
func (r *userRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

// userSelect is the canonical projection used by all read methods. The
// COALESCE keeps NULL usernames from breaking the string scan target.
const userSelect = `
SELECT id, telegram_id, COALESCE(username, '') AS username,
       created_at, updated_at, deleted_at
FROM users
`

// Create inserts a new user record. Generates a UUID and timestamps if the
// caller left them zero.
func (r *userRepository) Create(ctx context.Context, user *domain.User) error {
	const q = `
		INSERT INTO users (id, telegram_id, username, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`
	if user.ID == uuid.Nil {
		user.ID = uuid.New()
	}
	now := time.Now().UTC()
	if user.CreatedAt.IsZero() {
		user.CreatedAt = now
	}
	if user.UpdatedAt.IsZero() {
		user.UpdatedAt = now
	}
	if _, err := r.q(ctx).Exec(ctx, q, user.ID, user.TelegramID, user.Username, user.CreatedAt, user.UpdatedAt); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create user: %w", err)
	}
	return nil
}

// GetByID fetches a user by primary key.
func (r *userRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	rows, err := r.q(ctx).Query(ctx, userSelect+`WHERE id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("store: query user by id: %w", err)
	}
	user, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.User])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan user: %w", err)
	}
	return user, nil
}

// GetByTelegramID fetches a user by Telegram ID.
func (r *userRepository) GetByTelegramID(ctx context.Context, telegramID int64) (*domain.User, error) {
	rows, err := r.q(ctx).Query(ctx, userSelect+`WHERE telegram_id = $1`, telegramID)
	if err != nil {
		return nil, fmt.Errorf("store: query user by telegram_id: %w", err)
	}
	user, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.User])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan user: %w", err)
	}
	return user, nil
}

// SoftDelete sets deleted_at = NOW() and bumps updated_at. Idempotent.
func (r *userRepository) SoftDelete(ctx context.Context, id uuid.UUID) error {
	const q = `
		UPDATE users
		SET deleted_at = NOW(), updated_at = NOW()
		WHERE id = $1
	`
	if _, err := r.q(ctx).Exec(ctx, q, id); err != nil {
		return fmt.Errorf("store: soft delete user: %w", err)
	}
	return nil
}

// ListWithActiveEnd projects users + their currently-active ends_at via a
// single LEFT JOIN against subscriptions. The join predicate filters on
// status='active' AND ends_at > NOW() so a user with only expired or
// cancelled subs returns NULL for active_ends_at.
//
// The pgx scan target is domain.UserWithActiveEnd (embeds User, adds
// ActiveEndsAt *time.Time). The SELECT column order matches the embedded
// User's db tags plus the trailing active_ends_at — RowToStructByName uses
// names, not positions, but we keep the order readable.
func (r *userRepository) ListWithActiveEnd(ctx context.Context, offset, limit int) ([]domain.UserWithActiveEnd, error) {
	const q = `
		SELECT u.id, u.telegram_id, COALESCE(u.username, '') AS username,
		       u.created_at, u.updated_at, u.deleted_at,
		       s.ends_at AS active_ends_at
		FROM users u
		LEFT JOIN subscriptions s
		  ON s.user_id = u.id
		 AND s.status = 'active'
		 AND s.ends_at > NOW()
		WHERE u.deleted_at IS NULL
		ORDER BY u.created_at DESC
		OFFSET $1 LIMIT $2
	`
	rows, err := r.q(ctx).Query(ctx, q, offset, limit)
	if err != nil {
		return nil, fmt.Errorf("store: query users with active end: %w", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowToStructByName[domain.UserWithActiveEnd])
	if err != nil {
		return nil, fmt.Errorf("store: scan users with active end: %w", err)
	}
	return users, nil
}

// Count returns the number of non-deleted users.
func (r *userRepository) Count(ctx context.Context) (int, error) {
	const q = `SELECT COUNT(*) FROM users WHERE deleted_at IS NULL`
	var n int
	if err := r.q(ctx).QueryRow(ctx, q).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count users: %w", err)
	}
	return n, nil
}
