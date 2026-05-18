// Package mocks: PromoCodeRepository test double.
package mocks

import (
	"context"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// PromoCodeRepository is a hand-written mock of domain.PromoCodeRepository.
type PromoCodeRepository struct {
	CreateFn          func(ctx context.Context, code *domain.PromoCode) error
	GetByCodeFn       func(ctx context.Context, code string) (*domain.PromoCode, error)
	AtomicIncrementFn func(ctx context.Context, id uuid.UUID) error
}

var _ domain.PromoCodeRepository = (*PromoCodeRepository)(nil)

// Create invokes CreateFn or returns nil if unset.
func (m *PromoCodeRepository) Create(ctx context.Context, code *domain.PromoCode) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, code)
}

// GetByCode invokes GetByCodeFn or returns (nil, nil) if unset.
func (m *PromoCodeRepository) GetByCode(ctx context.Context, code string) (*domain.PromoCode, error) {
	if m.GetByCodeFn == nil {
		return nil, nil
	}
	return m.GetByCodeFn(ctx, code)
}

// AtomicIncrement invokes AtomicIncrementFn or returns nil if unset.
func (m *PromoCodeRepository) AtomicIncrement(ctx context.Context, id uuid.UUID) error {
	if m.AtomicIncrementFn == nil {
		return nil
	}
	return m.AtomicIncrementFn(ctx, id)
}
