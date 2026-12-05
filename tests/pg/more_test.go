package pg_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/pg/schema"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

type doc struct {
	ID      int64 `db:"id,pk,identity"`
	Slug    string
	Body    string
	Deleted bool
}

var docs = pg.NewTable[doc]("docs")

var docsSchema = schema.Schema{Enums: []schema.Enum{}, Tables: []schema.Table{{
	Name: "docs",
	Columns: []schema.Column{
		{Name: "id", Type: "bigint", NotNull: true, Identity: true},
		{Name: "slug", Type: "text", NotNull: true},
		{Name: "body", Type: "text", NotNull: true},
		{Name: "deleted", Type: "boolean", NotNull: true},
	},
	PrimaryKey: []string{"id"},
	Indexes:    []schema.Index{{Name: "docs_live_slug", Columns: []string{"slug"}, Unique: true, Where: "NOT deleted"}},
}}}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func newUser(email, name string) testdb.User {
	return testdb.User{Email: email, Name: name, Tags: []string{}, Settings: map[string]any{}}
}

func TestLockOfSQL(t *testing.T) {
	u, tm := testdb.Users, testdb.Teams
	sql, _ := pg.Select(nil, u).LeftJoin(tm, pg.EqCol(u.TeamID, tm.ID)).ForUpdate(u).SQL()
	if !strings.HasSuffix(sql, ` FOR UPDATE OF "users"`) {
		t.Errorf("got %s", sql)
	}
	sql, _ = pg.Select(nil, u).ForNoKeyUpdate(u, tm).SkipLocked().SQL()
	if !strings.HasSuffix(sql, ` FOR NO KEY UPDATE OF "users", "teams" SKIP LOCKED`) {
		t.Errorf("got %s", sql)
	}
	sql, _ = pg.Select(nil, u).ForKeyShare().NoWait().SQL()
	if !strings.HasSuffix(sql, ` FOR KEY SHARE NOWAIT`) {
		t.Errorf("got %s", sql)
	}
	sql, _ = pg.Select(nil, u).ForUpdate(u).ForShare().SQL()
	if !strings.HasSuffix(sql, ` FOR SHARE`) {
		t.Errorf("the last lock wins, and drops the OF list: %s", sql)
	}
}

func TestOnConflictTargetsSQL(t *testing.T) {
	u := testdb.Users
	row := testdb.User{Email: "a@x", Name: "A"}
	base, _ := pg.Insert(nil, u).Values(row).SQL()
	sql, _ := pg.Insert(nil, u).Values(row).OnConflict(u.Email).Where(pg.Sql[bool]("NOT archived")).DoNothing().SQL()
	if want := base + ` ON CONFLICT ("email") WHERE NOT archived DO NOTHING`; sql != want {
		t.Errorf("got  %s\nwant %s", sql, want)
	}
	sql, _ = pg.Insert(nil, u).Values(row).OnConflictConstraint("users_email_key").DoNothing().SQL()
	if want := base + ` ON CONFLICT ON CONSTRAINT "users_email_key" DO NOTHING`; sql != want {
		t.Errorf("got  %s\nwant %s", sql, want)
	}
}

func TestInUsesOneParameterSQL(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Select(nil, u).Where(pg.In(u.ID, 1, 2, 3)).Where(pg.NotIn(u.Name, "x")).SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users" WHERE (("users"."id" = ANY($1)) AND ("users"."name" <> ALL($2)))`,
		[]int64{1, 2, 3}, []string{"x"})
}

