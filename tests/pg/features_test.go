package pg_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/pg/schema"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

func TestChecksAndExpressionIndexesAreEnforced(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	u := testdb.Users
	_, err := pg.Insert(db, u).Values(testdb.User{Email: "x@x", Name: "", Tags: []string{}, Settings: map[string]any{}}).Exec(ctx)
	if err == nil || !strings.Contains(err.Error(), "users_name_not_empty") {
		t.Fatalf("the check is enforced: %v", err)
	}
	_, err = pg.Insert(db, u).Values(testdb.User{Email: "Mixed@X", Name: "M", Tags: []string{}, Settings: map[string]any{}}).Exec(ctx)
	must(t, err)
	_, err = pg.Insert(db, u).Values(testdb.User{Email: "mixed@x", Name: "N", Tags: []string{}, Settings: map[string]any{}}).Exec(ctx)
	if err == nil || !strings.Contains(err.Error(), "users_lower_email") {
		t.Fatalf("the expression unique index is enforced: %v", err)
	}
}

func TestCompositeForeignKey(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	s := seed(t, db)
	_, err := pg.Insert(db, testdb.Reviews).Values(testdb.Review{PostID: s.posts[0].ID, TagID: s.tags[0].ID, Stars: 5}).Exec(ctx)
	must(t, err)
	// post a3 has no tags, so no post_tags row matches the pair.
	_, err = pg.Insert(db, testdb.Reviews).Values(testdb.Review{PostID: s.posts[2].ID, TagID: s.tags[0].ID, Stars: 1}).Exec(ctx)
	if err == nil || !strings.Contains(err.Error(), "reviews_post_tag_fkey") {
		t.Fatalf("the composite key must exist: %v", err)
	}
	pt := testdb.PostTags
	_, err = pg.Delete(db, pt).Where(pg.And(pg.Eq(pt.PostID, s.posts[0].ID), pg.Eq(pt.TagID, s.tags[0].ID))).Exec(ctx)
	must(t, err)
	if n, _ := pg.Select(db, testdb.Reviews).Count(ctx); n != 0 {
		t.Fatalf("ON DELETE CASCADE through the composite key: %d reviews remain", n)
	}
}

func TestEnumArraysAndNullableKeys(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	s := seed(t, db)
	u := testdb.Users
	roles := []testdb.Role{testdb.RoleAdmin, testdb.RoleMember}
	_, err := pg.Update(db, u).Set(pg.Set(u.Roles, roles)).Where(pg.Eq(u.ID, s.ada.ID)).Exec(ctx)
	must(t, err)
	got, err := pg.Select(db, u).Where(pg.ArrayContains(u.Roles, []testdb.Role{testdb.RoleAdmin})).First(ctx)
	if err != nil || got.Roles == nil || !slices.Equal(*got.Roles, roles) {
		t.Fatalf("enum arrays round trip: %+v %v", got.Roles, err)
	}

	_, err = pg.Insert(db, testdb.Badges).Values(testdb.Badge{UserID: pgtype.Int8{Int64: s.ada.ID, Valid: true}, Label: "pioneer"}).Exec(ctx)
	must(t, err)
	badges, err := pg.Select(db, testdb.Badges).With(testdb.Badges.User).All(ctx)
	if err != nil || len(badges) != 1 || badges[0].User == nil || badges[0].User.Name != "Ada" {
		t.Fatalf("belongs to through a pgtype.Int8 key: %+v %v", badges, err)
	}
	owner, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).With(u.Badges).First(ctx)
	if err != nil || len(owner.Badges) != 1 || owner.Badges[0].Label != "pioneer" {
		t.Fatalf("has many into a pgtype.Int8 key: %+v %v", owner.Badges, err)
	}
}

func TestRelationColumns(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	s := seed(t, db)
	u, p := testdb.Users, testdb.Posts
	users, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).
		With(u.Posts.Columns(p.Title).OrderBy(pg.Desc(p.Score)).Limit(2)).All(ctx)
	must(t, err)
	posts := users[0].Posts
	if !slices.Equal(titles(posts), []string{"a2", "a3"}) || posts[0].ID == ([16]byte{}) || posts[0].Score != 0 {
		t.Fatalf("only the named column, plus the key, is read: %+v", posts)
	}
	missing := pg.NewColumn[int64](p, "nope")
	if _, err := pg.Select(db, u).With(u.Posts.Columns(missing)).All(ctx); err == nil || !strings.Contains(err.Error(), "has no column") {
		t.Fatalf("a column that is not in Post is refused: %v", err)
	}
}

