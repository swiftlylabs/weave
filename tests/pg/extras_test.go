package pg_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/pg/schema"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

type lineItem struct {
	ID    int64 `db:"id,pk,identity"`
	Qty   float64
	Price float64
	Total float64 `generated:"qty * price"`
}

var items = pg.NewTable[lineItem]("line_items")

var itemsSchema = schema.Schema{Enums: []schema.Enum{}, Tables: []schema.Table{{
	Name: "line_items",
	Columns: []schema.Column{
		{Name: "id", Type: "bigint", NotNull: true, Identity: true},
		{Name: "qty", Type: "double precision", NotNull: true},
		{Name: "price", Type: "double precision", NotNull: true},
		{Name: "total", Type: "double precision", NotNull: true, Generated: "qty * price"},
	},
	PrimaryKey: []string{"id"},
}}}

func TestLockWaitSQL(t *testing.T) {
	u := testdb.Users
	sql, _ := pg.Select(nil, u).ForUpdate().SkipLocked().SQL()
	if !strings.HasSuffix(sql, ` FOR UPDATE SKIP LOCKED`) {
		t.Errorf("got %s", sql)
	}
	sql, _ = pg.Select(nil, u).NoWait().ForShare().SQL()
	if !strings.HasSuffix(sql, ` FOR SHARE NOWAIT`) {
		t.Errorf("the order of the calls does not matter: %s", sql)
	}
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "need a lock: call ForUpdate") {
			t.Fatal(r)
		}
	}()
	pg.Select(nil, u).SkipLocked().SQL()
}

func TestDistinctOnSQL(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Select(nil, u).DistinctOn(u.TeamID).OrderBy(u.TeamID, pg.Desc(u.ID)).SQL()
	wantSQL(t, sql, args, `SELECT DISTINCT ON ("users"."team_id") `+userCols+` FROM "users" ORDER BY "users"."team_id", "users"."id" DESC`)

	sql, args = pg.SelectAs[struct{ TeamID *int64 }](nil, u.TeamID).From(u).DistinctOn(u.TeamID).SQL()
	wantSQL(t, sql, args, `SELECT DISTINCT ON ("users"."team_id") "users"."team_id" AS "team_id" FROM "users"`)
}

func TestCoalesceSQL(t *testing.T) {
	p := testdb.Posts
	sql, args := pg.SelectAs[struct{ Total float64 }](nil, pg.As(pg.Coalesce(pg.Sum(p.Score), 0.0), "total")).From(p).SQL()
	wantSQL(t, sql, args, `SELECT coalesce(sum("posts"."score"), $1) AS "total" FROM "posts"`, 0.0)
}

func TestConditionalUpsertSQL(t *testing.T) {
	u := testdb.Users
	row := testdb.User{Email: "a@x", Name: "A"}
	base, baseArgs := pg.Insert(nil, u).Values(row).SQL()
	set := pg.SetExpr(u.Name, pg.Excluded(u.Name))

	sql, _ := pg.Insert(nil, u).Values(row).OnConflict(u.Email).DoUpdate(set).SQL()
	if want := base + ` ON CONFLICT ("email") DO UPDATE SET "name" = excluded."name"`; sql != want {
		t.Errorf("got  %s\nwant %s", sql, want)
	}
	sql, _ = pg.Insert(nil, u).Values(row).OnConflict(u.Email).DoUpdateWhere(pg.NeCol(u.Name, pg.Excluded(u.Name)), set).SQL()
	if want := base + ` ON CONFLICT ("email") DO UPDATE SET "name" = excluded."name" WHERE ("users"."name" <> excluded."name")`; sql != want {
		t.Errorf("got  %s\nwant %s", sql, want)
	}
	sql, args := pg.Insert(nil, u).Values(row).OnConflict(u.Email).DoUpdateWhere(pg.Lt(u.ID, int64(5)), set).SQL()
	want := base + fmt.Sprintf(` ON CONFLICT ("email") DO UPDATE SET "name" = excluded."name" WHERE ("users"."id" < $%d)`, len(baseArgs)+1)
	if sql != want || len(args) != len(baseArgs)+1 || args[len(args)-1] != int64(5) {
		t.Errorf("the condition's parameter follows the row's:\n%s\n%#v", sql, args)
	}
}

