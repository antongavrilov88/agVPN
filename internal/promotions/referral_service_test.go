// Package promotions tests for ReferralService.
package promotions

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
)

func newReferralService(t *testing.T) (
	*ReferralService,
	*mocks.ReferralRepository,
	*mocks.ReferralRewardRepository,
) {
	t.Helper()
	refs := &mocks.ReferralRepository{}
	rewards := &mocks.ReferralRewardRepository{}
	subs := &mocks.SubscriptionRepository{}
	tx := &mocks.Transactor{}
	svc := NewReferralService(refs, rewards, subs, tx, zerolog.Nop())
	return svc, refs, rewards
}

// TestProcessMilestone_FirstReferral_Grants7Days: 1 converted, 0 prior
// grants → insert one ReferralReward of 7 days.
func TestProcessMilestone_FirstReferral_Grants7Days(t *testing.T) {
	svc, refs, rewards := newReferralService(t)
	referrerID := uuid.New()

	refs.CountConvertedByReferrerFn = func(_ context.Context, id uuid.UUID) (int, error) {
		if id != referrerID {
			t.Errorf("counted wrong user: %s", id)
		}
		return 1, nil
	}
	rewards.SumGrantedDaysByUserIDFn = func(context.Context, uuid.UUID) (int, error) {
		return 0, nil
	}
	var inserted []*domain.ReferralReward
	rewards.CreateFn = func(_ context.Context, r *domain.ReferralReward) error {
		inserted = append(inserted, r)
		return nil
	}

	if err := svc.ProcessMilestone(context.Background(), referrerID); err != nil {
		t.Fatalf("ProcessMilestone: %v", err)
	}
	if len(inserted) != 1 {
		t.Fatalf("inserts: got %d, want 1", len(inserted))
	}
	if inserted[0].DaysGranted != 7 {
		t.Errorf("days granted: got %d, want 7", inserted[0].DaysGranted)
	}
	if inserted[0].TriggerType != domain.ReferralTriggerMilestone {
		t.Errorf("trigger: got %s, want %s", inserted[0].TriggerType, domain.ReferralTriggerMilestone)
	}
}

// TestProcessMilestone_Idempotent: 1 converted referral and 7 days already
// granted → no new insert.
func TestProcessMilestone_Idempotent(t *testing.T) {
	svc, refs, rewards := newReferralService(t)

	refs.CountConvertedByReferrerFn = func(context.Context, uuid.UUID) (int, error) { return 1, nil }
	rewards.SumGrantedDaysByUserIDFn = func(context.Context, uuid.UUID) (int, error) { return 7, nil }
	rewards.CreateFn = func(context.Context, *domain.ReferralReward) error {
		t.Fatalf("Create should not be called when delta is zero")
		return nil
	}

	if err := svc.ProcessMilestone(context.Background(), uuid.New()); err != nil {
		t.Fatalf("ProcessMilestone: %v", err)
	}
}

// TestGetStats_ReturnsRefsAndDays composes the two underlying repo reads
// (CountConvertedByReferrer + SumGrantedDaysByUserID) into the single
// (refs, days) shape the bot's /referral handler renders.
func TestGetStats_ReturnsRefsAndDays(t *testing.T) {
	svc, refs, rewards := newReferralService(t)
	userID := uuid.New()

	refs.CountConvertedByReferrerFn = func(_ context.Context, id uuid.UUID) (int, error) {
		if id != userID {
			t.Errorf("counted wrong user: got %s, want %s", id, userID)
		}
		return 4, nil
	}
	rewards.SumGrantedDaysByUserIDFn = func(_ context.Context, id uuid.UUID) (int, error) {
		if id != userID {
			t.Errorf("summed wrong user: got %s, want %s", id, userID)
		}
		return 30, nil
	}

	gotRefs, gotDays, err := svc.GetStats(context.Background(), userID)
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if gotRefs != 4 {
		t.Errorf("refs: got %d, want 4", gotRefs)
	}
	if gotDays != 30 {
		t.Errorf("days: got %d, want 30", gotDays)
	}
}

// TestProcessMilestone_ThirdReferral_GrantsDelta: 3 converted referrals,
// 7 days already granted → insert the 23-day delta to reach cumulative 30.
func TestProcessMilestone_ThirdReferral_GrantsDelta(t *testing.T) {
	svc, refs, rewards := newReferralService(t)

	refs.CountConvertedByReferrerFn = func(context.Context, uuid.UUID) (int, error) { return 3, nil }
	rewards.SumGrantedDaysByUserIDFn = func(context.Context, uuid.UUID) (int, error) { return 7, nil }
	var inserted []*domain.ReferralReward
	rewards.CreateFn = func(_ context.Context, r *domain.ReferralReward) error {
		inserted = append(inserted, r)
		return nil
	}

	if err := svc.ProcessMilestone(context.Background(), uuid.New()); err != nil {
		t.Fatalf("ProcessMilestone: %v", err)
	}
	if len(inserted) != 1 {
		t.Fatalf("inserts: got %d, want 1", len(inserted))
	}
	if inserted[0].DaysGranted != 23 {
		t.Errorf("delta granted: got %d, want 23", inserted[0].DaysGranted)
	}
}
