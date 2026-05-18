// Package store: PostgreSQL-backed implementation of
// domain.PaymentEventRepository.
//
// Record is the idempotency lock for webhook handlers. The SQL layer's
// UNIQUE (provider, event_id) constraint is what makes
// `Record → CreateFromPayment` race-free under at-least-once delivery: a
// duplicate webhook re-runs Record, hits the constraint, the call returns
// ErrAlreadyExists, and the service treats that as a successful no-op. Any
// other ordering ("check then insert", "select-then-conditional-insert") has
// a window where two webhooks both pass the check and both insert.
package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

type paymentEventRepository struct {
	pool *pgxpool.Pool
}

// NewPaymentEventRepository constructs a pgx-backed PaymentEventRepository.
func NewPaymentEventRepository(pool *pgxpool.Pool) domain.PaymentEventRepository {
	return &paymentEventRepository{pool: pool}
}

// q routes through the in-flight tx if one is on ctx, otherwise the pool.
// Webhook handlers ALWAYS call Record inside transactor.WithTx; the q(ctx)
// helper is what makes that transparent here.
func (r *paymentEventRepository) q(ctx context.Context) querier {
	if tx := TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.pool
}

const paymentEventSelect = `
SELECT id, provider, event_id, user_id, plan_id, processed_at
FROM payment_events
`

// Record inserts a new payment_events row. Returns ErrAlreadyExists when the
// (provider, event_id) unique constraint trips — the caller treats this as
// "another webhook delivery already handled this event" and returns success.
func (r *paymentEventRepository) Record(ctx context.Context, event *domain.PaymentEvent) error {
	const q = `
		INSERT INTO payment_events
			(id, provider, event_id, user_id, plan_id, processed_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
	`
	if event.ID == uuid.Nil {
		event.ID = uuid.New()
	}
	if _, err := r.q(ctx).Exec(ctx, q,
		event.ID, event.Provider, event.EventID, event.UserID, event.PlanID,
	); err != nil {
		if isUniqueViolation(err) {
			return domain.ErrAlreadyExists
		}
		return fmt.Errorf("store: record payment event: %w", err)
	}
	return nil
}

// IsProcessed is the diagnostic / admin-tooling counterpart of Record. The
// webhook hot path MUST NOT use this — branching on a SELECT before an
// INSERT reintroduces the race the unique constraint is meant to prevent.
func (r *paymentEventRepository) IsProcessed(ctx context.Context, provider, eventID string) (bool, error) {
	rows, err := r.q(ctx).Query(ctx,
		paymentEventSelect+`WHERE provider = $1 AND event_id = $2 LIMIT 1`,
		provider, eventID,
	)
	if err != nil {
		return false, fmt.Errorf("store: query payment event: %w", err)
	}
	_, err = pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[domain.PaymentEvent])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("store: scan payment event: %w", err)
	}
	return true, nil
}
