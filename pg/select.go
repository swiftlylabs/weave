package pg

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/swiftlylabs/weave/pg/schema"
)

type buildable interface{ build(b *builder) }

// Setable is a query whose rows are R: a Select, a SelectAs or a set query. CTE and SetOf take these, so the row
// types must agree.
type Setable[R any] interface {
	buildable
	typed() R
}

type tableInfo struct {
	ref       string
	model     *model
	cte       buildable // set for a CTE: the query its WITH clause defines
	recursive bool
}

func (t *tableInfo) info() *tableInfo { return t }

type Table[R any] struct {
	tableInfo
}

func NewTable[R any](name string) *Table[R] {
	schemaName, table, ok := strings.Cut(name, ".")
	if !ok {
		schemaName, table = "", name
	}
	ref := schema.QName(schemaName, table)
	m, err := newModel(reflect.TypeFor[R](), ref)
	if err != nil {
		panic(err)
	}
	models.Store(m.typ, m)
	return &Table[R]{tableInfo{ref: ref, model: m}}
}

func CTE[R any](name string, q Setable[R]) *Table[R] {
	ref := schema.Quote(name)
	m, err := newModel(reflect.TypeFor[R](), ref)
	if err != nil {
		panic(err)
	}
	return &Table[R]{tableInfo{ref: ref, model: m, cte: q}}
}

type recursiveBody struct {
	base, step buildable
	all        bool
}

func (r recursiveBody) build(b *builder) {
	r.base.build(b)
	if r.all {
		b.sql(" UNION ALL ")
	} else {
		b.sql(" UNION ")
	}
	r.step.build(b)
}

// RecursiveCTE names a WITH RECURSIVE query: base runs once, then step runs on the rows found so far until it finds
// none, with UNION ALL. step receives a handle on the CTE itself: join it with a table, and build its columns with
// NewColumn on that handle. Neither part may have ORDER BY or LIMIT; order and limit the query that reads the CTE.
func RecursiveCTE[R any](name string, base Setable[R], step func(self *Table[R]) Setable[R]) *Table[R] {
	return recursiveCTE(name, base, step, true)
}

// RecursiveCTEUnion is RecursiveCTE with UNION, which drops duplicate rows and so ends on cyclic data.
func RecursiveCTEUnion[R any](name string, base Setable[R], step func(self *Table[R]) Setable[R]) *Table[R] {
	return recursiveCTE(name, base, step, false)
}

func recursiveCTE[R any](name string, base Setable[R], step func(self *Table[R]) Setable[R], all bool) *Table[R] {
	ref := schema.Quote(name)
	m, err := newModel(reflect.TypeFor[R](), ref)
	if err != nil {
		panic(err)
	}
	self := &Table[R]{tableInfo{ref: ref, model: m}}
	return &Table[R]{tableInfo{ref: ref, model: m, cte: recursiveBody{base, step(self), all}, recursive: true}}
}

func (t *Table[R]) table() *Table[R]      { return t }
func (t *Table[R]) selection() []selected { return []selected{{table: &t.tableInfo}} }

type TableRef interface {
	info() *tableInfo
}

type TableOf[R any] interface {
	table() *Table[R]
}

type joinClause struct {
	kind string
	t    *tableInfo
	on   Cond
}

type clauses struct {
	joins    []joinClause
	where    []Cond
	groupBy  []Expr
	having   []Cond
	order    []Expr
	limit    int
	offset   int
	distinct bool
	lock     string
}

func (c *clauses) build(b *builder, from *tableInfo, full bool) {
	b.sql(" FROM ", from.ref)
	for _, j := range c.joins {
		b.sql(" ", j.kind, " JOIN ", j.t.ref, " ON ")
		j.on.build(b)
	}
	if len(c.where) > 0 {
		b.sql(" WHERE ")
		And(c.where...).build(b)
	}
	if !full {
		return
	}
	list(b, " GROUP BY ", c.groupBy)
	if len(c.having) > 0 {
		b.sql(" HAVING ")
		And(c.having...).build(b)
	}
	list(b, " ORDER BY ", c.order)
	if c.limit > 0 {
		b.sql(" LIMIT ", strconv.Itoa(c.limit))
	}
	if c.offset > 0 {
		b.sql(" OFFSET ", strconv.Itoa(c.offset))
	}
	b.sql(c.lock)
}