func TestUpdateFromDeleteUsingSQL(t *testing.T) {
	u, p := testdb.Users, testdb.Posts
	sql, args := pg.Update(nil, u).Set(pg.SetExpr(u.Name, pg.Sql[string]("?", p.Title))).From(p).Where(pg.EqCol(p.AuthorID, u.ID)).SQL()
	wantSQL(t, sql, args, `UPDATE "users" SET "name" = "posts"."title" FROM "posts" WHERE ("posts"."author_id" = "users"."id")`)

	sql, args = pg.Delete(nil, p).Using(u).Where(pg.And(pg.EqCol(p.AuthorID, u.ID), pg.Eq(u.Name, "Bo"))).SQL()
	wantSQL(t, sql, args, `DELETE FROM "posts" USING "users" WHERE (("posts"."author_id" = "users"."id") AND ("users"."name" = $1))`, "Bo")
}

func TestInsertSelectSQL(t *testing.T) {
	u, tg := testdb.Users, testdb.Tags
	src := pg.SelectAs[struct{ Label string }](nil, u.Name).From(u).Where(pg.Like(u.Email, "%@x"))
	sql, args := pg.Insert(nil, tg).FromSelect(src, tg.Label).SQL()
	wantSQL(t, sql, args, `INSERT INTO "tags" ("label") SELECT "users"."name" AS "name" FROM "users" WHERE ("users"."email" LIKE $1)`, "%@x")

	sql, _ = pg.Insert(nil, tg).FromSelect(src, tg.Label).OnConflict(tg.Label).DoNothing().SQL()
	if !strings.HasSuffix(sql, ` ON CONFLICT ("label") DO NOTHING`) {
		t.Errorf("got %s", sql)
	}
	_, err := pg.Insert(nil, tg).FromSelect(src).Exec(context.Background())
	if err == nil || !strings.Contains(err.Error(), "needs the columns") {
		t.Errorf("columns are required: %v", err)
	}
	_, err = pg.Insert(nil, tg).Values(testdb.Tag{Label: "x"}).FromSelect(src, tg.Label).Exec(context.Background())
	if err == nil || !strings.Contains(err.Error(), "both Values and FromSelect") {
		t.Errorf("Values and FromSelect exclude each other: %v", err)
	}
}

func TestRowAndDistinctFromSQL(t *testing.T) {
	u := testdb.Users
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	sql, args := pg.Select(nil, u).Where(pg.RowGt(pg.Row(u.CreatedAt, u.ID), at, int64(5))).SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users" WHERE (("users"."created_at", "users"."id") > ($1, $2))`, at, int64(5))

	sql, args = pg.Select(nil, u).Where(pg.IsDistinctFrom(u.TeamID, int64(3))).Where(pg.IsNotDistinctFromCol(u.Name, u.Email)).SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users" WHERE (("users"."team_id" IS DISTINCT FROM $1) AND ("users"."name" IS NOT DISTINCT FROM "users"."email"))`, int64(3))

	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "needs 1 values, got 2") {
			t.Fatal(r)
		}
	}()
	pg.RowGt(pg.Row(u.ID), 1, 2)
}

func TestWindowSQL(t *testing.T) {
	p := testdb.Posts
	type row struct {
		N     int64
		Prev  *float64
		Total *float64
	}
	w := pg.PartitionBy(p.AuthorID).OrderBy(pg.Desc(p.Score))
	sql, args := pg.SelectAs[row](nil,
		pg.As(pg.Over(pg.RowNumber(), w), "n"),
		pg.As(pg.Over(pg.Lag(p.Score, 1), w), "prev"),
		pg.As(pg.Over(pg.Sum(p.Score), pg.PartitionBy()), "total")).From(p).SQL()
	over := `OVER (PARTITION BY "posts"."author_id" ORDER BY "posts"."score" DESC)`
	wantSQL(t, sql, args, `SELECT row_number() `+over+` AS "n", lag("posts"."score", 1) `+over+` AS "prev", sum("posts"."score") OVER () AS "total" FROM "posts"`)
}

