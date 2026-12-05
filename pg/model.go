package pg

import (
	"context"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/swiftlylabs/weave/pg/schema"
)

type DB = schema.DB

type field struct {
	name  string
	index []int
	typ   reflect.Type
	pk    bool
	auto  bool
	gen   bool
}

type relation struct {
	index []int
	typ   reflect.Type
	fk    string
	join  string
	left  string
	right string
}

type model struct {
	typ     reflect.Type
	table   string
	fields  []field
	written []field
	byName  map[string]int
	rels    map[string]relation
	columns string
}

var models sync.Map

func modelOf(t reflect.Type) (*model, error) {
	if m, ok := models.Load(t); ok {
		return m.(*model), nil
	}
	m, err := newModel(t, "")
	if err != nil {
		return nil, err
	}
	actual, _ := models.LoadOrStore(t, m)
	return actual.(*model), nil
}

func newModel(t reflect.Type, table string) (*model, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("weave: %s is not a struct", t)
	}
	m := &model{typ: t, table: table, byName: map[string]int{}, rels: map[string]relation{}}
	if err := m.collect(t, nil); err != nil {
		return nil, err
	}
	if len(m.fields) == 0 {
		return nil, fmt.Errorf("weave: %s has no columns", t)
	}
	cols := make([]string, len(m.fields))
	for i, f := range m.fields {
		cols[i] = m.col(f.name)
		if !f.gen {
			m.written = append(m.written, f)
		}
	}
	m.columns = strings.Join(cols, ", ")
	return m, nil
}

func (m *model) col(name string) string {
	if m.table == "" {
		return schema.Quote(name)
	}
	return m.table + "." + schema.Quote(name)
}

func (m *model) collect(t reflect.Type, index []int) error {
	for i := range t.NumField() {
		sf := t.Field(i)
		idx := append(slices.Clone(index), i)
		_, tagged := sf.Tag.Lookup("db")
		if sf.Anonymous && !tagged && sf.Type.Kind() == reflect.Struct {
			if err := m.collect(sf.Type, idx); err != nil {
				return err
			}
			continue
		}
		if !sf.IsExported() {
			continue
		}
		tag, err := schema.ParseField(sf.Name, sf.Tag)
		if err != nil {
			return fmt.Errorf("%w in %s", err, m.typ)
		}
		if tag.Skip {
			continue
		}
		if tag.Rel != "" {
			r, err := parseRelation(tag.Rel, idx, sf.Type)
			if err != nil {
				return fmt.Errorf("weave: %s.%s: %w", m.typ, sf.Name, err)
			}
			m.rels[sf.Name] = r
			continue
		}
		if _, dup := m.byName[tag.Column]; dup {
			return fmt.Errorf("weave: column %q appears twice in %s", tag.Column, m.typ)
		}
		m.byName[tag.Column] = len(m.fields)
		m.fields = append(m.fields, field{name: tag.Column, index: idx, typ: sf.Type, pk: tag.PK, auto: tag.Identity || tag.Default != "", gen: tag.Generated != ""})
	}
	return nil
}

func parseRelation(tag string, index []int, t reflect.Type) (relation, error) {
	r := relation{index: index, typ: t, fk: tag}
	if join, cols, ok := strings.Cut(tag, "("); ok {
		left, right, ok := strings.Cut(strings.TrimSuffix(cols, ")"), ",")
		if !ok || !strings.HasSuffix(cols, ")") || t.Kind() != reflect.Slice {
			return r, fmt.Errorf(`many-to-many relation needs a slice and rel:"join_table(this_id,other_id)", got %q`, tag)
		}
		r = relation{index: index, typ: t, join: strings.TrimSpace(join), left: strings.TrimSpace(left), right: strings.TrimSpace(right)}
	}
	return r, nil
}

func (m *model) needTable() error {
	if m.table == "" {
		return fmt.Errorf("weave: %s is not a table; run weave codegen on its package", m.typ)
	}
	return nil
}

func (m *model) singlePK() (field, error) {
	var pks []field
	for _, f := range m.fields {
		if f.pk {
			pks = append(pks, f)
		}
	}
	if len(pks) != 1 {
		return field{}, fmt.Errorf("weave: %s needs exactly one pk field here, it has %d", m.typ, len(pks))
	}
	return pks[0], nil
}

func (m *model) targets(fds []pgconn.FieldDescription) ([][]int, error) {
	idx := make([][]int, len(fds))
	for i, fd := range fds {
		f, ok := m.byName[fd.Name]
		if !ok {
			return nil, fmt.Errorf("weave: column %q has no field in %s", fd.Name, m.typ)
		}
		idx[i] = m.fields[f].index
	}
	return idx, nil
}

func scanInto(rows pgx.Rows, idx [][]int, rv reflect.Value, extra ...any) error {
	ptrs := slices.Clone(extra)
	for _, index := range idx {
		ptrs = append(ptrs, scanDest(rv.FieldByIndex(index)))
	}
	return rows.Scan(ptrs...)
}

func enumArgs(args []any) {
	for i := range args {
		if x, ok := enumParam(args[i]); ok {
			args[i] = x
		}
	}
}

func each[R any](ctx context.Context, db DB, m *model, sql string, args []any) iter.Seq2[R, error] {
	return func(yield func(R, error) bool) {
		var zero R
		enumArgs(args)
		rows, err := db.Query(ctx, sql, args...)
		if err != nil {
			yield(zero, err)
			return
		}
		defer rows.Close()
		idx, err := m.targets(rows.FieldDescriptions())
		if err != nil {
			yield(zero, err)
			return
		}
		for rows.Next() {
			var r R
			if err := scanInto(rows, idx, reflect.ValueOf(&r).Elem()); err != nil {
				yield(zero, err)
				return
			}
			if !yield(r, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(zero, err)
		}
	}
}

func query(ctx context.Context, db DB, m *model, sql string, args ...any) (reflect.Value, error) {
	enumArgs(args)
	out := reflect.MakeSlice(reflect.SliceOf(m.typ), 0, 0)
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	idx, err := m.targets(rows.FieldDescriptions())
	if err != nil {
		return out, err
	}
	for rows.Next() {
		v := reflect.New(m.typ).Elem()
		if err := scanInto(rows, idx, v); err != nil {
			return out, err
		}
		out = reflect.Append(out, v)
	}
	return out, rows.Err()
}

func Raw[T any](ctx context.Context, db DB, sql string, args ...any) ([]T, error) {
	m, err := modelOf(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	out, err := query(ctx, db, m, sql, args...)
	if err != nil {
		return nil, err
	}
	return out.Interface().([]T), nil
}
