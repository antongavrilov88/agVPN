// Package mocks: VPNAccountRepository test double.
package mocks

import (
	"context"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// VPNAccountRepository is a hand-written mock of domain.VPNAccountRepository.
type VPNAccountRepository struct {
	CreateFn             func(ctx context.Context, account *domain.VPNAccount) error
	GetByUserIDFn        func(ctx context.Context, userID uuid.UUID) ([]*domain.VPNAccount, error)
	DeactivateByUserIDFn func(ctx context.Context, userID uuid.UUID) error
}

var _ domain.VPNAccountRepository = (*VPNAccountRepository)(nil)

// Create invokes CreateFn or returns nil if unset.
func (m *VPNAccountRepository) Create(ctx context.Context, account *domain.VPNAccount) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, account)
}

// GetByUserID invokes GetByUserIDFn or returns (nil, nil) if unset.
func (m *VPNAccountRepository) GetByUserID(ctx context.Context, userID uuid.UUID) ([]*domain.VPNAccount, error) {
	if m.GetByUserIDFn == nil {
		return nil, nil
	}
	return m.GetByUserIDFn(ctx, userID)
}

// DeactivateByUserID invokes DeactivateByUserIDFn or returns nil if unset.
func (m *VPNAccountRepository) DeactivateByUserID(ctx context.Context, userID uuid.UUID) error {
	if m.DeactivateByUserIDFn == nil {
		return nil
	}
	return m.DeactivateByUserIDFn(ctx, userID)
}
