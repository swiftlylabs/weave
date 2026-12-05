package pg

import "strconv"

type Window struct {
	partition, order []Expr
}

func PartitionBy(es ...Expr) Window { return Window{partition: es} }

func (w Window) OrderBy(es ...Expr) Window {
	w.order = append(w.order[:len(w.order):len(w.order)], es...)
	return w
}

func Over[T any](e Typed[T], w Window) Typed[T] {
	return expr[T](func(b *builder) {
		e.build(b)
		b.sql(" OVER (")
		list(b, "PARTITION BY ", w.partition)
		if len(w.partition) > 0 && len(w.order) > 0 {
			b.sql(" ")
		}
		list(b, "ORDER BY ", w.order)
		b.sql(")")
	})
}

func RowNumber() Typed[int64] { return call[int64]("row_number") }
func Rank() Typed[int64]      { return call[int64]("rank") }
func DenseRank() Typed[int64] { return call[int64]("dense_rank") }

func Lag[T any](e Typed[T], offset int) Typed[*T]  { return call[*T]("lag", e, intLit(offset)) }
func Lead[T any](e Typed[T], offset int) Typed[*T] { return call[*T]("lead", e, intLit(offset)) }

func intLit(n int) Expr { return expr[any](func(b *builder) { b.sql(strconv.Itoa(n)) }) }
