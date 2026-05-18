// Package mocks: ReferralRepository test double.
package mocks

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// ReferralRepository is a hand-written mock of domain.ReferralRepository.
type ReferralRepository struct {
	CreateFn                   func(ctx context.Context, referral *domain.Referral) error
	GetByRefereeIDFn           func(ctx context.Context, refereeUserID uuid.UUID) (*domain.Referral, error)
	MarkConvertedFn            func(ctx context.Context, id uuid.UUID, at time.Time) error
	CountConvertedByReferrerFn func(ctx context.Context, referrerUserID uuid.UUID) (int, error)
	ListReferrersFn            func(ctx context.Context) ([]uuid.UUID, error)
}

var _ domain.ReferralRepository = (*ReferralRepository)(nil)

// Create invokes CreateFn or returns nil if unset.
func (m *ReferralRepository) Create(ctx context.Context, referral *domain.Referral) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, referral)
}

// GetByRefereeID invokes GetByRefereeIDFn or returns (nil, nil) if unset.
func (m *ReferralRepository) GetByRefereeID(ctx context.Context, refereeUserID uuid.UUID) (*domain.Referral, error) {
	if m.GetByRefereeIDFn == nil {
		return nil, nil
	}
	return m.GetByRefereeIDFn(ctx, refereeUserID)
}

// MarkConverted invokes MarkConvertedFn or returns nil if unset.
func (m *ReferralRepository) MarkConverted(ctx context.Context, id uuid.UUID, at time.Time) error {
	if m.MarkConvertedFn == nil {
		return nil
	}
	return m.MarkConvertedFn(ctx, id, at)
}

// CountConvertedByReferrer invokes CountConvertedByReferrerFn or returns 0 if unset.
func (m *ReferralRepository) CountConvertedByReferrer(ctx context.Context, referrerUserID uuid.UUID) (int, error) {
	if m.CountConvertedByReferrerFn == nil {
		return 0, nil
	}
	return m.CountConvertedByReferrerFn(ctx, referrerUserID)
}

// ListReferrers invokes ListReferrersFn or returns (nil, nil) if unset.
func (m *ReferralRepository) ListReferrers(ctx context.Context) ([]uuid.UUID, error) {
	if m.ListReferrersFn == nil {
		return nil, nil
	}
	return m.ListReferrersFn(ctx)
}