func TestLateralSQL(t *testing.T) {
	u, p := testdb.Users, testdb.Posts
	type row struct {
		User testdb.User
		Post *testdb.Post
	}
	top := pg.Lateral[testdb.Post]("top", pg.Select(nil, p).Where(pg.EqCol(p.AuthorID, u.ID)).OrderBy(pg.Desc(p.Score)).Limit(1))
	sql, _ := pg.SelectAs[row](nil, u, top).From(u).LeftJoin(top, pg.Sql[bool]("true")).SQL()
	for _, want := range []string{
		` FROM "users" LEFT JOIN LATERAL (SELECT "posts"."id"`,
		` WHERE ("posts"."author_id" = "users"."id") ORDER BY "posts"."score" DESC LIMIT 1) AS "top" ON true`,
		`"top"."title"`,
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("no %q in\n%s", want, sql)
		}
	}
}

func TestLikeHelpersSQL(t *testing.T) {
	u := testdb.Users
	if got := pg.EscapeLike(`50%_\`); got != `50\%\_\\` {
		t.Errorf("escaped: %s", got)
	}
	sql, args := pg.Select(nil, u).Where(pg.Contains(u.Name, "a_b")).Where(pg.IStartsWith(u.Name, "x%")).Where(pg.EndsWith(u.Name, "!")).SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users" WHERE (("users"."name" LIKE $1) AND ("users"."name" ILIKE $2) AND ("users"."name" LIKE $3))`,
		`%a\_b%`, `x\%%`, `%!`)
}

func TestOpsNeedTheRightHandle(t *testing.T) {
	ctx := context.Background()
	if err := pg.AdvisoryLock(ctx, nil, 1); err == nil || !strings.Contains(err.Error(), "pgx.Tx") {
		t.Errorf("a lock outside a transaction is refused: %v", err)
	}
	if _, err := pg.TryAdvisoryLock(ctx, nil, 1); err == nil {
		t.Error("try-lock outside a transaction is refused")
	}
	if pg.AdvisoryKey("a") == pg.AdvisoryKey("b") || pg.AdvisoryKey("a") != pg.AdvisoryKey("a") {
		t.Error("keys are stable and differ by name")
	}
	_, err := pg.ExplainAnalyze(ctx, nil, pg.Delete(nil, testdb.Users).Where(pg.Eq(testdb.Users.ID, int64(1))))
	if err == nil || !strings.Contains(err.Error(), "runs the statement") {
		t.Errorf("ExplainAnalyze would run the delete: %v", err)
	}
}

func TestLoadNoTxMigrations(t *testing.T) {
	ms, err := pg.LoadMigrations(fstest.MapFS{
		"1_t.up.sql":     {Data: []byte("CREATE TABLE t (a int)")},
		"1_t.down.sql":   {Data: []byte("DROP TABLE t")},
		"2_idx.up.sql":   {Data: []byte("\n  -- weave:notx\r\nCREATE INDEX CONCURRENTLY t_a_idx ON t (a)")},
		"2_idx.down.sql": {Data: []byte("DROP INDEX t_a_idx")},
	})
	must(t, err)
	if ms[0].NoTx || ms[0].DownNoTx || !ms[1].NoTx || ms[1].DownNoTx {
		t.Fatalf("the marker is read per file: %+v", ms)
	}
}

func TestLockOfOuterJoin(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	u, tm := testdb.Users, testdb.Teams
	ctx := context.Background()
	_, err := pg.Select(db, u).LeftJoin(tm, pg.EqCol(u.TeamID, tm.ID)).ForUpdate().All(ctx)
	if pgCode(err) != "0A000" {
		t.Fatalf("a bare FOR UPDATE cannot lock the nullable side: %v", err)
	}
	rows, err := pg.Select(db, u).LeftJoin(tm, pg.EqCol(u.TeamID, tm.ID)).ForUpdate(u).All(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("FOR UPDATE OF users: %d %v", len(rows), err)
	}
}

