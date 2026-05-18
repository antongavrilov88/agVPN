// Package domain transactor port.
//
// Transactor is the Unit of Work boundary the service layer reaches for when
// multiple repository writes must commit or roll back together. The concrete
// implementation lives in internal/store; the domain only sees this interface
// so business code never has to know that pgx exists.
//
// The protocol is "tx in context": WithTx begins a transaction, stashes it on
// the supplied context, calls fn with the augmented context, and commits if
// fn returns nil. Repositories detect the in-flight tx via
// store.TxFromContext and route their queries through it; if no tx is on the
// context the repository falls back to the pool. fn must therefore propagate
// the ctx it receives — passing a sibling ctx that lacks the tx silently
// runs the queries outside the transaction.
package domain

import "context"

// Transactor executes fn inside a single database transaction. If fn returns
// an error, the transaction is rolled back; otherwise it is committed.
// Repositories invoked within fn MUST use the ctx threaded through fn so they
// observe the active transaction.
type Transactor interface {
	WithTx(ctx context.Context, fn func(ctx context.Context) error) error
}