func TestInsertSkipsGeneratedColumns(t *testing.T) {
	sql, args := pg.Insert(nil, items).Values(lineItem{Qty: 2, Price: 1.5, Total: 99}).SQL()
	wantSQL(t, sql, args, `INSERT INTO "line_items" ("id", "qty", "price") VALUES (DEFAULT, $1, $2)`, 2.0, 1.5)
}

func TestConstraintViolationHelpers(t *testing.T) {
	uniq := fmt.Errorf("weave: %w", &pgconn.PgError{Code: "23505", ConstraintName: "users_email_key"})
	fk := fmt.Errorf("weave: %w", &pgconn.PgError{Code: "23503", ConstraintName: "posts_author_id_fkey"})
	if c, ok := pg.IsUniqueViolation(uniq); !ok || c != "users_email_key" {
		t.Errorf("unique: %q %v", c, ok)
	}
	if c, ok := pg.IsForeignKeyViolation(fk); !ok || c != "posts_author_id_fkey" {
		t.Errorf("foreign key: %q %v", c, ok)
	}
	for _, err := range []error{nil, errors.New("plain"), fk} {
		if _, ok := pg.IsUniqueViolation(err); ok {
			t.Errorf("%v is not a unique violation", err)
		}
	}
	if _, ok := pg.IsForeignKeyViolation(uniq); ok {
		t.Error("a unique violation is not a foreign key violation")
	}
}

type fakeCopy struct {
	table pgx.Identifier
	cols  []string
	rows  [][]any
}

func (f *fakeCopy) CopyFrom(ctx context.Context, table pgx.Identifier, cols []string, src pgx.CopyFromSource) (int64, error) {
	f.table, f.cols = table, cols
	for src.Next() {
		v, err := src.Values()
		if err != nil {
			return 0, err
		}
		f.rows = append(f.rows, v)
	}
	return int64(len(f.rows)), src.Err()
}

func TestCopyColumns(t *testing.T) {
	ctx := context.Background()
	f := &fakeCopy{}
	n, err := pg.Copy(ctx, f, testdb.Users, []testdb.User{
		{Email: "a@x", Name: "A", Tags: []string{"x"}, Role: testdb.RoleAdmin},
		{Email: "b@x", Name: "B", Role: testdb.RoleMember},
	})
	must(t, err)
	if n != 2 || !slices.Equal(f.table, pgx.Identifier{"users"}) {
		t.Fatalf("copied %d into %v", n, f.table)
	}
	if want := []string{"email", "name", "role", "team_id", "tags", "settings", "roles"}; !slices.Equal(f.cols, want) {
		t.Fatalf("identity and zero defaults are left to the database, set ones are written: %v", f.cols)
	}
	if f.rows[0][0] != "a@x" || f.rows[0][2] != testdb.RoleAdmin || f.rows[1][6] != nil {
		t.Fatalf("values: %#v", f.rows)
	}
	_, err = pg.Copy(ctx, &fakeCopy{}, testdb.Users, []testdb.User{{Email: "a@x", Name: "A", Roles: &[]testdb.Role{testdb.RoleAdmin}}})
	if err == nil || !strings.Contains(err.Error(), "enum array column") {
		t.Fatalf("enum arrays cannot go through COPY: %v", err)
	}

	f = &fakeCopy{}
	_, err = pg.Copy(ctx, f, items, []lineItem{{Qty: 1, Price: 2, Total: 7}})
	must(t, err)
	if !slices.Equal(f.cols, []string{"qty", "price"}) {
		t.Fatalf("generated columns are never written: %v", f.cols)
	}

	_, err = pg.Copy(ctx, &fakeCopy{}, testdb.Users, []testdb.User{{ID: 5, Email: "a@x", Name: "A"}, {Email: "b@x", Name: "B"}})
	if err == nil || !strings.Contains(err.Error(), "zero in some rows") {
		t.Fatalf("a mix of set and zero identity values is refused: %v", err)
	}
}

