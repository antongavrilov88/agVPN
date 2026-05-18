// Package mocks: ReferralRewardRepository test double.
package mocks

import (
	"context"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// ReferralRewardRepository is a hand-written mock of domain.ReferralRewardRepository.
type ReferralRewardRepository struct {
	CreateFn                 func(ctx context.Context, reward *domain.ReferralReward) error
	SumGrantedDaysByUserIDFn func(ctx context.Context, userID uuid.UUID) (int, error)
}

var _ domain.ReferralRewardRepository = (*ReferralRewardRepository)(nil)

// Create invokes CreateFn or returns nil if unset.
func (m *ReferralRewardRepository) Create(ctx context.Context, reward *domain.ReferralReward) error {
	if m.CreateFn == nil {
		return nil
	}
	return m.CreateFn(ctx, reward)
}

// SumGrantedDaysByUserID invokes SumGrantedDaysByUserIDFn or returns 0 if unset.
func (m *ReferralRewardRepository) SumGrantedDaysByUserID(ctx context.Context, userID uuid.UUID) (int, error) {
	if m.SumGrantedDaysByUserIDFn == nil {
		return 0, nil
	}
	return m.SumGrantedDaysByUserIDFn(ctx, userID)
}
