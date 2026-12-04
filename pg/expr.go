package pg

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/swiftlylabs/weave/pg/schema"
)

type builder struct {
	sb   strings.Builder
	args []any
}

func (b *builder) sql(parts ...string) {
	for _, p := range parts {
		b.sb.WriteString(p)
	}
}

func (b *builder) param(v any) {
	if x, ok := enumParam(v); ok {
		v = x
	}
	b.args = append(b.args, v)
	b.sb.WriteString("$" + strconv.Itoa(len(b.args)))
}

type Expr interface {
	build(b *builder)
}

type Typed[T any] interface {
	Expr
	typeOf() T
}

type Cond = Typed[bool]

type expr[T any] func(b *builder)

func (e expr[T]) build(b *builder) { e(b) }
func (expr[T]) typeOf() (t T)      { return }

func param(v any) Expr { return expr[any](func(b *builder) { b.param(v) }) }

func binop(a Expr, op string, v Expr) Cond {
	return expr[bool](func(b *builder) {
		b.sql("(")
		a.build(b)
		b.sql(" ", op, " ")
		v.build(b)
		b.sql(")")
	})
}

func Eq[T any](a Typed[T], v T) Cond  { return binop(a, "=", param(v)) }
func Ne[T any](a Typed[T], v T) Cond  { return binop(a, "<>", param(v)) }
func Gt[T any](a Typed[T], v T) Cond  { return binop(a, ">", param(v)) }
func Gte[T any](a Typed[T], v T) Cond { return binop(a, ">=", param(v)) }
func Lt[T any](a Typed[T], v T) Cond  { return binop(a, "<", param(v)) }
func Lte[T any](a Typed[T], v T) Cond { return binop(a, "<=", param(v)) }

func EqCol[T any](a, c Typed[T]) Cond  { return binop(a, "=", c) }
func NeCol[T any](a, c Typed[T]) Cond  { return binop(a, "<>", c) }
func GtCol[T any](a, c Typed[T]) Cond  { return binop(a, ">", c) }
func GteCol[T any](a, c Typed[T]) Cond { return binop(a, ">=", c) }
func LtCol[T any](a, c Typed[T]) Cond  { return binop(a, "<", c) }
func LteCol[T any](a, c Typed[T]) Cond { return binop(a, "<=", c) }

func In[T any](a Typed[T], vs ...T) Cond    { return in(a, "IN", "false", vs) }
func NotIn[T any](a Typed[T], vs ...T) Cond { return in(a, "NOT IN", "true", vs) }

// in lists one parameter per value instead of = ANY($1), so enum types pgx does not know still encode.
func in[T any](a Expr, op, empty string, vs []T) Cond {
	return expr[bool](func(b *builder) {
		if len(vs) == 0 {
			b.sql(empty)
			return
		}
		b.sql("(")
		a.build(b)
		b.sql(" ", op, " (")
		for i, v := range vs {
			if i > 0 {
				b.sql(", ")
			}
			b.param(v)
		}
		b.sql("))")
	})
}

func InQuery(a Expr, sub Expr) Cond    { return binop(a, "IN", wrap(sub)) }
func NotInQuery(a Expr, sub Expr) Cond { return binop(a, "NOT IN", wrap(sub)) }
func Exists(sub Expr) Cond             { return prefix("EXISTS ", wrap(sub)) }
func NotExists(sub Expr) Cond          { return prefix("NOT EXISTS ", wrap(sub)) }

func wrap(e Expr) Expr {
	return expr[any](func(b *builder) {
		b.sql("(")
		e.build(b)
		b.sql(")")
	})
}

func prefix(p string, e Expr) Cond {
	return expr[bool](func(b *builder) {
		b.sql(p)
		e.build(b)
	})
}

func suffix(e Expr, s string) Cond {
	return expr[bool](func(b *builder) {
		b.sql("(")
		e.build(b)
		b.sql(s, ")")
	})
}

func IsNull(a Expr) Cond    { return suffix(a, " IS NULL") }
func IsNotNull(a Expr) Cond { return suffix(a, " IS NOT NULL") }

func Between[T any](a Typed[T], lo, hi T) Cond {
	return between(a, "BETWEEN", lo, hi)
}

func NotBetween[T any](a Typed[T], lo, hi T) Cond {
	return between(a, "NOT BETWEEN", lo, hi)
}

func between(a Expr, op string, lo, hi any) Cond {
	return expr[bool](func(b *builder) {
		b.sql("(")
		a.build(b)
		b.sql(" ", op, " ")
		b.param(lo)
		b.sql(" AND ")
		b.param(hi)
		b.sql(")")
	})
}

func Like(a Typed[string], pattern string) Cond     { return binop(a, "LIKE", param(pattern)) }
func NotLike(a Typed[string], pattern string) Cond  { return binop(a, "NOT LIKE", param(pattern)) }
func ILike(a Typed[string], pattern string) Cond    { return binop(a, "ILIKE", param(pattern)) }
func NotILike(a Typed[string], pattern string) Cond { return binop(a, "NOT ILIKE", param(pattern)) }