func TestDiffGeneratedColumns(t *testing.T) {
	id := schema.Column{Name: "id", Type: "integer", NotNull: true}
	with := func(c schema.Column) schema.Schema { return schema.Schema{Tables: []schema.Table{table("t", id, c)}} }
	plain := schema.Column{Name: "n", Type: "integer"}
	double := schema.Column{Name: "n", Type: "integer", Generated: "id * 2"}
	triple := schema.Column{Name: "n", Type: "integer", Generated: "id * 3"}

	if sql := schema.Diff(schema.Schema{}, with(double), schema.Renames{}).SQL(); !strings.Contains(sql, `"n" integer GENERATED ALWAYS AS (id * 2) STORED,`) {
		t.Errorf("create: %s", sql)
	}
	for name, tc := range map[string]struct {
		from, to schema.Column
		want     []string
		lossy    bool
	}{
		"plain to generated drops and adds": {plain, double, []string{`ALTER TABLE "t" DROP COLUMN "n"`, `ALTER TABLE "t" ADD COLUMN "n" integer GENERATED ALWAYS AS (id * 2) STORED`}, true},
		"generated to plain":                {double, plain, []string{`ALTER TABLE "t" ALTER COLUMN "n" DROP EXPRESSION`}, false},
		"a new expression":                  {double, triple, []string{`ALTER TABLE "t" ALTER COLUMN "n" SET EXPRESSION AS (id * 3)`}, false},
		"parentheses are not a change":      {double, schema.Column{Name: "n", Type: "integer", Generated: "(id * 2)"}, nil, false},
		"type change keeps no USING":        {double, schema.Column{Name: "n", Type: "bigint", Generated: "id * 2"}, []string{`ALTER TABLE "t" ALTER COLUMN "n" SET DATA TYPE bigint`}, false},
	} {
		p := schema.Diff(with(tc.from), with(tc.to), schema.Renames{})
		if got := statements(p); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n%s", name, strings.Join(got, "\n"))
		}
		if (len(p.Destructive()) > 0) != tc.lossy {
			t.Errorf("%s: destructive %v", name, p.Destructive())
		}
	}

	added := schema.Diff(schema.Schema{Tables: []schema.Table{table("t", id)}}, with(schema.Column{Name: "n", Type: "integer", NotNull: true, Generated: "id * 2"}), schema.Renames{})
	if len(added.Warnings) != 0 {
		t.Errorf("a generated NOT NULL column fills itself: %v", added.Warnings)
	}
}

func TestEach(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	var names []string
	for r, err := range pg.Select(db, u).OrderBy(u.ID).Each(ctx) {
		must(t, err)
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"Ada", "Bo", "Cy"}) {
		t.Fatalf("rows in order: %v", names)
	}

	limited, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range 12 {
		for _, err := range pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).Each(limited) {
			must(t, err)
			break
		}
	}
	if n, err := pg.Select(db, u).Count(limited); err != nil || n != 3 {
		t.Fatalf("stopping early gives the connection back: %d %v", n, err)
	}

	for _, err := range pg.Select(db, u).With(u.Posts).Each(ctx) {
		if err == nil || !strings.Contains(err.Error(), "Each cannot load relations") {
			t.Fatalf("relations need All: %v", err)
		}
	}
	for _, err := range pg.Select(db, u).Where(pg.Sql[bool]("1 / (id - id) = 1")).Each(ctx) {
		if err == nil {
			t.Fatal("a failing query reports its error")
		}
	}
}