func emitWith(b *builder, from *tableInfo, joins []joinClause) {
	var ctes []*tableInfo
	add := func(t *tableInfo) {
		if t.cte != nil && !slices.ContainsFunc(ctes, func(o *tableInfo) bool { return o.ref == t.ref }) {
			ctes = append(ctes, t)
		}
	}
	add(from)
	for _, j := range joins {
		add(j.t)
	}
	if len(ctes) == 0 {
		return
	}
	b.sql("WITH ")
	if slices.ContainsFunc(ctes, func(t *tableInfo) bool { return t.recursive }) {
		b.sql("RECURSIVE ")
	}
	for i, t := range ctes {
		if i > 0 {
			b.sql(", ")
		}
		b.sql(t.ref, " AS (")
		t.cte.build(b)
		b.sql(")")
	}
	b.sql(" ")
}

func list(b *builder, head string, es []Expr) {
	for i, e := range es {
		if i == 0 {
			b.sql(head)
		} else {
			b.sql(", ")
		}
		e.build(b)
	}
}

func (c *clauses) distinctSQL() string {
	if c.distinct {
		return "DISTINCT "
	}
	return ""
}

type SelectQuery[R any] struct {
	db   DB
	t    *Table[R]
	c    clauses
	with []Loader[R]
}

func Select[R any](db DB, t TableOf[R]) *SelectQuery[R] {
	return &SelectQuery[R]{db: db, t: t.table()}
}

func (q *SelectQuery[R]) typed() R { var zero R; return zero }

func (q *SelectQuery[R]) Where(c Cond) *SelectQuery[R] { q.c.where = append(q.c.where, c); return q }

// InnerJoin and LeftJoin join a table to filter or order by it; only R's columns are read. Use SelectAs to read
// columns of the joined table too.
func (q *SelectQuery[R]) InnerJoin(t TableRef, on Cond) *SelectQuery[R] {
	q.c.joins = append(q.c.joins, joinClause{"INNER", t.info(), on})
	return q
}

func (q *SelectQuery[R]) LeftJoin(t TableRef, on Cond) *SelectQuery[R] {
	q.c.joins = append(q.c.joins, joinClause{"LEFT", t.info(), on})
	return q
}

func (q *SelectQuery[R]) OrderBy(es ...Expr) *SelectQuery[R] {
	q.c.order = append(q.c.order, es...)
	return q
}
func (q *SelectQuery[R]) Limit(n int) *SelectQuery[R]  { q.c.limit = n; return q }
func (q *SelectQuery[R]) Offset(n int) *SelectQuery[R] { q.c.offset = n; return q }
func (q *SelectQuery[R]) Distinct() *SelectQuery[R]    { q.c.distinct = true; return q }
func (q *SelectQuery[R]) ForUpdate() *SelectQuery[R]   { q.c.lock = " FOR UPDATE"; return q }
func (q *SelectQuery[R]) ForShare() *SelectQuery[R]    { q.c.lock = " FOR SHARE"; return q }

func (q *SelectQuery[R]) With(ls ...Loader[R]) *SelectQuery[R] {
	q.with = append(q.with, ls...)
	return q
}

func (q *SelectQuery[R]) build(b *builder) {
	emitWith(b, &q.t.tableInfo, q.c.joins)
	b.sql("SELECT ", q.c.distinctSQL(), q.t.model.columns)
	q.c.build(b, &q.t.tableInfo, true)
}

func (q *SelectQuery[R]) SQL() (string, []any) {
	var b builder
	q.build(&b)
	return b.sb.String(), b.args
}

// All returns the rows; an empty slice, not nil, when nothing matches.
func (q *SelectQuery[R]) All(ctx context.Context) ([]R, error) {
	sql, args := q.SQL()
	rv, err := query(ctx, q.db, q.t.model, sql, args...)
	if err != nil {
		return nil, err
	}
	out := rv.Interface().([]R)
	if len(q.with) > 0 {
		err = Load(ctx, q.db, out, q.with...)
	}
	return out, err
}

func (q *SelectQuery[R]) First(ctx context.Context) (R, error) {
	one := *q
	one.c.limit = 1
	return first(one.All(ctx))
}

func (q *SelectQuery[R]) Count(ctx context.Context) (int64, error) {
	var b builder
	emitWith(&b, &q.t.tableInfo, q.c.joins)
	if q.c.distinct {
		b.sql("SELECT count(*) FROM (SELECT DISTINCT ", q.t.model.columns)
		q.c.build(&b, &q.t.tableInfo, false)
		b.sql(") d")
	} else {
		b.sql("SELECT count(*)")
		q.c.build(&b, &q.t.tableInfo, false)
	}
	var n int64
	err := q.db.QueryRow(ctx, b.sb.String(), b.args...).Scan(&n)
	return n, err
}