func ArrayContains[T any](a Typed[[]T], v []T) Cond  { return binop(a, "@>", param(v)) }
func ArrayContained[T any](a Typed[[]T], v []T) Cond { return binop(a, "<@", param(v)) }
func ArrayOverlaps[T any](a Typed[[]T], v []T) Cond  { return binop(a, "&&", param(v)) }

// And joins conditions, skipping nil ones so filters can be built conditionally; with none it is true.
func And(cs ...Cond) Cond { return join(cs, " AND ", "true") }

// Or joins conditions, skipping nil ones; with none it is false.
func Or(cs ...Cond) Cond { return join(cs, " OR ", "false") }

func join(cs []Cond, sep, empty string) Cond {
	var live []Cond
	for _, c := range cs {
		if c != nil {
			live = append(live, c)
		}
	}
	return expr[bool](func(b *builder) {
		if len(live) == 0 {
			b.sql(empty)
			return
		}
		if len(live) == 1 {
			live[0].build(b)
			return
		}
		b.sql("(")
		for i, c := range live {
			if i > 0 {
				b.sql(sep)
			}
			c.build(b)
		}
		b.sql(")")
	})
}

func Not(c Cond) Cond { return prefix("NOT ", c) }

func Asc(e Expr) Expr  { return order(e, " ASC") }
func Desc(e Expr) Expr { return order(e, " DESC") }

func order(e Expr, dir string) Expr {
	return expr[any](func(b *builder) {
		e.build(b)
		b.sql(dir)
	})
}

func call[T any](fn string, args ...Expr) Typed[T] {
	return expr[T](func(b *builder) {
		b.sql(fn, "(")
		for i, a := range args {
			if i > 0 {
				b.sql(", ")
			}
			a.build(b)
		}
		b.sql(")")
	})
}

type Number interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~float32 | ~float64
}

func Count() Typed[int64]                      { return expr[int64](func(b *builder) { b.sql("count(*)") }) }
func CountOf(e Expr) Typed[int64]              { return call[int64]("count", e) }
func CountDistinct(e Expr) Typed[int64]        { return call[int64]("count", prefix("DISTINCT ", e)) }
func Sum[T Number](e Typed[T]) Typed[*float64] { return call[*float64]("sum", e) }
func Avg[T Number](e Typed[T]) Typed[*float64] { return call[*float64]("avg", e) }
func Min[T any](e Typed[T]) Typed[*T]          { return call[*T]("min", e) }
func Max[T any](e Typed[T]) Typed[*T]          { return call[*T]("max", e) }

// Sql is a raw SQL expression with ? placeholders. An Expr argument is written in place (a column, a subquery);
// anything else is sent as a parameter. A ? inside quotes is left alone and ?? writes a literal ?.
func Sql[T any](sql string, args ...any) Typed[T] {
	parts := splitPlaceholders(sql)
	if len(parts)-1 != len(args) {
		panic(fmt.Sprintf("weave: %q has %d placeholders but got %d args", sql, len(parts)-1, len(args)))
	}
	return expr[T](func(b *builder) {
		for i, p := range parts {
			b.sql(p)
			if i < len(args) {
				if e, ok := args[i].(Expr); ok {
					e.build(b)
				} else {
					b.param(args[i])
				}
			}
		}
	})
}

func splitPlaceholders(sql string) []string {
	var parts []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '?' && i+1 < len(sql) && sql[i+1] == '?':
			i++
		case c == '?':
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	return append(parts, cur.String())
}

type Column[T any] struct {
	table *tableInfo
	name  string
}

func NewColumn[T any](t TableRef, name string) Column[T] {
	return Column[T]{table: t.info(), name: name}
}

func (c Column[T]) build(b *builder) { b.sql(c.table.ref, ".", schema.Quote(c.name)) }
func (Column[T]) typeOf() (t T)      { return }
func (c Column[T]) Name() string     { return c.name }
func (c Column[T]) column() string   { return c.name }
func (c Column[T]) selection() []selected {
	return []selected{{expr: c, name: c.name}}
}

type ColumnRef interface {
	Expr
	column() string
}

func Excluded[T any](c Column[T]) Typed[T] {
	return expr[T](func(b *builder) { b.sql("excluded.", schema.Quote(c.name)) })
}

type Assignment struct {
	column string
	value  Expr
}

func Set[T any](c Column[T], v T) Assignment            { return Assignment{c.name, param(v)} }
func SetExpr[T any](c Column[T], e Typed[T]) Assignment { return Assignment{c.name, e} }
func SetNull(c ColumnRef) Assignment {
	return Assignment{c.column(), expr[any](func(b *builder) { b.sql("NULL") })}
}

func buildSets(b *builder, sets []Assignment) {
	for i, s := range sets {
		if i > 0 {
			b.sql(", ")
		}
		b.sql(schema.Quote(s.column), " = ")
		s.value.build(b)
	}
}

type Selectable interface {
	selection() []selected
}

type selected struct {
	expr  Expr
	name  string
	table *tableInfo
}

type named struct {
	e    Expr
	name string
}

func (n named) selection() []selected { return []selected{{expr: n.e, name: n.name}} }

func As(e Expr, name string) Selectable { return named{e, name} }
