package pg

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type committer interface {
	Commit(ctx context.Context) error
}

func inTx(db DB) bool { _, ok := db.(committer); return ok }

func AdvisoryKey(name string) int64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	return int64(h.Sum64())
}

var errNoTx = errors.New("weave: an advisory lock lasts until the transaction ends, so it needs a pgx.Tx")

func AdvisoryLock(ctx context.Context, tx DB, key int64) error {
	if !inTx(tx) {
		return errNoTx
	}
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", key)
	return err
}

func TryAdvisoryLock(ctx context.Context, tx DB, key int64) (bool, error) {
	if !inTx(tx) {
		return false, errNoTx
	}
	var got bool
	err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", key).Scan(&got)
	return got, err
}

type TxBeginner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

const retryAttempts = 5

func retryable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "40001" || pe.Code == "40P01")
}

func Retry(ctx context.Context, db TxBeginner, opts pgx.TxOptions, fn func(tx pgx.Tx) error) error {
	var err error
	for attempt := range retryAttempts {
		if err = runTx(ctx, db, opts, fn); !retryable(err) {
			return err
		}
		wait := time.Duration(10<<attempt) * time.Millisecond
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait/2 + rand.N(wait/2+1)):
		}
	}
	return fmt.Errorf("weave: gave up after %d attempts: %w", retryAttempts, err)
}

func runTx(ctx context.Context, db TxBeginner, opts pgx.TxOptions, fn func(tx pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func Explain(ctx context.Context, db DB, q Statement) (string, error) {
	return explain(ctx, db, "EXPLAIN ", q)
}

func ExplainAnalyze(ctx context.Context, db DB, q Statement) (string, error) {
	if _, ok := q.(interface{ writes() }); ok && !inTx(db) {
		return "", errors.New("weave: ExplainAnalyze runs the statement; run a write inside a transaction you roll back")
	}
	return explain(ctx, db, "EXPLAIN (ANALYZE, BUFFERS) ", q)
}

func explain(ctx context.Context, db DB, prefix string, q Statement) (string, error) {
	sql, args := q.SQL()
	rows, err := db.Query(ctx, prefix+sql, args...)
	if err != nil {
		return "", err
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return strings.Join(lines, "\n"), err
}
