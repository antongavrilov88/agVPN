// Package promotions: ReferralService — converts referral milestones and the
// monthly recurring drip into ReferralReward rows.
//
// ProcessMilestone is idempotent by design: it diffs the cumulative-days
// target for the user's current converted-referral count against the running
// SUM(days_granted) and inserts only the delta. Re-running for a user
// already at-or-above the target is a no-op.
//
// ProcessRecurring fans out a fixed monthly drip across every referrer with
// at least one converted referral. It is NOT idempotent within a month —
// callers are responsible for invoking it once per period (the worker
// schedule).
package promotions

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// ReferralService grants milestone and recurring credit-day rewards.
type ReferralService struct {
	referrals  domain.ReferralRepository
	rewards    domain.ReferralRewardRepository
	subs       domain.SubscriptionRepository
	transactor domain.Transactor
	logger     zerolog.Logger
}

// NewReferralService wires ReferralService. The subscription repo is held
// because the recurring drip will eventually condition on referee
// subscription state ("active paying"); the current implementation grants
// based purely on the converted-referral count.
func NewReferralService(
	referrals domain.ReferralRepository,
	rewards domain.ReferralRewardRepository,
	subs domain.SubscriptionRepository,
	transactor domain.Transactor,
	logger zerolog.Logger,
) *ReferralService {
	return &ReferralService{
		referrals:  referrals,
		rewards:    rewards,
		subs:       subs,
		transactor: transactor,
		logger:     logger.With().Str("component", "referrals").Logger(),
	}
}

// ProcessMilestone checks the referrer's total converted-referral count and
// grants the delta needed to reach the highest unlocked milestone tier's
// cumulative days. Idempotent: a second call with no new conversions
// computes a non-positive delta and inserts nothing.
func (s *ReferralService) ProcessMilestone(ctx context.Context, referrerUserID uuid.UUID) error {
	converted, err := s.referrals.CountConvertedByReferrer(ctx, referrerUserID)
	if err != nil {
		return fmt.Errorf("promotions: count converted referrals: %w", err)
	}

	target := highestUnlockedDays(converted)
	if target == 0 {
		return nil
	}

	alreadyGranted, err := s.rewards.SumGrantedDaysByUserID(ctx, referrerUserID)
	if err != nil {
		return fmt.Errorf("promotions: sum granted days: %w", err)
	}

	delta := target - alreadyGranted
	if delta <= 0 {
		return nil
	}

	return s.rewards.Create(ctx, &domain.ReferralReward{
		UserID:      referrerUserID,
		TriggerType: domain.ReferralTriggerMilestone,
		DaysGranted: delta,
	})
}

// GetStats returns the referrer's converted-referral count and the total
// reward days already granted. The bot's /referral screen renders these as
// a single "you've invited N friends and earned D bonus days" line.
func (s *ReferralService) GetStats(ctx context.Context, userID uuid.UUID) (int, int, error) {
	refs, err := s.referrals.CountConvertedByReferrer(ctx, userID)
	if err != nil {
		return 0, 0, fmt.Errorf("promotions: count converted referrals: %w", err)
	}
	days, err := s.rewards.SumGrantedDaysByUserID(ctx, userID)
	if err != nil {
		return 0, 0, fmt.Errorf("promotions: sum granted days: %w", err)
	}
	return refs, days, nil
}

// ProcessRecurring grants the monthly drip to every referrer with at least
// one converted referral. The grant per referrer is
// RecurringMonthlyDaysPerReferral × (converted-referral count).
//
// Idempotency within a calendar month is the caller's responsibility — the
// worker is the single scheduled invoker and runs once per period.
func (s *ReferralService) ProcessRecurring(ctx context.Context) error {
	referrers, err := s.referrals.ListReferrers(ctx)
	if err != nil {
		return fmt.Errorf("promotions: list referrers: %w", err)
	}

	now := time.Now().UTC()
	for _, referrerID := range referrers {
		count, err := s.referrals.CountConvertedByReferrer(ctx, referrerID)
		if err != nil {
			s.logger.Warn().Err(err).Str("referrer", referrerID.String()).Msg("count for recurring")
			continue
		}
		if count == 0 {
			continue
		}

		days := count * RecurringMonthlyDaysPerReferral
		if err := s.rewards.Create(ctx, &domain.ReferralReward{
			UserID:      referrerID,
			TriggerType: domain.ReferralTriggerRecurring,
			DaysGranted: days,
			GrantedAt:   now,
		}); err != nil {
			s.logger.Warn().Err(err).Str("referrer", referrerID.String()).Msg("create recurring reward")
			continue
		}
	}
	return nil
}

// highestUnlockedDays returns the cumulative Days for the highest milestone
// tier whose Count ≤ converted. Returns 0 if no tier is unlocked yet.
func highestUnlockedDays(converted int) int {
	best := 0
	for _, rule := range MilestoneRules {
		if converted >= rule.Count {
			best = rule.Days
		}
	}
	return best
}
