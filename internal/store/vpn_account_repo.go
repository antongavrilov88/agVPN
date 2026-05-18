// Package store: PostgreSQL-backed implementation of domain.VPNAccountRepository.
package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

type vpnAccountRepository struct {
	pool *pgxpool.Pool
}

// NewVPNAccountRepository constructs a pgx-backed VPNAccountRepository.
func NewVPNAccountRepository(pool *pgxpool.Pool) domain.VPNAccountRepository {
	return &vpnAccountRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
func (r *vpnAccountRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

const vpnAccountSelect = `
SELECT id, user_id, node_id, marzban_username, subscription_url,
       is_active, created_at
FROM vpn_accounts
`

// Create inserts a new VPN account.
func (r *vpnAccountRepository) Create(ctx context.Context, account *domain.VPNAccount) error {
	const q = `
		INSERT INTO vpn_accounts
			(id, user_id, node_id, marzban_username, subscription_url, is_active, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`
	if account.ID == uuid.Nil {
		account.ID = uuid.New()
	}
	if account.CreatedAt.IsZero() {
		account.CreatedAt = time.Now().UTC()
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		account.ID, account.UserID, account.NodeID,
		account.MarzbanUsername, account.SubscriptionURL,
		account.IsActive, account.CreatedAt,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create vpn account: %w", err)
	}
	return nil
}

// GetByUserID returns all VPN accounts owned by the user, regardless of
// active state. Result may be empty.
func (r *vpnAccountRepository) GetByUserID(ctx context.Context, userID uuid.UUID) ([]*domain.VPNAccount, error) {
	rows, err := r.q(ctx).Query(ctx,
		vpnAccountSelect+`WHERE user_id = $1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: query vpn accounts: %w", err)
	}
	accounts, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[domain.VPNAccount])
	if err != nil {
		return nil, fmt.Errorf("store: scan vpn accounts: %w", err)
	}
	return accounts, nil
}

// DeactivateByUserID flips is_active=false on every account owned by the user.
func (r *vpnAccountRepository) DeactivateByUserID(ctx context.Context, userID uuid.UUID) error {
	const q = `UPDATE vpn_accounts SET is_active = FALSE WHERE user_id = $1`
	if _, err := r.q(ctx).Exec(ctx, q, userID); err != nil {
		return fmt.Errorf("store: deactivate vpn accounts: %w", err)
	}
	return nil
}