func TestSkipLockedAndNoWait(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	tx, err := db.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	held, err := pg.Select(tx, u).Where(pg.Eq(u.Name, "Ada")).ForUpdate().All(ctx)
	if err != nil || len(held) != 1 {
		t.Fatalf("lock Ada: %v", err)
	}

	rows, err := pg.Select(db, u).OrderBy(u.ID).ForUpdate().SkipLocked().All(ctx)
	must(t, err)
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"Bo", "Cy"}) {
		t.Fatalf("SKIP LOCKED passes over the locked row: %v", names)
	}

	_, err = pg.Select(db, u).Where(pg.Eq(u.Name, "Ada")).ForUpdate().NoWait().All(ctx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Fatalf("NOWAIT fails at once on a locked row: %v", err)
	}
}

func TestConstraintViolations(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	ctx := context.Background()

	_, err := pg.Insert(db, testdb.Users).Values(testdb.User{Email: "ada@x", Name: "Dup", Tags: []string{}, Settings: map[string]any{}}).Exec(ctx)
	if c, ok := pg.IsUniqueViolation(err); !ok || c != "users_email_key" {
		t.Fatalf("unique: %q %v %v", c, ok, err)
	}
	_, err = pg.Insert(db, testdb.Profiles).Values(testdb.Profile{UserID: 999999}).Exec(ctx)
	if c, ok := pg.IsForeignKeyViolation(err); !ok || c != "profiles_user_id_fkey" {
		t.Fatalf("foreign key: %q %v %v", c, ok, err)
	}
}

func TestReturningOneUpdateDelete(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	got, err := pg.Update(db, u).Set(pg.Set(u.Name, "Ada L.")).Where(pg.Eq(u.ID, s.ada.ID)).ReturningOne(ctx)
	if err != nil || got.Name != "Ada L." || got.ID != s.ada.ID {
		t.Fatalf("update: %+v %v", got, err)
	}
	if _, err = pg.Update(db, u).Set(pg.Set(u.Name, "x")).Where(pg.Eq(u.ID, int64(-1))).ReturningOne(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("no row matched: %v", err)
	}

	pr := testdb.Profiles
	gone, err := pg.Delete(db, pr).Where(pg.Eq(pr.UserID, s.bo.ID)).ReturningOne(ctx)
	if err != nil || gone.Bio != "builder" {
		t.Fatalf("delete: %+v %v", gone, err)
	}
	if _, err = pg.Delete(db, pr).Where(pg.Eq(pr.UserID, s.bo.ID)).ReturningOne(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("already deleted: %v", err)
	}
}

func TestDistinctOn(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	p := testdb.Posts
	ctx := context.Background()

	q := pg.Select(db, p).DistinctOn(p.AuthorID).OrderBy(p.AuthorID, pg.Desc(p.Score))
	rows, err := q.All(ctx)
	must(t, err)
	if !slices.Equal(titles(rows), []string{"a2", "b1"}) {
		t.Fatalf("the best post of each author: %v", titles(rows))
	}
	if n, err := q.Count(ctx); err != nil || n != 2 {
		t.Fatalf("Count counts the groups: %d %v", n, err)
	}
}

