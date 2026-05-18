// Package mocks: Transactor test double.
//
// The default behaviour (WithTxFn nil) runs fn with the unchanged ctx, so
// service tests can ignore the transactor entirely when they don't care
// about rollback semantics. Tests that need to verify "the right operations
// happened inside a tx" can set WithTxFn to intercept and assert.
package mocks

import (
	"context"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

// Transactor is a hand-written mock of domain.Transactor.
type Transactor struct {
	WithTxFn func(ctx context.Context, fn func(ctx context.Context) error) error
}

var _ domain.Transactor = (*Transactor)(nil)

// WithTx invokes WithTxFn if set, otherwise runs fn directly on ctx. The
// passthrough default means services can be tested without staging a tx
// shim every time.
func (m *Transactor) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if m.WithTxFn == nil {
		return fn(ctx)
	}
	return m.WithTxFn(ctx, fn)
}
