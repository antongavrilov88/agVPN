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
	ListFn            func(ctx context.Context, offset, limit int) ([]*domain.PromoCode, error)
	DeleteIfUnusedFn  func(ctx context.Context, id uuid.UUID) error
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

// List invokes ListFn or returns (nil, nil) if unset.
func (m *PromoCodeRepository) List(ctx context.Context, offset, limit int) ([]*domain.PromoCode, error) {
	if m.ListFn == nil {
		return nil, nil
	}
	return m.ListFn(ctx, offset, limit)
}

// DeleteIfUnused invokes DeleteIfUnusedFn or returns nil if unset.
func (m *PromoCodeRepository) DeleteIfUnused(ctx context.Context, id uuid.UUID) error {
	if m.DeleteIfUnusedFn == nil {
		return nil
	}
	return m.DeleteIfUnusedFn(ctx, id)
}
