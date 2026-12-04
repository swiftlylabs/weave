package pg

import (
	"context"
	"encoding/hex"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/swiftlylabs/weave/pg/schema"
)

type Loader[P any] interface {
	parent(P)
	load(ctx context.Context, db DB, parents reflect.Value) error
}

type Relation[P, C any] struct {
	field string
	where []Cond
	order []Expr
	limit int
	cols  []string
	with  []Loader[C]
}

func NewRelation[P, C any](field string) Relation[P, C] {
	return Relation[P, C]{field: field}
}

func (r Relation[P, C]) Where(c Cond) Relation[P, C] {
	r.where = append(r.where[:len(r.where):len(r.where)], c)
	return r
}

func (r Relation[P, C]) OrderBy(es ...Expr) Relation[P, C] {
	r.order = append(r.order[:len(r.order):len(r.order)], es...)
	return r
}

// Limit caps the related rows per parent row, not in total.
func (r Relation[P, C]) Limit(n int) Relation[P, C] {
	r.limit = n
	return r
}

// Columns reads only these columns of the related rows. The primary key and the keys that relations of C need are
// read too, whatever is named here.
func (r Relation[P, C]) Columns(cols ...ColumnRef) Relation[P, C] {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.column()
	}
	r.cols = names
	return r
}

func (r Relation[P, C]) With(ls ...Loader[C]) Relation[P, C] {
	r.with = append(r.with[:len(r.with):len(r.with)], ls...)
	return r
}

func (Relation[P, C]) parent(P) {}

func Load[R any](ctx context.Context, db DB, rows []R, ls ...Loader[R]) error {
	rv := reflect.ValueOf(rows)
	for _, l := range ls {
		if err := l.load(ctx, db, rv); err != nil {
			return err
		}
	}
	return nil
}

func (r Relation[P, C]) load(ctx context.Context, db DB, parents reflect.Value) error {
	if parents.Len() == 0 {
		return nil
	}
	pm, err := modelOf(reflect.TypeFor[P]())
	if err != nil {
		return err
	}
	cm, err := modelOf(reflect.TypeFor[C]())
	if err == nil {
		err = cm.needTable()
	}
	if err != nil {
		return err
	}
	rel, ok := pm.rels[r.field]
	if !ok {
		return fmt.Errorf("weave: %s has no relation %q", pm.typ, r.field)
	}
	if err := r.loadRel(ctx, db, parents, pm, cm, rel); err != nil {
		return fmt.Errorf("weave: loading %s.%s: %w", pm.typ, r.field, err)
	}
	return nil
}

