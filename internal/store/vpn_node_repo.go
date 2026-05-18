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

// Create inserts a new node. Allocates ID/created_at if absent.
func (r *vpnNodeRepository) Create(ctx context.Context, node *domain.VPNNode) error {
	const q = `
		INSERT INTO vpn_nodes
			(id, name, region, marzban_url, is_active,
			 last_health_check_at, health_status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`
	if node.ID == uuid.Nil {
		node.ID = uuid.New()
	}
	if node.CreatedAt.IsZero() {
		node.CreatedAt = time.Now().UTC()
	}
	if node.HealthStatus == "" {
		node.HealthStatus = domain.HealthStatusHealthy
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		node.ID, node.Name, node.Region, node.MarzbanURL, node.IsActive,
		node.LastHealthCheckAt, node.HealthStatus, node.CreatedAt,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: create vpn node: %w", err)
	}
	return nil
}

// List returns every VPN node, regardless of is_active, ordered by name.
func (r *vpnNodeRepository) List(ctx context.Context) ([]*domain.VPNNode, error) {
	rows, err := r.q(ctx).Query(ctx, vpnNodeSelect+`ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("store: query vpn nodes list: %w", err)
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[domain.VPNNode])
	if err != nil {
		return nil, fmt.Errorf("store: scan vpn nodes list: %w", err)
	}
	return nodes, nil
}

// SetActive flips is_active for the supplied node id. Idempotent.
func (r *vpnNodeRepository) SetActive(ctx context.Context, id uuid.UUID, active bool) error {
	const q = `UPDATE vpn_nodes SET is_active = $2 WHERE id = $1`
	tag, err := r.q(ctx).Exec(ctx, q, id, active)
	if err != nil {
		return fmt.Errorf("store: set vpn node active: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// DeleteIfInactive removes the row only when is_active = false. Same
// predicate-in-DELETE shape as PromoCodeRepository.DeleteIfUnused: the
// existence probe disambiguates ErrNotFound from ErrNodeActive when the
// DELETE returned zero rows.
func (r *vpnNodeRepository) DeleteIfInactive(ctx context.Context, id uuid.UUID) error {
	const delQ = `DELETE FROM vpn_nodes WHERE id = $1 AND is_active = FALSE`
	tag, err := r.q(ctx).Exec(ctx, delQ, id)
	if err != nil {
		return fmt.Errorf("store: delete vpn node if inactive: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	const existsQ = `SELECT 1 FROM vpn_nodes WHERE id = $1`
	var dummy int
	if err := r.q(ctx).QueryRow(ctx, existsQ, id).Scan(&dummy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return fmt.Errorf("store: probe vpn node existence: %w", err)
	}
	return domain.ErrNodeActive
}