func first[R any](rows []R, err error) (R, error) {
	if err == nil && len(rows) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		var zero R
		return zero, err
	}
	return rows[0], nil
}

type SelectionQuery[R any] struct {
	db     DB
	fields []Selectable
	from   *tableInfo
	c      clauses
}

// SelectAs selects columns (named by their column name), expressions named with As, and whole tables into the
// fields of R. A column or As name goes to the R field with that column name (db tag or snake_case); a table goes
// to the R field whose type is that table's row struct, or a pointer to it, which stays nil when a left join
// finds no row.
func SelectAs[R any](db DB, fields ...Selectable) *SelectionQuery[R] {
	return &SelectionQuery[R]{db: db, fields: fields}
}

func (q *SelectionQuery[R]) typed() R { var zero R; return zero }

func (q *SelectionQuery[R]) From(t TableRef) *SelectionQuery[R] { q.from = t.info(); return q }

func (q *SelectionQuery[R]) InnerJoin(t TableRef, on Cond) *SelectionQuery[R] {
	q.c.joins = append(q.c.joins, joinClause{"INNER", t.info(), on})
	return q
}

func (q *SelectionQuery[R]) LeftJoin(t TableRef, on Cond) *SelectionQuery[R] {
	q.c.joins = append(q.c.joins, joinClause{"LEFT", t.info(), on})
	return q
}

func (q *SelectionQuery[R]) RightJoin(t TableRef, on Cond) *SelectionQuery[R] {
	q.c.joins = append(q.c.joins, joinClause{"RIGHT", t.info(), on})
	return q
}

func (q *SelectionQuery[R]) FullJoin(t TableRef, on Cond) *SelectionQuery[R] {
	q.c.joins = append(q.c.joins, joinClause{"FULL", t.info(), on})
	return q
}

func (q *SelectionQuery[R]) Where(c Cond) *SelectionQuery[R] {
	q.c.where = append(q.c.where, c)
	return q
}
func (q *SelectionQuery[R]) GroupBy(es ...Expr) *SelectionQuery[R] {
	q.c.groupBy = append(q.c.groupBy, es...)
	return q
}
func (q *SelectionQuery[R]) Having(c Cond) *SelectionQuery[R] {
	q.c.having = append(q.c.having, c)
	return q
}
func (q *SelectionQuery[R]) OrderBy(es ...Expr) *SelectionQuery[R] {
	q.c.order = append(q.c.order, es...)
	return q
}
func (q *SelectionQuery[R]) Limit(n int) *SelectionQuery[R]  { q.c.limit = n; return q }
func (q *SelectionQuery[R]) Offset(n int) *SelectionQuery[R] { q.c.offset = n; return q }
func (q *SelectionQuery[R]) Distinct() *SelectionQuery[R]    { q.c.distinct = true; return q }

func (q *SelectionQuery[R]) build(b *builder) {
	if q.from == nil {
		panic("weave: SelectAs needs From")
	}
	emitWith(b, q.from, q.c.joins)
	b.sql("SELECT ", q.c.distinctSQL())
	n := 0
	for _, f := range q.fields {
		for _, s := range f.selection() {
			if n > 0 {
				b.sql(", ")
			}
			n++
			if s.table != nil {
				b.sql(s.table.model.columns)
				continue
			}
			s.expr.build(b)
			b.sql(" AS ", schema.Quote(s.name))
		}
	}
	q.c.build(b, q.from, true)
}

func (q *SelectionQuery[R]) SQL() (string, []any) {
	var b builder
	q.build(&b)
	return b.sb.String(), b.args
}

type tableDest struct {
	field reflect.StructField
	m     *model
	start int
}

