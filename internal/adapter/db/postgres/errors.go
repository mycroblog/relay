// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// isUndefinedTable tells whether err is PostgreSQL's 42P01: the schema has not been applied.
func isUndefinedTable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "42P01"
}