// loadRel reads every related row for all parents in one query. The query returns the key that matches each row to
// its parent as its first column.
func (r Relation[P, C]) loadRel(ctx context.Context, db DB, parents reflect.Value, pm, cm *model, rel relation) error {
	var keyCol, from string
	var parentKey field
	_, parentHasFK := pm.byName[rel.fk]
	_, childHasFK := cm.byName[rel.fk]
	switch {
	case rel.join != "":
		ppk, err := pm.singlePK()
		if err != nil {
			return err
		}
		cpk, err := cm.singlePK()
		if err != nil {
			return err
		}
		parentKey = ppk
		keyCol = "j." + schema.Quote(rel.left)
		from = cm.table + " JOIN " + schema.Quote(rel.join) + " j ON j." + schema.Quote(rel.right) + " = " + cm.col(cpk.name)
	case parentHasFK && rel.typ.Kind() != reflect.Slice:
		cpk, err := cm.singlePK()
		if err != nil {
			return err
		}
		parentKey = pm.fields[pm.byName[rel.fk]]
		keyCol = cm.col(cpk.name)
		from = cm.table
	case childHasFK:
		ppk, err := pm.singlePK()
		if err != nil {
			return err
		}
		parentKey = ppk
		keyCol = cm.col(rel.fk)
		from = cm.table
	default:
		return fmt.Errorf("neither %s nor %s has a column %q", pm.typ, cm.typ, rel.fk)
	}

	keys, positions := parentKeys(parents, parentKey)
	if keys.Len() == 0 {
		return assign(parents, rel, positions, reflect.MakeSlice(reflect.SliceOf(cm.typ), 0, 0), nil)
	}
	fields, err := cm.selected(r.cols)
	if err != nil {
		return err
	}
	cols := make([]string, len(fields))
	for i, f := range fields {
		cols[i] = cm.col(f.name)
	}
	var order []Expr
	for _, f := range cm.pks() {
		order = append(order, expr[any](func(b *builder) { b.sql(cm.col(f.name)) }))
	}
	if len(r.order) > 0 {
		order = r.order
	}

	var b builder
	inner := func() {
		b.sql("SELECT ", keyCol, " AS __weave_key, ", strings.Join(cols, ", "))
		if r.limit > 0 {
			b.sql(", row_number() OVER (PARTITION BY ", keyCol)
			list(&b, " ORDER BY ", order)
			b.sql(") AS __weave_rn")
		}
		b.sql(" FROM ", from, " WHERE ", keyCol, " = ANY(")
		b.param(keys.Interface())
		b.sql(")")
		for _, w := range r.where {
			b.sql(" AND ")
			w.build(&b)
		}
	}
	if r.limit > 0 {
		names := []string{"__weave_key"}
		for _, f := range fields {
			names = append(names, schema.Quote(f.name))
		}
		b.sql("SELECT ", strings.Join(names, ", "), " FROM (")
		inner()
		b.sql(") s WHERE __weave_rn <= ", strconv.Itoa(r.limit), " ORDER BY __weave_rn")
	} else {
		inner()
		list(&b, " ORDER BY ", order)
	}

	rows, err := db.Query(ctx, b.sb.String(), b.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	idx, err := cm.targets(rows.FieldDescriptions()[1:])
	if err != nil {
		return err
	}
	children := reflect.MakeSlice(reflect.SliceOf(cm.typ), 0, 0)
	var childKeys []string
	for rows.Next() {
		var k any
		v := reflect.New(cm.typ).Elem()
		if err := scanInto(rows, idx, v, &k); err != nil {
			return err
		}
		children = reflect.Append(children, v)
		childKeys = append(childKeys, key(reflect.ValueOf(k)))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, l := range r.with {
		if err := l.load(ctx, db, children); err != nil {
			return err
		}
	}
	return assign(parents, rel, positions, children, childKeys)
}

func (m *model) pks() []field {
	var out []field
	for _, f := range m.fields {
		if f.pk {
			out = append(out, f)
		}
	}
	return out
}

func (m *model) selected(names []string) ([]field, error) {
	if len(names) == 0 {
		return m.fields, nil
	}
	for _, n := range names {
		if _, ok := m.byName[n]; !ok {
			return nil, fmt.Errorf("weave: %s has no column %q", m.typ, n)
		}
	}
	var out []field
	for _, f := range m.fields {
		if f.pk || slices.Contains(names, f.name) || m.isRelationKey(f.name) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *model) isRelationKey(col string) bool {
	for _, r := range m.rels {
		if r.join == "" && r.fk == col {
			return true
		}
	}
	return false
}

func nullField(t reflect.Type) (val, valid int, ok bool) {
	if t.Kind() != reflect.Struct || t.NumField() != 2 {
		return 0, 0, false
	}
	for i := range 2 {
		if f := t.Field(i); f.Name == "Valid" && f.Type.Kind() == reflect.Bool {
			return 1 - i, i, true
		}
	}
	return 0, 0, false
}

func valueType(t reflect.Type) reflect.Type {
	for {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
			continue
		}
		if val, _, ok := nullField(t); ok {
			t = t.Field(val).Type
			continue
		}
		return t
	}
}

func valueOf(v reflect.Value) (reflect.Value, bool) {
	for {
		if !v.IsValid() {
			return v, false
		}
		if v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
			if v.IsNil() {
				return v, false
			}
			v = v.Elem()
			continue
		}
		val, valid, ok := nullField(v.Type())
		if !ok {
			return v, true
		}
		if !v.Field(valid).Bool() {
			return v, false
		}
		v = v.Field(val)
	}
}

func parentKeys(parents reflect.Value, f field) (reflect.Value, []string) {
	keys := reflect.MakeSlice(reflect.SliceOf(valueType(f.typ)), 0, parents.Len())
	positions := make([]string, parents.Len())
	seen := map[string]bool{}
	for i := range parents.Len() {
		v, ok := valueOf(parents.Index(i).FieldByIndex(f.index))
		if !ok {
			continue
		}
		k := key(v)
		positions[i] = k
		if !seen[k] {
			seen[k] = true
			keys = reflect.Append(keys, v)
		}
	}
	return keys, positions
}

func assign(parents reflect.Value, rel relation, positions []string, children reflect.Value, childKeys []string) error {
	byKey := map[string][]int{}
	for i, k := range childKeys {
		byKey[k] = append(byKey[k], i)
	}
	for i := range parents.Len() {
		var idx []int
		if positions[i] != "" {
			idx = byKey[positions[i]]
		}
		dst := parents.Index(i).FieldByIndex(rel.index)
		switch {
		case rel.typ.Kind() == reflect.Slice:
			s := reflect.MakeSlice(rel.typ, 0, len(idx))
			for _, j := range idx {
				s = reflect.Append(s, children.Index(j))
			}
			dst.Set(s)
		case len(idx) == 0:
			dst.SetZero()
		case rel.typ.Kind() == reflect.Pointer:
			p := reflect.New(rel.typ.Elem())
			p.Elem().Set(children.Index(idx[0]))
			dst.Set(p)
		default:
			dst.Set(children.Index(idx[0]))
		}
	}
	return nil
}

// key makes values comparable across int sizes, named types and NULL wrappers: an int32 foreign key matches an
// int64 primary key, a pgtype.Int8 matches an int64, and a uuid.UUID matches the [16]byte pgx returns.
func key(v reflect.Value) string {
	v, ok := valueOf(v)
	if !ok {
		return ""
	}
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "i" + strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "i" + strconv.FormatUint(v.Uint(), 10)
	case reflect.String:
		return "s" + v.String()
	case reflect.Array, reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			b := make([]byte, v.Len())
			reflect.Copy(reflect.ValueOf(b), v)
			return "b" + hex.EncodeToString(b)
		}
	}
	return fmt.Sprintf("%T:%v", v.Interface(), v.Interface())
}
