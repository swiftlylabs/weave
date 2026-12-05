package pg

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
)

type CopyDB interface {
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error)
}

func Copy[R any](ctx context.Context, db CopyDB, t TableOf[R], rows []R) (int64, error) {
	tt := t.table()
	if tt.ident == nil {
		return 0, errors.New("weave: Copy needs a table made by NewTable, not a CTE")
	}
	var fields []field
	var names []string
	for _, f := range tt.model.written {
		if f.auto {
			zeros := 0
			for i := range rows {
				if reflect.ValueOf(&rows[i]).Elem().FieldByIndex(f.index).IsZero() {
					zeros++
				}
			}
			if zeros == len(rows) {
				continue
			}
			if zeros > 0 {
				return 0, fmt.Errorf("weave: Copy: %s is zero in some rows and set in others; Copy cannot write DEFAULT per row, use Insert", f.name)
			}
		}
		fields = append(fields, f)
		names = append(names, f.name)
	}
	return db.CopyFrom(ctx, tt.ident, names, pgx.CopyFromSlice(len(rows), func(i int) ([]any, error) {
		rv := reflect.ValueOf(&rows[i]).Elem()
		vals := make([]any, len(fields))
		for j, f := range fields {
			vals[j] = rv.FieldByIndex(f.index).Interface()
			if x, ok := enumParam(vals[j]); ok {
				if x != nil {
					return nil, fmt.Errorf("weave: Copy cannot write the enum array column %q, use Insert", f.name)
				}
				vals[j] = nil
			}
		}
		return vals, nil
	}))
}