func TestInList(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u, p := testdb.Users, testdb.Posts
	ctx := context.Background()

	ids := make([]int64, 70000)
	for i := range ids {
		ids[i] = int64(100000 + i)
	}
	ids[0] = s.ada.ID
	rows, err := pg.Select(db, u).Where(pg.In(u.ID, ids...)).All(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != s.ada.ID {
		t.Fatalf("70000 values are one parameter: %d %v", len(rows), err)
	}
	if n, err := pg.Select(db, u).Where(pg.NotIn(u.ID, ids...)).Count(ctx); err != nil || n != 2 {
		t.Fatalf("NotIn: %d %v", n, err)
	}
	if n, err := pg.Select(db, u).Where(pg.In(u.Role, testdb.RoleMember, testdb.RoleAdmin)).Count(ctx); err != nil || n != 3 {
		t.Fatalf("enum values: %d %v", n, err)
	}
	if n, err := pg.Select(db, u).Where(pg.NotIn(u.Role, testdb.RoleAdmin)).Count(ctx); err != nil || n != 3 {
		t.Fatalf("NotIn on an enum: %d %v", n, err)
	}
	posts, err := pg.Select(db, p).Where(pg.In(p.ID, s.posts[0].ID, s.posts[3].ID)).All(ctx)
	if err != nil || len(posts) != 2 {
		t.Fatalf("uuid values: %d %v", len(posts), err)
	}
}

func TestUpdateFromDeleteUsing(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u, p := testdb.Users, testdb.Posts
	ctx := context.Background()

	n, err := pg.Update(db, u).Set(pg.SetExpr(u.Name, pg.Sql[string]("?", p.Title))).From(p).
		Where(pg.And(pg.EqCol(p.AuthorID, u.ID), pg.Eq(p.Title, "a2"))).Exec(ctx)
	if err != nil || n != 1 {
		t.Fatalf("update from: %d %v", n, err)
	}
	got, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).First(ctx)
	if err != nil || got.Name != "a2" {
		t.Fatalf("%+v %v", got, err)
	}

	n, err = pg.Delete(db, p).Using(u).Where(pg.And(pg.EqCol(p.AuthorID, u.ID), pg.Eq(u.Name, "Bo"))).Exec(ctx)
	if err != nil || n != 1 {
		t.Fatalf("delete using: %d %v", n, err)
	}
	if left, _ := pg.Select(db, p).Count(ctx); left != 3 {
		t.Fatalf("only Bo's post is gone: %d", left)
	}
}

func TestInsertSelect(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	u, tg := testdb.Users, testdb.Tags
	ctx := context.Background()

	src := pg.SelectAs[struct{ Label string }](db, u.Name).From(u)
	n, err := pg.Insert(db, tg).FromSelect(src, tg.Label).Exec(ctx)
	if err != nil || n != 3 {
		t.Fatalf("insert select: %d %v", n, err)
	}
	n, err = pg.Insert(db, tg).FromSelect(src, tg.Label).OnConflict(tg.Label).DoNothing().Exec(ctx)
	if err != nil || n != 0 {
		t.Fatalf("the same rows again conflict: %d %v", n, err)
	}
	rows, err := pg.Insert(db, tg).FromSelect(pg.SelectAs[struct{ Label string }](db, pg.As(pg.Sql[string]("'extra'"), "label")).From(u).Limit(1), tg.Label).Returning(ctx)
	if err != nil || len(rows) != 1 || rows[0].Label != "extra" || rows[0].ID == 0 {
		t.Fatalf("Returning works too: %+v %v", rows, err)
	}
}

func TestKeysetPagination(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	page := func(after *testdb.User) []testdb.User {
		t.Helper()
		q := pg.Select(db, u).OrderBy(u.CreatedAt, u.ID).Limit(2)
		if after != nil {
			q.Where(pg.RowGt(pg.Row(u.CreatedAt, u.ID), after.CreatedAt, after.ID))
		}
		rows, err := q.All(ctx)
		must(t, err)
		return rows
	}
	first := page(nil)
	if len(first) != 2 || first[0].CreatedAt != first[1].CreatedAt {
		t.Fatalf("the seeded users share one created_at: %+v", first)
	}
	if rest := page(&first[1]); len(rest) != 1 || rest[0].Name != "Cy" {
		t.Fatalf("the row comparison continues inside a tie: %+v", rest)
	}
	if naive, _ := pg.Select(db, u).Where(pg.Gt(u.CreatedAt, first[1].CreatedAt)).Count(ctx); naive != 0 {
		t.Fatalf("a comparison on the timestamp alone would skip Cy: %d", naive)
	}
}

