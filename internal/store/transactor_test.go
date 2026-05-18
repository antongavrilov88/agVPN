// Package store: integration tests for the pgx-backed Transactor.
//
// The nested-WithTx tests are load-bearing for the Step 6 webhook idempotency
// contract: webhook handlers wrap Record + CreateFromPayment in an outer tx,
// and CreateFromPayment itself uses WithTx internally. Without the passthrough
// (TxFromContext check at the top of WithTx), the inner call would start a
// second tx against the pool and commit independently — silently breaking the
// "one row in payment_events OR no subscription" invariant.
package store

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// txExec routes the insert through the in-flight tx if one is present. The
// tests use this rather than testPool.Exec directly because testPool.Exec
// bypasses the context-attached tx and runs in its own auto-commit — which
// would mask exactly the rollback semantics we're trying to verify.
func txExec(ctx context.Context, t *testing.T, sql string, args ...any) {
	t.Helper()
	tx := TxFromContext(ctx)
	if tx == nil {
		t.Fatalf("txExec: no tx in context")
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

func TestWithTx_NestedReusesOuterTx_CommitsOnce(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	tr := NewTransactor(testPool)
	telegramID := int64(1001)
	userID := uuid.New()

	err := tr.WithTx(ctx, func(outerCtx context.Context) error {
		txExec(outerCtx, t,
			`INSERT INTO users (id, telegram_id) VALUES ($1, $2)`,
			userID, telegramID,
		)
		// Nested call — must reuse the outer tx, not start a new one.
		return tr.WithTx(outerCtx, func(innerCtx context.Context) error {
			txExec(innerCtx, t,
				`INSERT INTO subscriptions (id, user_id, status, plan_id, starts_at, ends_at, payment_provider)
				 VALUES ($1, $2, 'active', '1m', NOW(), NOW() + INTERVAL '30 days', 'stripe')`,
				uuid.New(), userID,
			)
			// If the inner WithTx had started a separate tx, this innerCtx
			// would carry a different tx than outerCtx — but the passthrough
			// makes them identical. Assert that explicitly.
			if TxFromContext(innerCtx) != TxFromContext(outerCtx) {
				t.Fatalf("nested WithTx did not reuse outer tx")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}

	var userCount, subCount int
	if err := testPool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE telegram_id = $1`, telegramID).Scan(&userCount); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if err := testPool.QueryRow(ctx, `SELECT COUNT(*) FROM subscriptions WHERE user_id = $1`, userID).Scan(&subCount); err != nil {
		t.Fatalf("count subscriptions: %v", err)
	}
	if userCount != 1 || subCount != 1 {
		t.Fatalf("counts (user=%d, sub=%d), want (1, 1)", userCount, subCount)
	}
}

func TestWithTx_NestedInnerErrorRollsBackOuter(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	tr := NewTransactor(testPool)
	telegramID := int64(1002)
	userID := uuid.New()
	sentinel := errors.New("inner failed")

	err := tr.WithTx(ctx, func(outerCtx context.Context) error {
		txExec(outerCtx, t,
			`INSERT INTO users (id, telegram_id) VALUES ($1, $2)`,
			userID, telegramID,
		)
		// Inner returns an error — passthrough propagates it; outer rolls back.
		return tr.WithTx(outerCtx, func(innerCtx context.Context) error {
			return sentinel
		})
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithTx err = %v, want %v", err, sentinel)
	}

	var count int
	if err := testPool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE telegram_id = $1`, telegramID).Scan(&count); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if count != 0 {
		t.Fatalf("user count = %d, want 0 (outer tx should have rolled back)", count)
	}
}

func TestWithTx_TopLevelStillBeginsTx(t *testing.T) {
	requireDB(t)
	ctx := context.Background()
	truncateAll(t, ctx)

	tr := NewTransactor(testPool)
	telegramID := int64(1003)
	userID := uuid.New()
	sentinel := errors.New("top failed")

	// Non-nested call returning error must roll back: confirms the passthrough
	// branch hasn't accidentally swallowed the BeginTx/Rollback machinery.
	err := tr.WithTx(ctx, func(c context.Context) error {
		txExec(c, t,
			`INSERT INTO users (id, telegram_id) VALUES ($1, $2)`,
			userID, telegramID,
		)
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithTx err = %v, want %v", err, sentinel)
	}

	var count int
	if err := testPool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE telegram_id = $1`, telegramID).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("user count = %d, want 0", count)
	}
}
