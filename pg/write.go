package pg

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/swiftlylabs/weave/pg/schema"
)

const maxParams = 65535

type InsertQuery[R any] struct {
	db       DB
	t        *Table[R]
	rows     []R
	conflict func(b *builder)
}

func Insert[R any](db DB, t TableOf[R]) *InsertQuery[R] {
	return &InsertQuery[R]{db: db, t: t.table()}
}

func (q *InsertQuery[R]) Values(rows ...R) *InsertQuery[R] {
	q.rows = append(q.rows, rows...)
	return q
}

type Conflict[R any] struct {
	q      *InsertQuery[R]
	target []ColumnRef
}

func (q *InsertQuery[R]) OnConflict(target ...ColumnRef) *Conflict[R] { return &Conflict[R]{q, target} }

func (c *Conflict[R]) DoNothing() *InsertQuery[R] {
	c.q.conflict = func(b *builder) {
		c.targetSQL(b)
		b.sql(" DO NOTHING")
	}
	return c.q
}

func (c *Conflict[R]) DoUpdate(sets ...Assignment) *InsertQuery[R] {
	return c.DoUpdateWhere(nil, sets...)
}

func (c *Conflict[R]) DoUpdateWhere(where Cond, sets ...Assignment) *InsertQuery[R] {
	c.q.conflict = func(b *builder) {
		c.targetSQL(b)
		b.sql(" DO UPDATE SET ")
		buildSets(b, sets)
		if where != nil {
			b.sql(" WHERE ")
			where.build(b)
		}
	}
	return c.q
}

func (c *Conflict[R]) targetSQL(b *builder) {
	b.sql(" ON CONFLICT")
	if len(c.target) == 0 {
		return
	}
	names := make([]string, len(c.target))
	for i, t := range c.target {
		names[i] = schema.Quote(t.column())
	}
	b.sql(" (", strings.Join(names, ", "), ")")
}

func (q *InsertQuery[R]) build(b *builder, rows []R, returning bool) {
	m := q.t.model
	names := make([]string, len(m.written))
	for i, f := range m.written {
		names[i] = schema.Quote(f.name)
	}
	b.sql("INSERT INTO ", q.t.ref, " (", strings.Join(names, ", "), ") VALUES ")
	for r := range rows {
		rv := reflect.ValueOf(&rows[r]).Elem()
		if r > 0 {
			b.sql(", ")
		}
		b.sql("(")
		for i, f := range m.written {
			if i > 0 {
				b.sql(", ")
			}
			if fv := rv.FieldByIndex(f.index); f.auto && fv.IsZero() {
				b.sql("DEFAULT")
			} else {
				b.param(fv.Interface())
			}
		}
		b.sql(")")
	}
	if q.conflict != nil {
		q.conflict(b)
	}
	if returning {
		b.sql(" RETURNING ", m.columns)
	}
}

func (q *InsertQuery[R]) SQL() (string, []any) {
	var b builder
	q.build(&b, q.rows, false)
	return b.sb.String(), b.args
}

func (q *InsertQuery[R]) Exec(ctx context.Context) (int64, error) {
	var n int64
	err := q.chunks(ctx, func(db DB, rows []R) error {
		var b builder
		q.build(&b, rows, false)
		tag, err := db.Exec(ctx, b.sb.String(), b.args...)
		n += tag.RowsAffected()
		return err
	})
	return n, err
}

func (q *InsertQuery[R]) Returning(ctx context.Context) ([]R, error) {
	out := []R{}
	err := q.chunks(ctx, func(db DB, rows []R) error {
		var b builder
		q.build(&b, rows, true)
		rv, err := query(ctx, db, q.t.model, b.sb.String(), b.args...)
		if err == nil {
			out = append(out, rv.Interface().([]R)...)
		}
		return err
	})
	return out, err
}

func (q *InsertQuery[R]) ReturningOne(ctx context.Context) (R, error) {
	return first(q.Returning(ctx))
}

func (q *InsertQuery[R]) chunks(ctx context.Context, run func(DB, []R) error) error {
	if len(q.rows) == 0 {
		return errors.New("weave: Insert without Values")
	}
	var probe builder
	if q.conflict != nil {
		q.conflict(&probe)
	}
	size := max(1, (maxParams-len(probe.args))/len(q.t.model.written))
	if len(q.rows) <= size {
		return run(q.db, q.rows)
	}
	return pgx.BeginFunc(ctx, q.db, func(tx pgx.Tx) error {
		for chunk := range slices.Chunk(q.rows, size) {
			if err := run(tx, chunk); err != nil {
				return err
			}
		}
		return nil
	})
}

