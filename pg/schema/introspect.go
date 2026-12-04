package schema

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Lock is the advisory lock key every schema change takes, so replicas never apply one twice.
const Lock = 0x77656176655f6d67

const MigrationsTable = "weave_migrations"

var ErrDataLoss = errors.New("weave: the schema change drops data")

// Introspect reads tables, columns, keys, unique constraints, checks, indexes (including partial and expression
// indexes) and enums. "" (the default) is the connection's current schema, and its tables come back with an empty
// Schema. Views, triggers and policies are not read into the schema: they are listed in Unmanaged.
func Introspect(ctx context.Context, db DB, schemas ...string) (Schema, error) {
	s := Schema{Version: Version, Enums: []Enum{}, Tables: []Table{}}
	var current string
	if err := db.QueryRow(ctx, "SELECT current_schema()").Scan(&current); err != nil {
		return s, err
	}
	if len(schemas) == 0 {
		schemas = []string{""}
	}
	names := make([]string, len(schemas))
	for i, n := range schemas {
		names[i] = cmpOr(n, current)
	}
	local := func(n string) string {
		if n == current {
			return ""
		}
		return n
	}
	tables := map[string]*Table{}
	table := func(nsp, name string) *Table { return tables[Key(local(nsp), name)] }

	rows, err := db.Query(ctx, `
		SELECT n.nspname::text, c.relname::text, a.attname::text, format_type(a.atttypid, a.atttypmod), a.attnotnull,
			coalesce(pg_get_expr(d.adbin, d.adrelid), ''), a.attidentity <> ''
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND n.nspname = ANY($1)
		ORDER BY n.nspname, c.relname, a.attnum`, names)
	if err != nil {
		return s, err
	}
	var order []string
	for rows.Next() {
		var nsp, name string
		var c Column
		if err := rows.Scan(&nsp, &name, &c.Name, &c.Type, &c.NotNull, &c.Default, &c.Identity); err != nil {
			rows.Close()
			return s, err
		}
		if name == MigrationsTable {
			continue
		}
		c.Default = NormalizeDefault(c.Default)
		k := Key(local(nsp), name)
		if tables[k] == nil {
			tables[k] = &Table{Schema: local(nsp), Name: name}
			order = append(order, k)
		}
		tables[k].Columns = append(tables[k].Columns, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, err
	}

	rows, err = db.Query(ctx, `
		SELECT n.nspname::text, c.relname::text, k.conname::text, k.contype::text,
			ARRAY(SELECT a.attname::text FROM unnest(k.conkey) WITH ORDINALITY u(n, o)
				JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = u.n ORDER BY u.o),
			coalesce(fn.nspname::text, ''), coalesce(fc.relname::text, ''),
			ARRAY(SELECT a.attname::text FROM unnest(k.confkey) WITH ORDINALITY u(n, o)
				JOIN pg_attribute a ON a.attrelid = k.confrelid AND a.attnum = u.n ORDER BY u.o),
			k.confdeltype::text, k.confupdtype::text
		FROM pg_constraint k
		JOIN pg_class c ON c.oid = k.conrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_class fc ON fc.oid = k.confrelid
		LEFT JOIN pg_namespace fn ON fn.oid = fc.relnamespace
		WHERE k.contype IN ('p', 'u', 'f') AND n.nspname = ANY($1)
		ORDER BY 1, 2, 3`, names)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var nsp, name, con, typ, refNsp, refTable, onDel, onUpd string
		var cols, refCols []string
		if err := rows.Scan(&nsp, &name, &con, &typ, &cols, &refNsp, &refTable, &refCols, &onDel, &onUpd); err != nil {
			rows.Close()
			return s, err
		}
		t := table(nsp, name)
		if t == nil {
			continue
		}
		switch typ {
		case "p":
			t.PrimaryKey = cols
			if con != name+"_pkey" {
				t.PKName = con
			}
		case "u":
			t.Uniques = append(t.Uniques, Constraint{Name: con, Columns: cols})
		case "f":
			t.ForeignKeys = append(t.ForeignKeys, ForeignKey{Name: con, Columns: cols, RefSchema: local(refNsp), RefTable: refTable,
				RefColumns: refCols, OnDelete: actions[onDel], OnUpdate: actions[onUpd]})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, err
	}

	rows, err = db.Query(ctx, `
		SELECT n.nspname::text, c.relname::text, k.conname::text, pg_get_expr(k.conbin, k.conrelid)
		FROM pg_constraint k
		JOIN pg_class c ON c.oid = k.conrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE k.contype = 'c' AND n.nspname = ANY($1)
		ORDER BY 1, 2, 3`, names)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var nsp, name string
		var ck Check
		if err := rows.Scan(&nsp, &name, &ck.Name, &ck.Expr); err != nil {
			rows.Close()
			return s, err
		}
		ck.Expr = ExprText(ck.Expr)
		if t := table(nsp, name); t != nil {
			t.Checks = append(t.Checks, ck)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, err
	}

	// Each key column is read as PostgreSQL prints it: a column name, or an expression such as lower(email).
	rows, err = db.Query(ctx, `
		SELECT n.nspname::text, c.relname::text, ic.relname::text, i.indisunique,
			ARRAY(SELECT pg_get_indexdef(i.indexrelid, k, true)
				|| CASE WHEN (i.indoption[k-1]::int & 1) = 1 THEN ' DESC' ELSE '' END
				|| CASE WHEN ((i.indoption[k-1]::int & 2) = 2) <> ((i.indoption[k-1]::int & 1) = 1)
					THEN CASE WHEN (i.indoption[k-1]::int & 2) = 2 THEN ' NULLS FIRST' ELSE ' NULLS LAST' END
					ELSE '' END
				FROM generate_series(1, i.indnkeyatts::int) k ORDER BY k),
			coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ANY($1)
			AND NOT EXISTS (SELECT 1 FROM pg_constraint k WHERE k.conindid = i.indexrelid AND k.contype IN ('p', 'u', 'x'))
		ORDER BY 1, 2, 3`, names)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var nsp, name, pred string
		var ix Index
		if err := rows.Scan(&nsp, &name, &ix.Name, &ix.Unique, &ix.Columns, &pred); err != nil {
			rows.Close()
			return s, err
		}
		ix.Columns = unquoteAll(ix.Columns)
		ix.Where = ExprText(pred)
		if t := table(nsp, name); t != nil {
			t.Indexes = append(t.Indexes, ix)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, err
	}

	rows, err = db.Query(ctx, `
		SELECT t.typname::text, array_agg(e.enumlabel::text ORDER BY e.enumsortorder)
		FROM pg_type t JOIN pg_enum e ON e.enumtypid = t.oid JOIN pg_namespace n ON n.oid = t.typnamespace
		WHERE n.nspname = $1 GROUP BY 1 ORDER BY 1`, current)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var e Enum
		if err := rows.Scan(&e.Name, &e.Values); err != nil {
			rows.Close()
			return s, err
		}
		s.Enums = append(s.Enums, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, err
	}

	rows, err = db.Query(ctx, `
		SELECT 'view ' || n.nspname::text || '.' || c.relname::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('v', 'm') AND n.nspname = ANY($1)
		UNION ALL
		SELECT 'trigger ' || t.tgname::text || ' on ' || n.nspname::text || '.' || c.relname::text FROM pg_trigger t
			JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE NOT t.tgisinternal AND n.nspname = ANY($1)
		UNION ALL
		SELECT 'policy ' || p.polname::text || ' on ' || n.nspname::text || '.' || c.relname::text FROM pg_policy p
			JOIN pg_class c ON c.oid = p.polrelid JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = ANY($1)
		ORDER BY 1`, names)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return s, err
		}
		s.Unmanaged = append(s.Unmanaged, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return s, err
	}

	for _, k := range order {
		s.Tables = append(s.Tables, *tables[k])
	}
	s.Sort()
	return s, nil
}

