// Package mocks: UserRepository test double.
package mocks

import (
	"context"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// UserRepository is a hand-written mock of domain.UserRepository.
type UserRepository struct {
	CreateFn            func(ctx context.Context, user *domain.User) error
	GetByIDFn           func(ctx context.Context, id uuid.UUID) (*domain.User, error)
	GetByTelegramIDFn   func(ctx context.Context, telegramID int64) (*domain.User, error)
	SoftDeleteFn        func(ctx context.Context, id uuid.UUID) error
	ListWithActiveEndFn func(ctx context.Context, offset, limit int) ([]domain.UserWithActiveEnd, error)
	CountFn             func(ctx context.Context) (int, error)
}

var _ domain.UserRepository = (*UserRepository)(nil)

// Create invokes CreateFn or returns nil if it is unset.
func (m *UserRepository) Create(ctx context.Context, user *domain.User) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, user)
}

// GetByID invokes GetByIDFn or returns (nil, nil) if it is unset.
func (m *UserRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error) {
	if m.GetByIDFn == nil {
		return nil, nil
	}
	return m.GetByIDFn(ctx, id)
}

// GetByTelegramID invokes GetByTelegramIDFn or returns (nil, nil) if unset.
func (m *UserRepository) GetByTelegramID(ctx context.Context, telegramID int64) (*domain.User, error) {
	if m.GetByTelegramIDFn == nil {
		return nil, nil
	}
	return m.GetByTelegramIDFn(ctx, telegramID)
}

// SoftDelete invokes SoftDeleteFn or returns nil if it is unset.
func (m *UserRepository) SoftDelete(ctx context.Context, id uuid.UUID) error {
	if m.SoftDeleteFn == nil {
		return nil
	}
	return m.SoftDeleteFn(ctx, id)
}

// ListWithActiveEnd invokes ListWithActiveEndFn or returns (nil, nil) if unset.
func (m *UserRepository) ListWithActiveEnd(ctx context.Context, offset, limit int) ([]domain.UserWithActiveEnd, error) {
	if m.ListWithActiveEndFn == nil {
		return nil, nil
	}
	return m.ListWithActiveEndFn(ctx, offset, limit)
}

// Count invokes CountFn or returns (0, nil) if unset.
func (m *UserRepository) Count(ctx context.Context) (int, error) {
	if m.CountFn == nil {
		return 0, nil
	}
	return m.CountFn(ctx)
}
