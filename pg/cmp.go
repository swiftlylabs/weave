package pg

import (
	"fmt"
	"strings"
)

func IsDistinctFrom[T any](a Typed[T], v T) Cond { return binop(a, "IS DISTINCT FROM", param(v)) }
func IsNotDistinctFrom[T any](a Typed[T], v T) Cond {
	return binop(a, "IS NOT DISTINCT FROM", param(v))
}

func IsDistinctFromCol[T any](a, c Typed[T]) Cond    { return binop(a, "IS DISTINCT FROM", c) }
func IsNotDistinctFromCol[T any](a, c Typed[T]) Cond { return binop(a, "IS NOT DISTINCT FROM", c) }

type Tuple []Expr

func Row(es ...Expr) Tuple { return es }

func (t Tuple) build(b *builder) {
	b.sql("(")
	for i, e := range t {
		if i > 0 {
			b.sql(", ")
		}
		e.build(b)
	}
	b.sql(")")
}

func RowGt(t Tuple, vals ...any) Cond  { return rowCmp(t, ">", vals) }
func RowGte(t Tuple, vals ...any) Cond { return rowCmp(t, ">=", vals) }
func RowLt(t Tuple, vals ...any) Cond  { return rowCmp(t, "<", vals) }
func RowLte(t Tuple, vals ...any) Cond { return rowCmp(t, "<=", vals) }

func rowCmp(t Tuple, op string, vals []any) Cond {
	if len(t) == 0 || len(t) != len(vals) {
		panic(fmt.Sprintf("weave: a row of %d columns needs %[1]d values, got %d", len(t), len(vals)))
	}
	return binop(t, op, expr[any](func(b *builder) {
		b.sql("(")
		for i, v := range vals {
			if i > 0 {
				b.sql(", ")
			}
			b.param(v)
		}
		b.sql(")")
	}))
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func EscapeLike(s string) string { return likeEscaper.Replace(s) }

func Contains(a Typed[string], s string) Cond    { return Like(a, "%"+EscapeLike(s)+"%") }
func StartsWith(a Typed[string], s string) Cond  { return Like(a, EscapeLike(s)+"%") }
func EndsWith(a Typed[string], s string) Cond    { return Like(a, "%"+EscapeLike(s)) }
func IContains(a Typed[string], s string) Cond   { return ILike(a, "%"+EscapeLike(s)+"%") }
func IStartsWith(a Typed[string], s string) Cond { return ILike(a, EscapeLike(s)+"%") }
func IEndsWith(a Typed[string], s string) Cond   { return ILike(a, "%"+EscapeLike(s)) }
