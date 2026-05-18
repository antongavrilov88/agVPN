// Package mocks: VPNNodeRepository test double.
package mocks

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// VPNNodeRepository is a hand-written mock of domain.VPNNodeRepository.
type VPNNodeRepository struct {
	ListActiveFn   func(ctx context.Context) ([]*domain.VPNNode, error)
	GetByIDFn      func(ctx context.Context, id uuid.UUID) (*domain.VPNNode, error)
	UpdateHealthFn func(ctx context.Context, id uuid.UUID, status domain.HealthStatus, checkedAt time.Time) error
}

var _ domain.VPNNodeRepository = (*VPNNodeRepository)(nil)

// ListActive invokes ListActiveFn or returns (nil, nil) if unset.
func (m *VPNNodeRepository) ListActive(ctx context.Context) ([]*domain.VPNNode, error) {
	if m.ListActiveFn == nil {
		return nil, nil
	}
	return m.ListActiveFn(ctx)
}

// GetByID invokes GetByIDFn or returns (nil, nil) if unset.
func (m *VPNNodeRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.VPNNode, error) {
	if m.GetByIDFn == nil {
		return nil, nil
	}
	return m.GetByIDFn(ctx, id)
}

// UpdateHealth invokes UpdateHealthFn or returns nil if unset.
func (m *VPNNodeRepository) UpdateHealth(
	ctx context.Context,
	id uuid.UUID,
	status domain.HealthStatus,
	checkedAt time.Time,
) error {
	if m.UpdateHealthFn == nil {
		return nil
	}
	return m.UpdateHealthFn(ctx, id, status, checkedAt)
}
