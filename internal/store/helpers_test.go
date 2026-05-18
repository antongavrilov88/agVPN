package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// testPool is the shared pgxpool used by every integration test in this
// package. It is nil if the testcontainers stack could not start (no Docker,
// no network, etc.) — individual tests must call requireDB(t) before using it.
var testPool *pgxpool.Pool

// teardown is set by setup() to release the container when TestMain exits.
var teardown func()

const pgImage = "postgres:16-alpine"

// migrationFiles is the ordered list of migrations applied to the test DB.
// Keep this in sync with the contents of ../../migrations/.
var migrationFiles = []string{
	"001_initial_schema.up.sql",
	"002_add_subscription_version.up.sql",
	"003_payment_events.up.sql",
}

func TestMain(m *testing.M) {
	if err := setup(context.Background()); err != nil {
		fmt.Fprintf(os.Stderr, "store integration tests: docker unavailable, tests will skip: %v\n", err)
	}
	code := m.Run()
	if teardown != nil {
		teardown()
	}
	os.Exit(code)
}

func setup(ctx context.Context) error {
	container, err := postgres.Run(ctx, pgImage,
		postgres.WithDatabase("vpn_test"),
		postgres.WithUsername("vpn"),
		postgres.WithPassword("vpn"),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		return fmt.Errorf("start postgres container: %w", err)
	}

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		_ = container.Terminate(ctx)
		return fmt.Errorf("connection string: %w", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		_ = container.Terminate(ctx)
		return fmt.Errorf("open pool: %w", err)
	}

	if err := applyMigrations(ctx, pool); err != nil {
		pool.Close()
		_ = container.Terminate(ctx)
		return fmt.Errorf("apply migrations: %w", err)
	}

	testPool = pool
	teardown = func() {
		pool.Close()
		_ = container.Terminate(context.Background())
	}
	return nil
}

func applyMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	for _, name := range migrationFiles {
		path := filepath.Join("..", "..", "migrations", name)
		body, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			return fmt.Errorf("exec %s: %w", name, err)
		}
	}
	return nil
}

// requireDB skips the calling test if the Postgres container is unavailable.
func requireDB(t *testing.T) {
	t.Helper()
	if testPool == nil {
		t.Skip("postgres container not available; install/start Docker to run integration tests")
	}
}

// truncateAll wipes every table touched by the integration tests. Run at the
// start of each test for isolation.
func truncateAll(t *testing.T, ctx context.Context) {
	t.Helper()
	const q = `
		TRUNCATE TABLE
			payment_events,
			vpn_accounts, vpn_nodes,
			referral_rewards, referrals,
			promo_codes, subscriptions, users
		RESTART IDENTITY CASCADE
	`
	if _, err := testPool.Exec(ctx, q); err != nil {
		t.Fatalf("truncate: %v", err)
	}
}
