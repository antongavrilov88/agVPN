// Package mocks: SubscriptionRepository test double.
package mocks

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// SubscriptionRepository is a hand-written mock of domain.SubscriptionRepository.
type SubscriptionRepository struct {
	CreateFn               func(ctx context.Context, sub *domain.Subscription) error
	GetActiveByUserIDFn    func(ctx context.Context, userID uuid.UUID) (*domain.Subscription, error)
	GetByIDFn              func(ctx context.Context, id uuid.UUID) (*domain.Subscription, error)
	UpdateStatusFn         func(ctx context.Context, id uuid.UUID, status domain.SubscriptionStatus, version int) error
	ExtendEndsAtFn         func(ctx context.Context, id uuid.UUID, newEndsAt time.Time, version int) error
	ListExpiringFn         func(ctx context.Context, before time.Time) ([]*domain.Subscription, error)
	ListFn                 func(ctx context.Context, status domain.SubscriptionStatus, offset, limit int) ([]*domain.Subscription, error)
	CountByStatusFn        func(ctx context.Context, status domain.SubscriptionStatus) (int, error)
	CountExpiringBetweenFn func(ctx context.Context, from, to time.Time) (int, error)
}

var _ domain.SubscriptionRepository = (*SubscriptionRepository)(nil)

// Create invokes CreateFn or returns nil if unset.
func (m *SubscriptionRepository) Create(ctx context.Context, sub *domain.Subscription) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, sub)
}

// GetActiveByUserID invokes GetActiveByUserIDFn or returns (nil, nil) if unset.
func (m *SubscriptionRepository) GetActiveByUserID(ctx context.Context, userID uuid.UUID) (*domain.Subscription, error) {
	if m.GetActiveByUserIDFn == nil {
		return nil, nil
	}
	return m.GetActiveByUserIDFn(ctx, userID)
}

// GetByID invokes GetByIDFn or returns (nil, nil) if unset.
func (m *SubscriptionRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.Subscription, error) {
	if m.GetByIDFn == nil {
		return nil, nil
	}
	return m.GetByIDFn(ctx, id)
}

// UpdateStatus invokes UpdateStatusFn or returns nil if unset.
func (m *SubscriptionRepository) UpdateStatus(
	ctx context.Context,
	id uuid.UUID,
	status domain.SubscriptionStatus,
	version int,
) error {
	if m.UpdateStatusFn == nil {
		return nil
	}
	return m.UpdateStatusFn(ctx, id, status, version)
}

// ExtendEndsAt invokes ExtendEndsAtFn or returns nil if unset.
func (m *SubscriptionRepository) ExtendEndsAt(
	ctx context.Context,
	id uuid.UUID,
	newEndsAt time.Time,
	version int,
) error {
	if m.ExtendEndsAtFn == nil {
		return nil
	}
	return m.ExtendEndsAtFn(ctx, id, newEndsAt, version)
}

// ListExpiring invokes ListExpiringFn or returns (nil, nil) if unset.
func (m *SubscriptionRepository) ListExpiring(ctx context.Context, before time.Time) ([]*domain.Subscription, error) {
	if m.ListExpiringFn == nil {
		return nil, nil
	}
	return m.ListExpiringFn(ctx, before)
}

// List invokes ListFn or returns (nil, nil) if unset.
func (m *SubscriptionRepository) List(
	ctx context.Context,
	status domain.SubscriptionStatus,
	offset, limit int,
) ([]*domain.Subscription, error) {
	if m.ListFn == nil {
		return nil, nil
	}
	return m.ListFn(ctx, status, offset, limit)
}

// CountByStatus invokes CountByStatusFn or returns (0, nil) if unset.
func (m *SubscriptionRepository) CountByStatus(ctx context.Context, status domain.SubscriptionStatus) (int, error) {
	if m.CountByStatusFn == nil {
		return 0, nil
	}
	return m.CountByStatusFn(ctx, status)
}

// CountExpiringBetween invokes CountExpiringBetweenFn or returns (0, nil) if unset.
func (m *SubscriptionRepository) CountExpiringBetween(ctx context.Context, from, to time.Time) (int, error) {
	if m.CountExpiringBetweenFn == nil {
		return 0, nil
	}
	return m.CountExpiringBetweenFn(ctx, from, to)
}