func TestDistinctFrom(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u := testdb.Users
	ctx := context.Background()
	rows, err := pg.Select(db, u).Where(pg.IsDistinctFrom(u.TeamID, s.core.ID)).All(ctx)
	if err != nil || len(rows) != 1 || rows[0].Name != "Cy" {
		t.Fatalf("NULL is distinct from the team: %+v %v", rows, err)
	}
	if n, _ := pg.Select(db, u).Where(pg.Ne(u.TeamID, s.core.ID)).Count(ctx); n != 0 {
		t.Fatalf("<> skips the NULL row: %d", n)
	}
	if n, _ := pg.Select(db, u).Where(pg.IsNotDistinctFromCol(u.TeamID, u.TeamID)).Count(ctx); n != 3 {
		t.Fatalf("a NULL is not distinct from itself: %d", n)
	}
}

func TestWindowFunctions(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	p := testdb.Posts
	type row struct {
		Title string
		N     int64
		Prev  *float64
		Total *float64
	}
	w := pg.PartitionBy(p.AuthorID).OrderBy(pg.Desc(p.Score))
	rows, err := pg.SelectAs[row](db, p.Title,
		pg.As(pg.Over(pg.RowNumber(), w), "n"),
		pg.As(pg.Over(pg.Lag(p.Score, 1), w), "prev"),
		pg.As(pg.Over(pg.Sum(p.Score), pg.PartitionBy(p.AuthorID)), "total")).
		From(p).OrderBy(p.AuthorID, pg.Desc(p.Score)).All(context.Background())
	must(t, err)
	var got []string
	for _, r := range rows {
		prev := "-"
		if r.Prev != nil {
			prev = fmt.Sprint(*r.Prev)
		}
		got = append(got, fmt.Sprintf("%s %d %s %v", r.Title, r.N, prev, *r.Total))
	}
	if want := []string{"a2 1 - 17", "a3 2 9 17", "a1 3 5 17", "b1 1 - 1"}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestLateralJoin(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	u, p := testdb.Users, testdb.Posts
	type row struct {
		User testdb.User
		Post *testdb.Post
	}
	top := pg.Lateral[testdb.Post]("top", pg.Select(db, p).Where(pg.EqCol(p.AuthorID, u.ID)).OrderBy(pg.Desc(p.Score)).Limit(1))
	rows, err := pg.SelectAs[row](db, u, top).From(u).LeftJoin(top, pg.Sql[bool]("true")).OrderBy(u.ID).All(context.Background())
	must(t, err)
	if len(rows) != 3 || rows[0].Post == nil || rows[0].Post.Title != "a2" || rows[1].Post == nil || rows[1].Post.Title != "b1" || rows[2].Post != nil {
		t.Fatalf("the best post of each user, none for Cy: %+v", rows)
	}
}

func TestOnConflictTargets(t *testing.T) {
	db := pushed(t)
	seed(t, db)
	both := testdb.Schema
	both.Tables = append(slices.Clone(both.Tables), docsSchema.Tables...)
	_, err := schema.Push(context.Background(), db, both, false)
	must(t, err)
	ctx := context.Background()
	slug, body := pg.NewColumn[string](docs, "slug"), pg.NewColumn[string](docs, "body")

	_, err = pg.Insert(db, docs).Values(doc{Slug: "a", Body: "v1"}).Exec(ctx)
	must(t, err)
	upsert := func(q *pg.Conflict[doc]) (int64, error) {
		return q.DoUpdate(pg.SetExpr(body, pg.Excluded(body))).Exec(ctx)
	}
	row := func() *pg.InsertQuery[doc] { return pg.Insert(db, docs).Values(doc{Slug: "a", Body: "v2"}) }

	if _, err := upsert(row().OnConflict(slug)); pgCode(err) != "42P10" {
		t.Fatalf("a partial unique index is not matched without its predicate: %v", err)
	}
	n, err := upsert(row().OnConflict(slug).Where(pg.Sql[bool]("NOT deleted")))
	if err != nil || n != 1 {
		t.Fatalf("with the predicate: %d %v", n, err)
	}
	got, err := pg.Select(db, docs).Where(pg.Eq(slug, "a")).First(ctx)
	if err != nil || got.Body != "v2" {
		t.Fatalf("%+v %v", got, err)
	}

	u := testdb.Users
	n, err = pg.Insert(db, u).Values(newUser("ada@x", "Dup")).OnConflictConstraint("users_email_key").DoNothing().Exec(ctx)
	if err != nil || n != 0 {
		t.Fatalf("by constraint name: %d %v", n, err)
	}
}

func TestAdvisoryLocks(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	key := pg.AdvisoryKey("nightly-report")

	a, err := db.Begin(ctx)
	must(t, err)
	defer a.Rollback(ctx)
	b, err := db.Begin(ctx)
	must(t, err)
	defer b.Rollback(ctx)

	must(t, pg.AdvisoryLock(ctx, a, key))
	if got, err := pg.TryAdvisoryLock(ctx, b, key); err != nil || got {
		t.Fatalf("the lock is held by the other transaction: %v %v", got, err)
	}
	must(t, a.Rollback(ctx))
	if got, err := pg.TryAdvisoryLock(ctx, b, key); err != nil || !got {
		t.Fatalf("ending the transaction releases it: %v %v", got, err)
	}
	if err := pg.AdvisoryLock(ctx, db, key); err == nil {
		t.Fatal("a pool would release the lock at once, so it is refused")
	}
}

func TestRetry(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	attempts := 0
	err := pg.Retry(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		attempts++
		if _, err := pg.Select(tx, u).Where(pg.Eq(u.ID, s.ada.ID)).First(ctx); err != nil {
			return err
		}
		if attempts == 1 {
			if _, err := pg.Update(db, u).Set(pg.Set(u.Name, "Ada B")).Where(pg.Eq(u.ID, s.ada.ID)).Exec(ctx); err != nil {
				return err
			}
		}
		_, err := pg.Update(tx, u).Set(pg.Set(u.Name, fmt.Sprintf("Ada %d", attempts))).Where(pg.Eq(u.ID, s.ada.ID)).Exec(ctx)
		return err
	})
	if err != nil || attempts != 2 {
		t.Fatalf("the serialization failure is retried once: %d attempts, %v", attempts, err)
	}
	if got, _ := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).First(ctx); got.Name != "Ada 2" {
		t.Fatalf("the second attempt committed: %q", got.Name)
	}

	boom := errors.New("boom")
	attempts = 0
	if err := pg.Retry(ctx, db, pgx.TxOptions{}, func(pgx.Tx) error { attempts++; return boom }); err != boom || attempts != 1 {
		t.Fatalf("other errors are returned at once: %d %v", attempts, err)
	}
}