func (q *SelectionQuery[R]) All(ctx context.Context) ([]R, error) {
	rm, err := modelOf(reflect.TypeFor[R]())
	if err != nil {
		return nil, err
	}
	var named [][]int
	var tables []tableDest
	cols := 0
	for _, f := range q.fields {
		for _, s := range f.selection() {
			if s.table == nil {
				i, ok := rm.byName[s.name]
				if !ok {
					return nil, fmt.Errorf("weave: %s has no field for %q", rm.typ, s.name)
				}
				named = append(named, rm.fields[i].index)
				cols++
				continue
			}
			sf, ok := rowField(rm.typ, s.table.model.typ)
			if !ok {
				return nil, fmt.Errorf("weave: %s has no field of type %s or *%[2]s", rm.typ, s.table.model.typ)
			}
			named = append(named, nil)
			tables = append(tables, tableDest{field: sf, m: s.table.model, start: cols})
			cols += len(s.table.model.fields)
		}
	}
	sql, args := q.SQL()
	rows, err := q.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []R{}
	for rows.Next() {
		var r R
		rv := reflect.ValueOf(&r).Elem()
		dests := make([]any, 0, cols)
		ti := 0
		for _, idx := range named {
			if idx != nil {
				dests = append(dests, scanDest(rv.FieldByIndex(idx)))
				continue
			}
			for _, f := range tables[ti].m.fields {
				dests = append(dests, reflect.New(reflect.PointerTo(f.typ)).Interface())
			}
			ti++
		}
		if err := rows.Scan(dests...); err != nil {
			return nil, err
		}
		for _, td := range tables {
			row := reflect.New(td.m.typ).Elem()
			found := false
			for i, f := range td.m.fields {
				if p := reflect.ValueOf(dests[td.start+i]).Elem(); !p.IsNil() {
					row.FieldByIndex(f.index).Set(p.Elem())
					found = true
				}
			}
			dst := rv.FieldByIndex(td.field.Index)
			switch {
			case td.field.Type.Kind() != reflect.Pointer:
				dst.Set(row)
			case found:
				p := reflect.New(td.m.typ)
				p.Elem().Set(row)
				dst.Set(p)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func rowField(r, row reflect.Type) (reflect.StructField, bool) {
	for i := range r.NumField() {
		f := r.Field(i)
		if f.IsExported() && (f.Type == row || f.Type == reflect.PointerTo(row)) {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

func (q *SelectionQuery[R]) First(ctx context.Context) (R, error) {
	one := *q
	one.c.limit = 1
	return first(one.All(ctx))
}

func Out(name string) Expr {
	return expr[any](func(b *builder) { b.sql(schema.Quote(name)) })
}

type setPart[R any] struct {
	kw string
	q  Setable[R]
}

// SetQuery combines queries of the same rows with UNION, INTERSECT or EXCEPT. Its ORDER BY names output columns:
// use Out. Columns are read into R by name.
type SetQuery[R any] struct {
	db            DB
	parts         []setPart[R]
	order         []Expr
	limit, offset int
}

func SetOf[R any](db DB, first Setable[R]) *SetQuery[R] {
	return &SetQuery[R]{db: db, parts: []setPart[R]{{"", first}}}
}

func (s *SetQuery[R]) add(kw string, q Setable[R]) *SetQuery[R] {
	s.parts = append(s.parts, setPart[R]{kw, q})
	return s
}

func (s *SetQuery[R]) Union(q Setable[R]) *SetQuery[R]     { return s.add("UNION", q) }
func (s *SetQuery[R]) UnionAll(q Setable[R]) *SetQuery[R]  { return s.add("UNION ALL", q) }
func (s *SetQuery[R]) Intersect(q Setable[R]) *SetQuery[R] { return s.add("INTERSECT", q) }
func (s *SetQuery[R]) Except(q Setable[R]) *SetQuery[R]    { return s.add("EXCEPT", q) }

func (s *SetQuery[R]) OrderBy(es ...Expr) *SetQuery[R] { s.order = append(s.order, es...); return s }
func (s *SetQuery[R]) Limit(n int) *SetQuery[R]        { s.limit = n; return s }
func (s *SetQuery[R]) Offset(n int) *SetQuery[R]       { s.offset = n; return s }

func (s *SetQuery[R]) build(b *builder) {
	for i, p := range s.parts {
		if i > 0 {
			b.sql(" ", p.kw, " ")
		}
		b.sql("(")
		p.q.build(b)
		b.sql(")")
	}
	list(b, " ORDER BY ", s.order)
	if s.limit > 0 {
		b.sql(" LIMIT ", strconv.Itoa(s.limit))
	}
	if s.offset > 0 {
		b.sql(" OFFSET ", strconv.Itoa(s.offset))
	}
}

func (s *SetQuery[R]) SQL() (string, []any) {
	var b builder
	s.build(&b)
	return b.sb.String(), b.args
}

func (s *SetQuery[R]) All(ctx context.Context) ([]R, error) {
	rm, err := modelOf(reflect.TypeFor[R]())
	if err != nil {
		return nil, err
	}
	sql, args := s.SQL()
	rv, err := query(ctx, s.db, rm, sql, args...)
	if err != nil {
		return nil, err
	}
	return rv.Interface().([]R), nil
}

func (s *SetQuery[R]) First(ctx context.Context) (R, error) {
	one := *s
	one.limit = 1
	return first(one.All(ctx))
}
