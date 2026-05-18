// Package store: pgx-backed Transactor and the tx-in-context plumbing every
// repository checks before issuing a query.
//
// The querier interface is the structural glue: both *pgxpool.Pool and pgx.Tx
// expose Query / QueryRow / Exec with identical signatures, so each repo can
// hold a single field that points at "whatever the right executor is" without
// branching on concrete types. TxFromContext returns nil when no tx is in
// flight, and querier(pool, ctx) collapses that into a clean fallback.
package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// querier is the read/write surface shared by *pgxpool.Pool and pgx.Tx.
// Repositories call this via the q(ctx) helper so a single method body works
// inside or outside a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// txKey is the unexported context key under which an in-flight pgx.Tx lives.
// Using an unexported struct type guarantees no other package can collide
// with this key, even by accident.
type txKey struct{}

// ContextWithTx returns a copy of ctx that carries the supplied transaction.
// Repositories pick the tx up via TxFromContext and route their queries
// through it instead of the pool.
func ContextWithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, tx)
}

// TxFromContext returns the in-flight transaction attached to ctx by
// ContextWithTx, or nil if none is present. The nil-return form lets
// repositories transparently fall back to the pool with no extra branching at
// the call site.
func TxFromContext(ctx context.Context) pgx.Tx {
	tx, _ := ctx.Value(txKey{}).(pgx.Tx)
	return tx
}

// PgxTransactor is the concrete domain.Transactor backed by pgxpool. It begins
// transactions at the default isolation level — serialisable is reserved for
// callers that explicitly need it (none yet), since the lower default keeps
// retry pressure off the hot path.
type PgxTransactor struct {
	pool *pgxpool.Pool
}

// NewTransactor constructs a domain.Transactor that runs against the supplied
// pool. Returns the interface so service layers depend only on the contract.
func NewTransactor(pool *pgxpool.Pool) domain.Transactor {
	return &PgxTransactor{pool: pool}
}

// WithTx begins a transaction, threads it onto ctx, and runs fn. If fn
// returns a non-nil error, the transaction is rolled back; otherwise it is
// committed. Panics inside fn trigger a rollback before re-panicking so the
// goroutine state remains consistent.
//
// Nested calls reuse the outer transaction: if ctx already carries a tx
// (set by an outer WithTx), this call invokes fn(ctx) directly without
// starting a new tx — the outer caller owns commit/rollback. This makes
// service-level WithTx compositions safe (e.g. a webhook handler that wraps
// Record + SubscriptionService.CreateFromPayment in one tx, where
// CreateFromPayment itself uses WithTx internally).
func (t *PgxTransactor) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if TxFromContext(ctx) != nil {
		return fn(ctx)
	}

	tx, err := t.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("store: begin tx: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			// Use a background context so rollback still runs if the caller
			// context has been cancelled. errors.Is(err, pgx.ErrTxClosed)
			// filters out the harmless "already committed" case.
			if rbErr := tx.Rollback(context.Background()); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
				// Rollback failures here are reported via the logger only
				// when integrated by a caller; this package has no logger
				// dependency by design.
				_ = rbErr
			}
		}
	}()

	if err := fn(ContextWithTx(ctx, tx)); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit tx: %w", err)
	}
	committed = true
	return nil
}