func TestExplain(t *testing.T) {
	db := pushed(t)
	s := seed(t, db)
	u := testdb.Users
	ctx := context.Background()

	q := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID))
	plan, err := pg.Explain(ctx, db, q)
	if err != nil || !strings.Contains(plan, "users") {
		t.Fatalf("%q %v", plan, err)
	}
	plan, err = pg.ExplainAnalyze(ctx, db, q)
	if err != nil || !strings.Contains(plan, "Execution Time") {
		t.Fatalf("%q %v", plan, err)
	}

	upd := pg.Update(db, u).Set(pg.Set(u.Name, "zzz")).Where(pg.Eq(u.ID, s.ada.ID))
	if _, err := pg.ExplainAnalyze(ctx, db, upd); err == nil {
		t.Fatal("a write outside a transaction is refused")
	}
	tx, err := db.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	plan, err = pg.ExplainAnalyze(ctx, tx, pg.Update(tx, u).Set(pg.Set(u.Name, "zzz")).Where(pg.Eq(u.ID, s.ada.ID)))
	if err != nil || !strings.Contains(plan, "Update on users") {
		t.Fatalf("%q %v", plan, err)
	}
	must(t, tx.Rollback(ctx))
	if got, _ := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).First(ctx); got.Name != "Ada" {
		t.Fatalf("the rolled back write left no trace: %q", got.Name)
	}
}