func TestCTE(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	seed(t, db)
	p := testdb.Posts
	pub := pg.CTE[testdb.Post]("published_posts", pg.Select(db, p).Where(pg.Eq(p.Published, true)))
	score := pg.NewColumn[float64](pub, "score")
	got, err := pg.Select(db, pub).OrderBy(pg.Asc(score)).All(ctx)
	if err != nil || !slices.Equal(titles(got), []string{"b1", "a1", "a2"}) {
		t.Fatalf("a CTE is read as a table: %v %v", titles(got), err)
	}
	n, err := pg.Select(db, pub).Where(pg.Gt(score, 2.0)).Count(ctx)
	if err != nil || n != 2 {
		t.Fatalf("Count over a CTE: %d %v", n, err)
	}
	sql, _ := pg.Select(db, pub).SQL()
	if !strings.HasPrefix(sql, `WITH "published_posts" AS (SELECT `) {
		t.Fatalf("the WITH clause comes first: %s", sql)
	}
}

func TestSetOperations(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	seed(t, db)
	u := testdb.Users
	all := pg.Select(db, u)
	ada := pg.Select(db, u).Where(pg.Eq(u.Name, "Ada"))
	bo := pg.Select(db, u).Where(pg.Eq(u.Name, "Bo"))

	both, err := pg.SetOf[testdb.User](db, ada).Union(bo).OrderBy(pg.Out("name")).All(ctx)
	if err != nil || len(both) != 2 || both[0].Name != "Ada" || both[1].Name != "Bo" {
		t.Fatalf("UNION: %+v %v", both, err)
	}
	rest, err := pg.SetOf[testdb.User](db, all).Except(ada).OrderBy(pg.Out("name")).All(ctx)
	if err != nil || len(rest) != 2 || rest[0].Name != "Bo" {
		t.Fatalf("EXCEPT: %+v %v", rest, err)
	}
	first, err := pg.SetOf[testdb.User](db, all).UnionAll(all).OrderBy(pg.Out("name")).Limit(1).First(ctx)
	if err != nil || first.Name != "Ada" {
		t.Fatalf("UNION ALL with Limit: %+v %v", first, err)
	}
}

func TestBatch(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	s := seed(t, db)
	u := testdb.Users
	n, err := pg.Batch(
		pg.Update(db, u).Set(pg.Set(u.Name, "Ada L.")).Where(pg.Eq(u.ID, s.ada.ID)),
		pg.Delete(db, testdb.Profiles).Where(pg.Eq(testdb.Profiles.UserID, s.bo.ID)),
	).Exec(ctx, db)
	must(t, err)
	if len(n) != 2 || n[0] != 1 || n[1] != 1 {
		t.Fatalf("rows affected per statement: %v", n)
	}

	_, err = pg.Batch(
		pg.Update(db, u).Set(pg.Set(u.Name, "Changed")).Where(pg.Eq(u.ID, s.ada.ID)),
		pg.Insert(db, u).Values(testdb.User{Email: "ada@x", Name: "dup", Tags: []string{}, Settings: map[string]any{}}),
	).Exec(ctx, db)
	if err == nil || !strings.Contains(err.Error(), "batch statement 1") {
		t.Fatalf("a failing statement names its index: %v", err)
	}
	got, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).First(ctx)
	if err != nil || got.Name != "Ada L." {
		t.Fatalf("the batch rolled back as a whole: %+v %v", got, err)
	}
}

func TestUnmanagedObjectsAreKept(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `CREATE VIEW named_users AS SELECT id, name FROM users`)
	must(t, err)
	live, err := schema.Introspect(ctx, db)
	must(t, err)
	if !slices.ContainsFunc(live.Unmanaged, func(s string) bool { return strings.HasPrefix(s, "view ") && strings.HasSuffix(s, ".named_users") }) {
		t.Fatalf("the view is reported as unmanaged: %v", live.Unmanaged)
	}
	plan, err := schema.Push(ctx, db, testdb.Schema, false)
	must(t, err)
	if len(plan.Statements) != 0 {
		t.Fatalf("push leaves the view alone: %s", plan.SQL())
	}
	var n int
	must(t, db.QueryRow(ctx, `SELECT count(*) FROM named_users`).Scan(&n))
}

