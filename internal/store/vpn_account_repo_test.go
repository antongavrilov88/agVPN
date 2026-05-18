package store

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

func TestVPNAccountRepository_CreateGetDeactivate(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	users := NewUserRepository(testPool)
	accounts := NewVPNAccountRepository(testPool)

	user := &domain.User{TelegramID: 5001, Username: "subscriber"}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	nodeID := uuid.New()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO vpn_nodes (id, name, region, marzban_url, is_active, health_status)
		VALUES ($1, 'fra-1', 'eu', 'https://fra-1', TRUE, 'healthy')
	`, nodeID); err != nil {
		t.Fatalf("seed node: %v", err)
	}

	acct := &domain.VPNAccount{
		UserID:          user.ID,
		NodeID:          nodeID,
		MarzbanUsername: "user-5001",
		SubscriptionURL: "https://fra-1/sub/abc",
		IsActive:        true,
	}
	if err := accounts.Create(ctx, acct); err != nil {
		t.Fatalf("create account: %v", err)
	}

	got, err := accounts.GetByUserID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get by user: %v", err)
	}
	if len(got) != 1 || !got[0].IsActive {
		t.Errorf("unexpected accounts: %+v", got)
	}

	if err := accounts.DeactivateByUserID(ctx, user.ID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	after, err := accounts.GetByUserID(ctx, user.ID)
	if err != nil {
		t.Fatalf("get after deactivate: %v", err)
	}
	if len(after) != 1 || after[0].IsActive {
		t.Errorf("expected all accounts inactive, got %+v", after)
	}
}
