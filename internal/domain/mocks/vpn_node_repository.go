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
	ListActiveFn       func(ctx context.Context) ([]*domain.VPNNode, error)
	GetByIDFn          func(ctx context.Context, id uuid.UUID) (*domain.VPNNode, error)
	UpdateHealthFn     func(ctx context.Context, id uuid.UUID, status domain.HealthStatus, checkedAt time.Time) error
	CreateFn           func(ctx context.Context, node *domain.VPNNode) error
	ListFn             func(ctx context.Context) ([]*domain.VPNNode, error)
	SetActiveFn        func(ctx context.Context, id uuid.UUID, active bool) error
	DeleteIfInactiveFn func(ctx context.Context, id uuid.UUID) error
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

// Create invokes CreateFn or returns nil if unset.
func (m *VPNNodeRepository) Create(ctx context.Context, node *domain.VPNNode) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, node)
}

// List invokes ListFn or returns (nil, nil) if unset.
func (m *VPNNodeRepository) List(ctx context.Context) ([]*domain.VPNNode, error) {
	if m.ListFn == nil {
		return nil, nil
	}
	return m.ListFn(ctx)
}

// SetActive invokes SetActiveFn or returns nil if unset.
func (m *VPNNodeRepository) SetActive(ctx context.Context, id uuid.UUID, active bool) error {
	if m.SetActiveFn == nil {
		return nil
	}
	return m.SetActiveFn(ctx, id, active)
}

// DeleteIfInactive invokes DeleteIfInactiveFn or returns nil if unset.
func (m *VPNNodeRepository) DeleteIfInactive(ctx context.Context, id uuid.UUID) error {
	if m.DeleteIfInactiveFn == nil {
		return nil
	}
	return m.DeleteIfInactiveFn(ctx, id)
}
