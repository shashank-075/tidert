package db

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrUnavailable marks a lookup the database did not answer: no connection
// left, a restart, a timeout. The caller can try again, unlike a lookup that
// answered "no such row".
var ErrUnavailable = errors.New("the gateway's database did not answer")

// IsNoRows reports whether the database answered that the row does not exist.
func IsNoRows(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows)
}

// LookupError marks the error of a lookup as ErrUnavailable, unless the
// database answered that there is no such row.
func LookupError(err error) error {
	if err == nil || IsNoRows(err) || errors.Is(err, ErrUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}