func TestPushRemovesChecksAndIndexes(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	next := schema.MustParse(string(testdb.Schema.JSON()))
	users := next.Table("", "users")
	users.Checks = nil
	users.Indexes = slices.DeleteFunc(users.Indexes, func(ix schema.Index) bool { return ix.Name == "users_lower_email" })
	_, err := schema.Push(ctx, db, next, false)
	must(t, err)
	live, err := schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, next)
}

func TestViewSQL(t *testing.T) {
	u := testdb.Users
	sql, err := pg.ViewSQL("named", pg.Select(nil, u).Where(pg.Sql[bool]("true")))
	if err != nil || !strings.HasPrefix(sql, `CREATE VIEW "named" AS SELECT "users"."id"`) {
		t.Fatalf("view text: %q %v", sql, err)
	}
	if _, err := pg.ViewSQL("named", pg.Select(nil, u).Where(pg.Eq(u.Name, "Ada"))); err == nil {
		t.Fatal("a view with parameters is refused")
	}
}

func TestIndexOrderingRoundTrip(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `CREATE TABLE probe (id bigint PRIMARY KEY, price int, score int);
		CREATE INDEX probe_price_idx ON probe (price DESC);
		CREATE INDEX probe_score_idx ON probe (score NULLS FIRST);
		CREATE INDEX probe_both_idx ON probe (price DESC NULLS LAST)`)
	must(t, err)
	live, err := schema.Introspect(ctx, db)
	must(t, err)
	tb := live.Table("", "probe")
	want := schema.Schema{Version: schema.Version, Tables: []schema.Table{{
		Name:       "probe",
		Columns:    tb.Columns,
		PrimaryKey: []string{"id"},
		Indexes: []schema.Index{
			{Name: "probe_price_idx", Columns: []string{"price DESC"}},
			{Name: "probe_score_idx", Columns: []string{"score NULLS FIRST"}},
			{Name: "probe_both_idx", Columns: []string{"price DESC NULLS LAST"}},
		},
	}}}
	plan, err := schema.Push(ctx, db, want, false)
	must(t, err)
	if len(plan.Statements) != 0 {
		t.Fatalf("index ordering is read back as written, so push changes nothing: %v", statements(plan))
	}
}

type Category struct {
	ID       int64  `db:"id,pk"`
	ParentID *int64 `db:"parent_id"`
	Name     string
}

func TestRecursiveCTE(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `CREATE TABLE categories (id bigint PRIMARY KEY, parent_id bigint, name text NOT NULL);
		INSERT INTO categories VALUES (1, NULL, 'root'), (2, 1, 'a'), (3, 2, 'a1'), (4, 1, 'b'), (5, NULL, 'other'),
			(6, 7, 'loop-x'), (7, 6, 'loop-y')`)
	must(t, err)
	cats := pg.NewTable[Category]("categories")
	parent := pg.NewColumn[int64](cats, "parent_id")
	step := func(self *pg.Table[Category]) pg.Setable[Category] {
		return pg.Select(db, cats).InnerJoin(self, pg.EqCol(parent, pg.NewColumn[int64](self, "id")))
	}
	tree := pg.RecursiveCTE[Category]("tree", pg.Select(db, cats).Where(pg.Eq(pg.NewColumn[string](cats, "name"), "root")), step)
	name := pg.NewColumn[string](tree, "name")

	got, err := pg.Select(db, tree).OrderBy(name).All(ctx)
	must(t, err)
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"a", "a1", "b", "root"}) {
		t.Fatalf("the base row and its descendants: %v", names)
	}
	if n, err := pg.Select(db, tree).Where(pg.Like(name, "a%")).Count(ctx); err != nil || n != 2 {
		t.Fatalf("Count over a recursive CTE: %d %v", n, err)
	}
	if sql, _ := pg.Select(db, tree).SQL(); !strings.HasPrefix(sql, `WITH RECURSIVE "tree" AS (SELECT `) || !strings.Contains(sql, " UNION ALL SELECT ") {
		t.Fatalf("recursive WITH clause: %s", sql)
	}

	cyc := pg.RecursiveCTEUnion[Category]("cyc", pg.Select(db, cats).Where(pg.Eq(pg.NewColumn[string](cats, "name"), "loop-x")), step)
	loop, err := pg.Select(db, cyc).All(ctx)
	if err != nil || len(loop) != 2 {
		t.Fatalf("UNION ends on a cycle: %+v %v", loop, err)
	}
}
