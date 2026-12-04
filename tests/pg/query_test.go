package pg_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

func wantSQL(t *testing.T, gotSQL string, gotArgs []any, wantSQL string, wantArgs ...any) {
	t.Helper()
	if gotSQL != wantSQL {
		t.Errorf("got  %s\nwant %s", gotSQL, wantSQL)
	}
	if len(gotArgs) != len(wantArgs) || len(wantArgs) > 0 && !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("args %#v, want %#v", gotArgs, wantArgs)
	}
}

const userCols = `"users"."id", "users"."email", "users"."name", "users"."role", "users"."team_id", "users"."tags", "users"."settings", "users"."roles", "users"."created_at"`

func TestSelectSQL(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Select(nil, u).
		Where(pg.And(pg.Eq(u.Name, "Ada"), pg.Gt(u.ID, 10), nil)).
		Where(pg.Or(pg.Like(u.Email, "%@x.com"), pg.IsNull(u.TeamID), pg.In(u.Role, testdb.RoleAdmin, testdb.RoleMember))).
		Where(pg.Not(pg.ArrayContains(u.Tags, []string{"go"}))).
		OrderBy(pg.Desc(u.ID), u.Name).Limit(5).Offset(10).ForUpdate().
		SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users"`+
		` WHERE ((("users"."name" = $1) AND ("users"."id" > $2)) AND (("users"."email" LIKE $3) OR ("users"."team_id" IS NULL) OR ("users"."role" IN ($4, $5)))`+
		` AND NOT ("users"."tags" @> $6)) ORDER BY "users"."id" DESC, "users"."name" LIMIT 5 OFFSET 10 FOR UPDATE`,
		"Ada", int64(10), "%@x.com", testdb.RoleAdmin, testdb.RoleMember, []string{"go"})
}

func TestEmptyConditions(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Select(nil, u).Where(pg.In(u.ID)).Where(pg.NotIn(u.ID)).Where(pg.And()).Where(pg.Or()).SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users" WHERE (false AND true AND true AND false)`)
}

func TestSqlExpr(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Select(nil, u).
		Where(pg.Sql[bool]("lower(?) = ? AND note = 'why?' AND settings ?? 'k'", u.Email, "ada@x.com")).
		Where(pg.Between(u.ID, 1, 9)).
		SQL()
	wantSQL(t, sql, args, `SELECT `+userCols+` FROM "users" WHERE (lower("users"."email") = $1 AND note = 'why?' AND settings ? 'k' AND ("users"."id" BETWEEN $2 AND $3))`,
		"ada@x.com", int64(1), int64(9))

	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "2 placeholders but got 1 args") {
			t.Fatal(r)
		}
	}()
	pg.Sql[bool]("? = ?", 1)
}

func TestSelectAsSQL(t *testing.T) {
	u, p := testdb.Users, testdb.Posts
	type row struct {
		Name  string
		Posts int64
		Best  *float64
	}
	recent := pg.SelectAs[struct{ AuthorID int64 }](nil, p.AuthorID).From(p).Where(pg.Eq(p.Published, true))
	sql, args := pg.SelectAs[row](nil, u.Name, pg.As(pg.Count(), "posts"), pg.As(pg.Max(p.Score), "best")).
		From(u).
		LeftJoin(p, pg.EqCol(p.AuthorID, u.ID)).
		Where(pg.Eq(u.Role, testdb.RoleAdmin)).
		Where(pg.InQuery(u.ID, recent)).
		GroupBy(u.Name).
		Having(pg.Gt(pg.Count(), 2)).
		OrderBy(pg.Desc(pg.Count())).
		Limit(3).
		SQL()
	wantSQL(t, sql, args, `SELECT "users"."name" AS "name", count(*) AS "posts", max("posts"."score") AS "best" FROM "users"`+
		` LEFT JOIN "posts" ON ("posts"."author_id" = "users"."id")`+
		` WHERE (("users"."role" = $1) AND ("users"."id" IN (SELECT "posts"."author_id" AS "author_id" FROM "posts" WHERE ("posts"."published" = $2))))`+
		` GROUP BY "users"."name" HAVING (count(*) > $3) ORDER BY count(*) DESC LIMIT 3`,
		testdb.RoleAdmin, true, int64(2))
}

func TestInsertSQL(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Insert(nil, u).
		Values(testdb.User{Email: "a@x", Name: "A"}, testdb.User{ID: 7, Email: "b@x", Name: "B", Role: testdb.RoleAdmin}).
		OnConflict(u.Email).DoUpdate(pg.SetExpr(u.Name, pg.Excluded(u.Name)), pg.Set(u.Role, testdb.RoleMember)).
		SQL()
	wantSQL(t, sql, args, `INSERT INTO "users" ("id", "email", "name", "role", "team_id", "tags", "settings", "roles", "created_at") VALUES`+
		` (DEFAULT, $1, $2, DEFAULT, $3, $4, $5, $6, DEFAULT), ($7, $8, $9, $10, $11, $12, $13, $14, DEFAULT)`+
		` ON CONFLICT ("email") DO UPDATE SET "name" = excluded."name", "role" = $15`,
		"a@x", "A", (*int64)(nil), []string(nil), map[string]any(nil), nil,
		int64(7), "b@x", "B", testdb.RoleAdmin, (*int64)(nil), []string(nil), map[string]any(nil), nil, testdb.RoleMember)

	sql, _ = pg.Insert(nil, testdb.Tags).Values(testdb.Tag{Label: "x"}).OnConflict().DoNothing().SQL()
	if !strings.HasSuffix(sql, `VALUES (DEFAULT, $1) ON CONFLICT DO NOTHING`) {
		t.Fatal(sql)
	}
}

func TestUpdateDeleteSQL(t *testing.T) {
	u := testdb.Users
	sql, args := pg.Update(nil, u).Set(pg.Set(u.Name, "B"), pg.SetNull(u.TeamID), pg.SetExpr(u.Tags, pg.Sql[[]string]("array_append(?, ?)", u.Tags, "new"))).Where(pg.Eq(u.ID, 1)).SQL()
	wantSQL(t, sql, args, `UPDATE "users" SET "name" = $1, "team_id" = NULL, "tags" = array_append("users"."tags", $2) WHERE ("users"."id" = $3)`, "B", "new", int64(1))
	sql, args = pg.Delete(nil, u).Where(pg.Exists(pg.Select(nil, testdb.Posts).Where(pg.EqCol(testdb.Posts.AuthorID, u.ID)))).SQL()
	if !strings.HasPrefix(sql, `DELETE FROM "users" WHERE EXISTS (SELECT "posts"."id"`) || !strings.HasSuffix(sql, `WHERE ("posts"."author_id" = "users"."id"))`) || len(args) != 0 {
		t.Fatal(sql)
	}
	for _, fn := range []func(){
		func() { pg.Update(nil, u).Set(pg.Set(u.Name, "x")).SQL() },
		func() { pg.Delete(nil, u).SQL() },
		func() { pg.Update(nil, u).Where(pg.Eq(u.ID, 1)).SQL() },
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "without") {
					t.Errorf("an unbounded or empty write is refused: %v", r)
				}
			}()
			fn()
		}()
	}
}
