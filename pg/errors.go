package pg

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

func IsUniqueViolation(err error) (constraint string, ok bool) { return pgErrorCode(err, "23505") }

func IsForeignKeyViolation(err error) (constraint string, ok bool) {
	return pgErrorCode(err, "23503")
}

func pgErrorCode(err error, code string) (string, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == code {
		return pe.ConstraintName, true
	}
	return "", false
}
