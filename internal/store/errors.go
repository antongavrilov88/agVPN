// Package store error translation helpers. Centralised here so every
// repository turns pgx/pgconn errors into the same domain sentinel set.
package store

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// pgUniqueViolation is the SQLSTATE code for "unique_violation" in Postgres.
const pgUniqueViolation = "23505"

// isUniqueViolation reports whether the supplied error is a Postgres unique
// constraint violation. Callers use this to translate such errors into
// domain.ErrAlreadyExists at the API boundary.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation
}