type UpdateQuery[R any] struct {
	db    DB
	t     *Table[R]
	sets  []Assignment
	where []Cond
}

func Update[R any](db DB, t TableOf[R]) *UpdateQuery[R] {
	return &UpdateQuery[R]{db: db, t: t.table()}
}

func (q *UpdateQuery[R]) Set(sets ...Assignment) *UpdateQuery[R] {
	q.sets = append(q.sets, sets...)
	return q
}
func (q *UpdateQuery[R]) Where(c Cond) *UpdateQuery[R] { q.where = append(q.where, c); return q }

func (q *UpdateQuery[R]) build(b *builder, returning bool) error {
	if len(q.sets) == 0 {
		return errors.New("weave: Update without Set")
	}
	if len(q.where) == 0 {
		return errors.New(`weave: Update without Where; use Where(pg.Sql[bool]("true")) to update every row`)
	}
	b.sql("UPDATE ", q.t.ref, " SET ")
	buildSets(b, q.sets)
	b.sql(" WHERE ")
	And(q.where...).build(b)
	if returning {
		b.sql(" RETURNING ", q.t.model.columns)
	}
	return nil
}

func (q *UpdateQuery[R]) SQL() (string, []any) {
	var b builder
	if err := q.build(&b, false); err != nil {
		panic(err)
	}
	return b.sb.String(), b.args
}

func (q *UpdateQuery[R]) Exec(ctx context.Context) (int64, error) {
	return execWrite(ctx, q.db, q.build)
}

func (q *UpdateQuery[R]) Returning(ctx context.Context) ([]R, error) {
	return returnWrite[R](ctx, q.db, q.t.model, q.build)
}

func (q *UpdateQuery[R]) ReturningOne(ctx context.Context) (R, error) {
	return first(q.Returning(ctx))
}

type DeleteQuery[R any] struct {
	db    DB
	t     *Table[R]
	where []Cond
}

func Delete[R any](db DB, t TableOf[R]) *DeleteQuery[R] {
	return &DeleteQuery[R]{db: db, t: t.table()}
}

func (q *DeleteQuery[R]) Where(c Cond) *DeleteQuery[R] { q.where = append(q.where, c); return q }

func (q *DeleteQuery[R]) build(b *builder, returning bool) error {
	if len(q.where) == 0 {
		return errors.New(`weave: Delete without Where; use Where(pg.Sql[bool]("true")) to delete every row`)
	}
	b.sql("DELETE FROM ", q.t.ref, " WHERE ")
	And(q.where...).build(b)
	if returning {
		b.sql(" RETURNING ", q.t.model.columns)
	}
	return nil
}

func (q *DeleteQuery[R]) SQL() (string, []any) {
	var b builder
	if err := q.build(&b, false); err != nil {
		panic(err)
	}
	return b.sb.String(), b.args
}

func (q *DeleteQuery[R]) Exec(ctx context.Context) (int64, error) {
	return execWrite(ctx, q.db, q.build)
}

func (q *DeleteQuery[R]) Returning(ctx context.Context) ([]R, error) {
	return returnWrite[R](ctx, q.db, q.t.model, q.build)
}

func (q *DeleteQuery[R]) ReturningOne(ctx context.Context) (R, error) {
	return first(q.Returning(ctx))
}

func execWrite(ctx context.Context, db DB, build func(*builder, bool) error) (int64, error) {
	var b builder
	if err := build(&b, false); err != nil {
		return 0, err
	}
	tag, err := db.Exec(ctx, b.sb.String(), b.args...)
	return tag.RowsAffected(), err
}

func returnWrite[R any](ctx context.Context, db DB, m *model, build func(*builder, bool) error) ([]R, error) {
	var b builder
	if err := build(&b, true); err != nil {
		return nil, err
	}
	rv, err := query(ctx, db, m, b.sb.String(), b.args...)
	if err != nil {
		return nil, fmt.Errorf("weave: %w", err)
	}
	return rv.Interface().([]R), nil
}