func TestCoalesce(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	p := testdb.Posts
	rows, err := pg.SelectAs[struct{ Total float64 }](db, pg.As(pg.Coalesce(pg.Sum(p.Score), 0.0), "total")).From(p).Where(pg.Eq(p.Title, "nope")).All(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Total != 0 {
		t.Fatalf("no rows sum to NULL, coalesce makes it 0: %+v %v", rows, err)
	}
}

func TestConditionalUpsert(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	upsert := func(name string) int64 {
		t.Helper()
		row := testdb.User{Email: "ada@x", Name: name, Tags: []string{}, Settings: map[string]any{}}
		n, err := pg.Insert(db, u).Values(row).OnConflict(u.Email).
			DoUpdateWhere(pg.Eq(u.Name, "Ada"), pg.SetExpr(u.Name, pg.Excluded(u.Name))).Exec(ctx)
		must(t, err)
		return n
	}
	if n := upsert("Ada II"); n != 1 {
		t.Fatalf("the condition holds: %d", n)
	}
	if n := upsert("Ada III"); n != 0 {
		t.Fatalf("the condition no longer holds: %d", n)
	}
	got, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).First(ctx)
	if err != nil || got.Name != "Ada II" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestCopyRoundTrip(t *testing.T) {
	db := pushed(t)
	u := testdb.Users
	ctx := context.Background()

	rows := make([]testdb.User, 500)
	for i := range rows {
		rows[i] = testdb.User{Email: fmt.Sprintf("u%d@x", i), Name: fmt.Sprintf("U%d", i), Tags: []string{"a", "b"}, Settings: map[string]any{"i": i}}
	}
	n, err := pg.Copy(ctx, db, u, rows)
	if err != nil || n != 500 {
		t.Fatalf("copy: %d %v", n, err)
	}
	got, err := pg.Select(db, u).Where(pg.Eq(u.Email, "u7@x")).First(ctx)
	if err != nil || got.ID == 0 || got.Role != testdb.RoleMember || got.CreatedAt.IsZero() || !slices.Equal(got.Tags, []string{"a", "b"}) || got.Settings["i"] != float64(7) {
		t.Fatalf("identity and defaults come from the database: %+v %v", got, err)
	}

	_, err = pg.Copy(ctx, db, u, []testdb.User{{Email: "u7@x", Name: "again", Tags: []string{}, Settings: map[string]any{}}})
	if c, ok := pg.IsUniqueViolation(err); !ok || c != "users_email_key" {
		t.Fatalf("COPY errors reach the same helpers: %q %v %v", c, ok, err)
	}

	teams, err := pg.Copy(ctx, db, testdb.Teams, []testdb.Team{{Name: "t1"}, {Name: "t2"}})
	if err != nil || teams != 2 {
		t.Fatalf("a table with only an identity key and a name: %d %v", teams, err)
	}
}

func TestGeneratedColumn(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	_, err := schema.Push(ctx, db, itemsSchema, false)
	must(t, err)
	live, err := schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, itemsSchema)
	if plan, err := schema.Push(ctx, db, itemsSchema, false); err != nil || len(plan.Statements) != 0 {
		t.Fatalf("pushing again changes nothing: %v %v", statements(plan), err)
	}

	got, err := pg.Insert(db, items).Values(lineItem{Qty: 2, Price: 1.5}).ReturningOne(ctx)
	if err != nil || got.Total != 3 {
		t.Fatalf("the database computes the column: %+v %v", got, err)
	}
	reread := got
	reread.ID = 0
	again, err := pg.Insert(db, items).Values(reread).ReturningOne(ctx)
	if err != nil || again.ID == got.ID || again.Total != 3 {
		t.Fatalf("a row read back, Total included, can be inserted again: %+v %v", again, err)
	}

	next := schema.MustParse(string(itemsSchema.JSON()))
	next.Tables[0].Columns[3].Generated = "qty * price * 2"
	_, err = schema.Push(ctx, db, next, false)
	must(t, err)
	if plan, err := schema.Push(ctx, db, next, false); err != nil || len(plan.Statements) != 0 {
		t.Fatalf("PostgreSQL prints the expression with extra parentheses and casts, which is not a change: %v %v", statements(plan), err)
	}
	row, err := pg.Select(db, items).Where(pg.Eq(pg.NewColumn[int64](items, "id"), got.ID)).First(ctx)
	if err != nil || row.Total != 6 {
		t.Fatalf("a new expression recomputes the rows: %+v %v", row, err)
	}

	plain := schema.MustParse(string(next.JSON()))
	plain.Tables[0].Columns[3].Generated = ""
	_, err = schema.Push(ctx, db, plain, false)
	must(t, err)
	live, err = schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, plain)

	if _, err = schema.Push(ctx, db, itemsSchema, false); !errors.Is(err, schema.ErrDataLoss) {
		t.Fatalf("making a plain column generated replaces its data: %v", err)
	}
	_, err = schema.Push(ctx, db, itemsSchema, true)
	must(t, err)
	live, err = schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, itemsSchema)
}