func TestNoTxMigration(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	ms, err := pg.LoadMigrations(fstest.MapFS{
		"1_t.up.sql":     {Data: []byte("CREATE TABLE t (a int)")},
		"1_t.down.sql":   {Data: []byte("DROP TABLE t")},
		"2_idx.up.sql":   {Data: []byte("-- weave:notx\nCREATE INDEX CONCURRENTLY t_a_idx ON t (a)")},
		"2_idx.down.sql": {Data: []byte("-- weave:notx\nDROP INDEX CONCURRENTLY t_a_idx")},
	})
	must(t, err)
	indexes := func() int {
		var n int
		must(t, db.QueryRow(ctx, "SELECT count(*) FROM pg_indexes WHERE indexname = 't_a_idx' AND schemaname = current_schema()").Scan(&n))
		return n
	}

	must(t, pg.Migrate(ctx, db, ms))
	if indexes() != 1 {
		t.Fatal("CREATE INDEX CONCURRENTLY ran")
	}
	if applied, _ := pg.Applied(ctx, db); !slices.Equal(applied, []int64{1, 2}) {
		t.Fatalf("both are recorded: %v", applied)
	}
	must(t, pg.Rollback(ctx, db, ms, 1))
	if indexes() != 0 {
		t.Fatal("DROP INDEX CONCURRENTLY ran")
	}
	if applied, _ := pg.Applied(ctx, db); !slices.Equal(applied, []int64{1}) {
		t.Fatalf("the rollback is recorded: %v", applied)
	}

	other := connect(t)
	c, err := other.Acquire(ctx)
	must(t, err)
	defer c.Release()
	must(t, pg.Migrate(ctx, c.Conn(), ms))
	must(t, pg.Rollback(ctx, c.Conn(), ms, 1))

	tx, err := other.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx)
	if err := pg.Migrate(ctx, tx, ms); err == nil || !strings.Contains(err.Error(), "not a transaction") {
		t.Fatalf("inside a transaction there is no way to leave it: %v", err)
	}
}

func TestLikeHelpers(t *testing.T) {
	db := pushed(t)
	u := testdb.Users
	ctx := context.Background()
	_, err := pg.Insert(db, u).Values(newUser("1@x", "50%"), newUser("2@x", "a_b"), newUser("3@x", "axb")).Exec(ctx)
	must(t, err)

	count := func(c pg.Cond) int64 {
		t.Helper()
		n, err := pg.Select(db, u).Where(c).Count(ctx)
		must(t, err)
		return n
	}
	if n := count(pg.Like(u.Name, "a_b")); n != 2 {
		t.Fatalf("a bare pattern treats _ as a wildcard: %d", n)
	}
	if n := count(pg.Contains(u.Name, "a_b")); n != 1 {
		t.Fatalf("Contains matches the text: %d", n)
	}
	if n := count(pg.EndsWith(u.Name, "%")); n != 1 {
		t.Fatalf("EndsWith: %d", n)
	}
	if n := count(pg.IStartsWith(u.Name, "A_")); n != 1 {
		t.Fatalf("IStartsWith ignores case: %d", n)
	}
}
