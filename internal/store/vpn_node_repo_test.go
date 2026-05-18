package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

func TestVPNNodeRepository_ListActiveAndUpdateHealth(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	repo := NewVPNNodeRepository(testPool)

	// Seed two active nodes and one inactive one directly via SQL.
	activeIDs := []uuid.UUID{uuid.New(), uuid.New()}
	inactiveID := uuid.New()
	const seed = `
		INSERT INTO vpn_nodes (id, name, region, marzban_url, is_active, health_status)
		VALUES
			($1, 'fra-1', 'eu',  'https://fra-1', TRUE,  'healthy'),
			($2, 'sin-1', 'sea', 'https://sin-1', TRUE,  'healthy'),
			($3, 'old-1', 'us',  'https://old-1', FALSE, 'down')
	`
	if _, err := testPool.Exec(ctx, seed, activeIDs[0], activeIDs[1], inactiveID); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}

	active, err := repo.ListActive(ctx)
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	if len(active) != 2 {
		t.Errorf("list active: got %d nodes, want 2", len(active))
	}

	now := time.Now().UTC()
	if err := repo.UpdateHealth(ctx, activeIDs[0], domain.HealthStatusDegraded, now); err != nil {
		t.Fatalf("update health: %v", err)
	}

	got, err := repo.GetByID(ctx, activeIDs[0])
	if err != nil {
		t.Fatalf("get by id: %v", err)
	}
	if got.HealthStatus != domain.HealthStatusDegraded {
		t.Errorf("health status: got %s, want degraded", got.HealthStatus)
	}
	if got.LastHealthCheckAt == nil {
		t.Error("last_health_check_at not set")
	}

	if err := repo.UpdateHealth(ctx, uuid.New(), domain.HealthStatusDown, now); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("update health on missing id: got %v, want ErrNotFound", err)
	}
}
