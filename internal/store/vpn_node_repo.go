// Package store: PostgreSQL-backed implementation of domain.VPNNodeRepository.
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

type vpnNodeRepository struct {
	pool *pgxpool.Pool
}

// NewVPNNodeRepository constructs a pgx-backed VPNNodeRepository.
func NewVPNNodeRepository(pool *pgxpool.Pool) domain.VPNNodeRepository {
	return &vpnNodeRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
func (r *vpnNodeRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

const vpnNodeSelect = `
SELECT id, name, region, marzban_url, is_active,
       last_health_check_at, health_status, created_at
FROM vpn_nodes
`

// ListActive returns all VPN nodes flagged as active.
func (r *vpnNodeRepository) ListActive(ctx context.Context) ([]*domain.VPNNode, error) {
	rows, err := r.q(ctx).Query(ctx, vpnNodeSelect+`WHERE is_active = TRUE ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("store: query active vpn nodes: %w", err)
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[domain.VPNNode])
	if err != nil {
		return nil, fmt.Errorf("store: scan vpn nodes: %w", err)
	}
	return nodes, nil
}

// GetByID fetches a single VPN node by primary key.
func (r *vpnNodeRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.VPNNode, error) {
	rows, err := r.q(ctx).Query(ctx, vpnNodeSelect+`WHERE id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("store: query vpn node by id: %w", err)
	}
	node, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.VPNNode])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, fmt.Errorf("store: scan vpn node: %w", err)
	}
	return node, nil
}

// UpdateHealth records the result of the most recent health probe.
func (r *vpnNodeRepository) UpdateHealth(
	ctx context.Context,
	id uuid.UUID,
	status domain.HealthStatus,
	checkedAt time.Time,
) error {
	const q = `
		UPDATE vpn_nodes
		SET health_status = $1, last_health_check_at = $2
		WHERE id = $3
	`
	tag, err := r.q(ctx).Exec(ctx, q, status, checkedAt, id)
	if err != nil {
		return fmt.Errorf("store: update vpn node health: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}