var actions = map[string]string{"a": "", "r": "RESTRICT", "c": "CASCADE", "n": "SET NULL", "d": "SET DEFAULT"}

// unquoteAll drops the quotes PostgreSQL puts around a column name that needs them, so the name matches the one
// written in a Go tag.
func unquoteAll(names []string) []string {
	for i, n := range names {
		if len(n) >= 2 && n[0] == '"' && n[len(n)-1] == '"' && !strings.Contains(n[1:len(n)-1], `"`) {
			names[i] = n[1 : len(n)-1]
		}
	}
	return names
}

func cmpOr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// Push makes the database match s: it reads the live schema, diffs and applies the change in one transaction under
// the schema lock. It refuses a change that drops data (ErrDataLoss) unless allowDataLoss is set; renames are never
// guessed, so a renamed column is a drop plus an add here. Use migrations for production databases.
func Push(ctx context.Context, db DB, s Schema, allowDataLoss bool) (Plan, error) {
	var plan Plan
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(Lock)); err != nil {
			return err
		}
		live, err := Introspect(ctx, tx, Schemas(s)...)
		if err != nil {
			return err
		}
		plan = Diff(live, s, Renames{})
		if lost := plan.Destructive(); len(lost) > 0 && !allowDataLoss {
			return fmt.Errorf("%w:\n%s", ErrDataLoss, strings.Join(lost, "\n"))
		}
		return exec(ctx, tx, plan)
	})
	return plan, err
}

func Apply(ctx context.Context, db DB, plan Plan) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(Lock)); err != nil {
			return err
		}
		return exec(ctx, tx, plan)
	})
}

func exec(ctx context.Context, tx pgx.Tx, plan Plan) error {
	for _, st := range plan.Statements {
		if strings.HasPrefix(st.SQL, "--") {
			return fmt.Errorf("weave: %s", strings.TrimPrefix(st.SQL, "-- weave: "))
		}
		if _, err := tx.Exec(ctx, st.SQL); err != nil {
			return fmt.Errorf("weave: %s: %w", st.SQL, err)
		}
	}
	return nil
}

func Schemas(s Schema) []string {
	out := []string{""}
	for _, t := range s.Tables {
		if !slices.Contains(out, t.Schema) {
			out = append(out, t.Schema)
		}
	}
	return out
}
