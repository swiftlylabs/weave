package pg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type Statement interface {
	SQL() (string, []any)
}

type BatchQuery struct {
	stmts []Statement
}

// Batch collects statements to send together. The statements are sent as written: an insert with more rows than
// PostgreSQL's parameter limit is not split, so use Insert.Values with Exec for those.
func Batch(stmts ...Statement) *BatchQuery {
	return &BatchQuery{stmts: stmts}
}

func (q *BatchQuery) Add(s Statement) *BatchQuery {
	q.stmts = append(q.stmts, s)
	return q
}

func (q *BatchQuery) Exec(ctx context.Context, db DB) ([]int64, error) {
	if len(q.stmts) == 0 {
		return []int64{}, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var batch pgx.Batch
	for _, s := range q.stmts {
		sql, args := s.SQL()
		batch.Queue(sql, args...)
	}
	br := tx.SendBatch(ctx, &batch)
	out := make([]int64, 0, len(q.stmts))
	for i := range q.stmts {
		tag, err := br.Exec()
		if err != nil {
			br.Close()
			return nil, fmt.Errorf("weave: batch statement %d: %w", i, err)
		}
		out = append(out, tag.RowsAffected())
	}
	if err := br.Close(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}
