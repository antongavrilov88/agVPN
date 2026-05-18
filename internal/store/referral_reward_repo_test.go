package store

import (
	"context"
	"testing"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

func TestReferralRewardRepository_CreateAndSum(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	users := NewUserRepository(testPool)
	rewards := NewReferralRewardRepository(testPool)

	user := &domain.User{TelegramID: 4001, Username: "winner"}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	grants := []int{7, 14, 30}
	for _, days := range grants {
		reward := &domain.ReferralReward{
			UserID:      user.ID,
			TriggerType: domain.ReferralTriggerMilestone,
			DaysGranted: days,
		}
		if err := rewards.Create(ctx, reward); err != nil {
			t.Fatalf("create reward: %v", err)
		}
	}

	total, err := rewards.SumGrantedDaysByUserID(ctx, user.ID)
	if err != nil {
		t.Fatalf("sum: %v", err)
	}
	want := 7 + 14 + 30
	if total != want {
		t.Errorf("sum: got %d, want %d", total, want)
	}
}
