package pg_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/pg/schema"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

var (
	_ pg.DB = (*pgxpool.Pool)(nil)
	_ pg.DB = (*pgx.Conn)(nil)
	_ pg.DB = pgx.Tx(nil)
)

// connect gives each test its own schema in the database at WEAVE_POSTGRES_URL, as its search_path.
func connect(t *testing.T) *pgxpool.Pool {
	url := os.Getenv("WEAVE_POSTGRES_URL")
	if url == "" {
		t.Skip("WEAVE_POSTGRES_URL is not set")
	}
	ctx := context.Background()
	name := fmt.Sprintf("weave_test_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
		admin.Close(ctx)
	})
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func pushed(t *testing.T) *pgxpool.Pool {
	db := connect(t)
	if _, err := schema.Push(context.Background(), db, testdb.Schema, false); err != nil {
		t.Fatal(err)
	}
	return db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPushIntrospectRoundTrip(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	plan, err := schema.Push(ctx, db, testdb.Schema, false)
	must(t, err)
	if len(plan.Statements) == 0 {
		t.Fatal("the first push creates everything")
	}
	live, err := schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, testdb.Schema)
	if plan, err := schema.Push(ctx, db, testdb.Schema, false); err != nil || len(plan.Statements) != 0 {
		t.Fatalf("pushing again changes nothing: %v %v", statements(plan), err)
	}

	next := schema.MustParse(string(testdb.Schema.JSON()))
	users := next.Table("", "users")
	users.Columns = slices.DeleteFunc(users.Columns, func(c schema.Column) bool { return c.Name == "settings" })
	users.Columns = append(users.Columns, schema.Column{Name: "nick", Type: "character varying(40)", Default: "'anon'", NotNull: true})
	users.Indexes = append(users.Indexes, schema.Index{Name: "users_nick_idx", Columns: []string{"nick"}, Unique: true})
	next.Enums[0].Values = append(next.Enums[0].Values, "guest")
	if _, err := schema.Push(ctx, db, next, false); !errors.Is(err, schema.ErrDataLoss) || !strings.Contains(err.Error(), `DROP COLUMN "settings"`) {
		t.Fatalf("dropping a column needs allowDataLoss: %v", err)
	}
	_, err = schema.Push(ctx, db, next, true)
	must(t, err)
	live, err = schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, next)
}

func TestMigrationFromDiff(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	ms := []pg.Migration{{Version: 1, Name: "init", Up: schema.Diff(schema.Schema{}, testdb.Schema, schema.Renames{}).SQL(),
		Down: schema.Diff(testdb.Schema, schema.Schema{}, schema.Renames{}).SQL()}}
	must(t, pg.Migrate(ctx, db, ms))
	live, err := schema.Introspect(ctx, db)
	must(t, err)
	sameSchema(t, live, testdb.Schema)
	must(t, pg.Rollback(ctx, db, ms, 1))
	live, err = schema.Introspect(ctx, db)
	must(t, err)
	if len(live.Tables) != 0 || len(live.Enums) != 0 {
		t.Fatalf("the down migration removes everything: %+v", live)
	}
}

func TestCRUD(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	u := testdb.Users

	team, err := pg.Insert(db, testdb.Teams).Values(testdb.Team{Name: "core"}).ReturningOne(ctx)
	must(t, err)
	ada, err := pg.Insert(db, u).Values(testdb.User{Email: "ada@x", Name: "Ada", TeamID: &team.ID, Tags: []string{"go", "sql"}, Settings: map[string]any{"theme": "dark"}, Note: "not stored"}).ReturningOne(ctx)
	must(t, err)
	if ada.ID == 0 || ada.Role != testdb.RoleMember || ada.CreatedAt.IsZero() || ada.Note != "" {
		t.Fatalf("identity, enum default and now() come back; skipped fields stay empty: %+v", ada)
	}
	rows, err := pg.Insert(db, u).Values(
		testdb.User{Email: "bo@x", Name: "Bo", Role: testdb.RoleAdmin, Tags: []string{}, Settings: map[string]any{}},
		testdb.User{Email: "cy@x", Name: "Cy", Tags: []string{"go"}, Settings: map[string]any{}},
	).Returning(ctx)
	must(t, err)
	if len(rows) != 2 || rows[0].Name != "Bo" || rows[1].ID <= rows[0].ID {
		t.Fatalf("rows come back in input order: %+v", rows)
	}

	got, err := pg.Select(db, u).Where(pg.Eq(u.ID, ada.ID)).First(ctx)
	if err != nil || got.Email != "ada@x" || got.Settings["theme"] != "dark" || !slices.Equal(got.Tags, []string{"go", "sql"}) || *got.TeamID != team.ID {
		t.Fatalf("First: %+v %v", got, err)
	}
	if _, err := pg.Select(db, u).Where(pg.Eq(u.Email, "nobody")).First(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("no row: %v", err)
	}
	gophers, err := pg.Select(db, u).Where(pg.ArrayContains(u.Tags, []string{"go"})).OrderBy(pg.Desc(u.Name)).All(ctx)
	if err != nil || len(gophers) != 2 || gophers[0].Name != "Cy" {
		t.Fatalf("array filter and order: %+v %v", gophers, err)
	}
	if n, err := pg.Select(db, u).Where(pg.In(u.Role, testdb.RoleAdmin, testdb.RoleMember)).Where(pg.IsNotNull(u.TeamID)).Count(ctx); err != nil || n != 1 {
		t.Fatalf("enum In and Count: %d %v", n, err)
	}
	none, err := pg.Select(db, u).Where(pg.In(u.ID)).All(ctx)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("In with no values matches nothing, as an empty slice: %#v %v", none, err)
	}

	updated, err := pg.Update(db, u).Set(pg.Set(u.Name, "Ada L."), pg.SetNull(u.TeamID)).Where(pg.Eq(u.ID, ada.ID)).Returning(ctx)
	if err != nil || len(updated) != 1 || updated[0].Name != "Ada L." || updated[0].TeamID != nil {
		t.Fatalf("Update Returning: %+v %v", updated, err)
	}
	if n, err := pg.Update(db, u).Set(pg.Set(u.Name, "x")).Where(pg.Eq(u.ID, -1)).Exec(ctx); err != nil || n != 0 {
		t.Fatalf("no match updates nothing: %d %v", n, err)
	}

	up, err := pg.Insert(db, u).Values(testdb.User{Email: "ada@x", Name: "Ada again", Tags: []string{}, Settings: map[string]any{}}).
		OnConflict(u.Email).DoUpdate(pg.SetExpr(u.Name, pg.Excluded(u.Name))).ReturningOne(ctx)
	if err != nil || up.ID != ada.ID || up.Name != "Ada again" {
		t.Fatalf("upsert updates the existing row: %+v %v", up, err)
	}
	if _, err := pg.Insert(db, u).Values(testdb.User{Email: "ada@x", Name: "Ada", Tags: []string{}, Settings: map[string]any{}}).OnConflict().DoNothing().ReturningOne(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a skipped row is ErrNoRows: %v", err)
	}

	post, err := pg.Insert(db, testdb.Posts).Values(testdb.Post{AuthorID: ada.ID, Title: "Hello", Body: sql.NullString{String: "hi", Valid: true}}).ReturningOne(ctx)
	if err != nil || post.ID == ([16]byte{}) || post.Score != 0 {
		t.Fatalf("uuid default: %+v %v", post, err)
	}
	byID, err := pg.Select(db, testdb.Posts).Where(pg.Eq(testdb.Posts.ID, post.ID)).Where(pg.Eq(testdb.Posts.Body, "hi")).First(ctx)
	if err != nil || byID.Title != "Hello" {
		t.Fatalf("uuid and NullString columns compare by value: %+v %v", byID, err)
	}

	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := pg.Delete(tx, u).Where(pg.Eq(u.ID, ada.ID)).Exec(ctx); err != nil {
			return err
		}
		return errors.New("roll back")
	})
	if err == nil || err.Error() != "roll back" {
		t.Fatal(err)
	}
	if n, _ := pg.Select(db, testdb.Posts).Count(ctx); n != 1 {
		t.Fatal("the rolled back delete did not cascade")
	}
	deleted, err := pg.Delete(db, u).Where(pg.Eq(u.ID, ada.ID)).Returning(ctx)
	if err != nil || len(deleted) != 1 {
		t.Fatalf("Delete Returning: %v", err)
	}
	if n, _ := pg.Select(db, testdb.Posts).Count(ctx); n != 0 {
		t.Fatal("ON DELETE CASCADE from the references tag")
	}
}

type seeded struct {
	ada, bo, cy testdb.User
	core        testdb.Team
	posts       []testdb.Post
	tags        []testdb.Tag
}

func seed(t *testing.T, db pg.DB) seeded {
	ctx := context.Background()
	var s seeded
	var err error
	s.core, err = pg.Insert(db, testdb.Teams).Values(testdb.Team{Name: "core"}).ReturningOne(ctx)
	must(t, err)
	users, err := pg.Insert(db, testdb.Users).Values(
		testdb.User{Email: "ada@x", Name: "Ada", TeamID: &s.core.ID, Tags: []string{}, Settings: map[string]any{}},
		testdb.User{Email: "bo@x", Name: "Bo", TeamID: &s.core.ID, Tags: []string{}, Settings: map[string]any{}},
		testdb.User{Email: "cy@x", Name: "Cy", Tags: []string{}, Settings: map[string]any{}},
	).Returning(ctx)
	must(t, err)
	s.ada, s.bo, s.cy = users[0], users[1], users[2]
	_, err = pg.Insert(db, testdb.Profiles).Values(testdb.Profile{UserID: s.bo.ID, Bio: "builder"}).Exec(ctx)
	must(t, err)
	s.posts, err = pg.Insert(db, testdb.Posts).Values(
		testdb.Post{AuthorID: s.ada.ID, Title: "a1", Score: 3, Published: true},
		testdb.Post{AuthorID: s.ada.ID, Title: "a2", Score: 9, Published: true},
		testdb.Post{AuthorID: s.ada.ID, Title: "a3", Score: 5},
		testdb.Post{AuthorID: s.bo.ID, Title: "b1", Score: 1, Published: true},
	).Returning(ctx)
	must(t, err)
	s.tags, err = pg.Insert(db, testdb.Tags).Values(testdb.Tag{Label: "go"}, testdb.Tag{Label: "sql"}).Returning(ctx)
	must(t, err)
	_, err = pg.Insert(db, testdb.PostTags).Values(
		testdb.PostTag{PostID: s.posts[0].ID, TagID: s.tags[0].ID},
		testdb.PostTag{PostID: s.posts[0].ID, TagID: s.tags[1].ID},
		testdb.PostTag{PostID: s.posts[3].ID, TagID: s.tags[1].ID},
	).Exec(ctx)
	must(t, err)
	return s
}

func titles(ps []testdb.Post) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.Title)
	}
	return out
}

func TestRelations(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	s := seed(t, db)
	u, p := testdb.Users, testdb.Posts

	users, err := pg.Select(db, u).OrderBy(u.Name).With(
		u.Posts.OrderBy(pg.Desc(p.Score)).With(p.Tags.OrderBy(testdb.Tags.Label)),
		u.Team,
		u.Profile,
	).All(ctx)
	must(t, err)
	ada, bo, cy := users[0], users[1], users[2]
	if !slices.Equal(titles(ada.Posts), []string{"a2", "a3", "a1"}) || len(bo.Posts) != 1 || cy.Posts == nil || len(cy.Posts) != 0 {
		t.Fatalf("has many, ordered; empty is [] not nil: %v %v %v", titles(ada.Posts), titles(bo.Posts), cy.Posts)
	}
	if a1 := ada.Posts[2]; len(a1.Tags) != 2 || a1.Tags[0].Label != "go" || ada.Posts[0].Tags == nil {
		t.Fatalf("nested many to many: %+v", a1.Tags)
	}
	if ada.Team == nil || ada.Team.Name != "core" || cy.Team != nil {
		t.Fatalf("belongs to through a nullable key: %+v %+v", ada.Team, cy.Team)
	}
	if bo.Profile == nil || bo.Profile.Bio != "builder" || ada.Profile != nil {
		t.Fatalf("has one: %+v %+v", bo.Profile, ada.Profile)
	}

	top, err := pg.Select(db, u).OrderBy(u.Name).With(u.Posts.Where(pg.Eq(p.Published, true)).OrderBy(pg.Desc(p.Score)).Limit(1)).All(ctx)
	must(t, err)
	if !slices.Equal(titles(top[0].Posts), []string{"a2"}) || !slices.Equal(titles(top[1].Posts), []string{"b1"}) {
		t.Fatalf("Limit is per parent, after Where: %v %v", titles(top[0].Posts), titles(top[1].Posts))
	}
	published, draft := u.Posts.Where(pg.Eq(p.Published, true)), u.Posts.Where(pg.Eq(p.Published, false))
	both, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).With(published).All(ctx)
	must(t, err)
	drafts, err := pg.Select(db, u).Where(pg.Eq(u.ID, s.ada.ID)).With(draft).All(ctx)
	must(t, err)
	if len(both[0].Posts) != 2 || len(drafts[0].Posts) != 1 {
		t.Fatal("two relations made from one handle keep their own conditions")
	}

	team, err := pg.Select(db, testdb.Teams).With(testdb.Teams.Members.OrderBy(u.Name).With(u.Posts)).First(ctx)
	if err != nil || len(team.Members) != 2 || len(team.Members[0].Posts) != 3 {
		t.Fatalf("nested has many: %+v %v", team, err)
	}
	sqlTag, err := pg.Select(db, testdb.Tags).Where(pg.Eq(testdb.Tags.Label, "sql")).With(testdb.Tags.Posts.OrderBy(p.Title).With(p.Author)).First(ctx)
	if err != nil || !slices.Equal(titles(sqlTag.Posts), []string{"a1", "b1"}) || sqlTag.Posts[1].Author.Name != "Bo" {
		t.Fatalf("many to many from the other side: %+v %v", sqlTag, err)
	}

	posts := []testdb.Post{s.posts[3]}
	must(t, pg.Load(ctx, db, posts, p.Author, p.Tags))
	if posts[0].Author == nil || posts[0].Author.Name != "Bo" || len(posts[0].Tags) != 1 {
		t.Fatalf("Load fills rows in place: %+v", posts[0])
	}
}

func TestSelectAs(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	seed(t, db)
	u, p, tm := testdb.Users, testdb.Posts, testdb.Teams

	type withTeam struct {
		User testdb.User
		Team *testdb.Team
	}
	rows, err := pg.SelectAs[withTeam](db, u, tm).From(u).LeftJoin(tm, pg.EqCol(u.TeamID, tm.ID)).OrderBy(u.Name).All(ctx)
	must(t, err)
	if len(rows) != 3 || rows[0].User.Name != "Ada" || rows[0].Team == nil || rows[0].Team.Name != "core" || rows[2].Team != nil {
		t.Fatalf("whole rows from a left join, nil when nothing joined: %+v", rows)
	}

	type stats struct {
		Name  string
		Posts int64
		Best  *float64
		Avg   *float64
	}
	got, err := pg.SelectAs[stats](db, u.Name, pg.As(pg.CountOf(p.ID), "posts"), pg.As(pg.Max(p.Score), "best"), pg.As(pg.Avg(p.Score), "avg")).
		From(u).LeftJoin(p, pg.EqCol(p.AuthorID, u.ID)).
		GroupBy(u.Name).Having(pg.Lt(pg.CountOf(p.ID), 3)).OrderBy(u.Name).All(ctx)
	must(t, err)
	if len(got) != 2 || got[0].Name != "Bo" || got[0].Posts != 1 || *got[0].Best != 1 || got[1].Name != "Cy" || got[1].Best != nil {
		t.Fatalf("aggregates, NULL max is nil: %+v", got)
	}

	published := pg.SelectAs[struct{ AuthorID int64 }](db, p.AuthorID).From(p).Where(pg.Eq(p.Published, true))
	authors, err := pg.Select(db, u).Where(pg.InQuery(u.ID, published)).Where(pg.Not(pg.Exists(
		pg.Select(db, testdb.Profiles).Where(pg.EqCol(testdb.Profiles.UserID, u.ID))))).All(ctx)
	if err != nil || len(authors) != 1 || authors[0].Name != "Ada" {
		t.Fatalf("subqueries: %+v %v", authors, err)
	}
	if _, err := pg.SelectAs[struct{ Nope int }](db, u.Name).From(u).All(ctx); err == nil || !strings.Contains(err.Error(), `no field for "name"`) {
		t.Fatalf("a selected value needs a field: %v", err)
	}
}

func TestInsertChunks(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	// Two columns per tag fit 32767 rows in one statement, so this takes two.
	tags := make([]testdb.Tag, 50000)
	for i := range tags {
		tags[i].Label = fmt.Sprint("t", i)
	}
	got, err := pg.Insert(db, testdb.Tags).Values(tags...).Returning(ctx)
	must(t, err)
	if len(got) != 50000 || got[49999].Label != "t49999" || got[49999].ID <= got[0].ID {
		t.Fatalf("every chunk reads back in order: %d", len(got))
	}
	tags = append(tags[:40000:40000], testdb.Tag{Label: "t1"})
	for i := range 40000 {
		tags[i].Label = fmt.Sprint("new", i)
	}
	if _, err := pg.Insert(db, testdb.Tags).Values(tags...).Exec(ctx); err == nil {
		t.Fatal("a duplicate in the second chunk fails")
	}
	if n, _ := pg.Select(db, testdb.Tags).Where(pg.Like(testdb.Tags.Label, "new%")).Count(ctx); n != 0 {
		t.Fatalf("the chunks share one transaction: %d rows from the first chunk remain", n)
	}
}

func TestRaw(t *testing.T) {
	db := pushed(t)
	ctx := context.Background()
	seed(t, db)
	type row struct {
		Name  string
		Total int64 `db:"total"`
	}
	rows, err := pg.Raw[row](ctx, db, `SELECT name, count(*) OVER () AS total FROM users WHERE name > $1 ORDER BY name`, "B")
	if err != nil || len(rows) != 2 || rows[1] != (row{"Cy", 2}) {
		t.Fatalf("Raw: %+v %v", rows, err)
	}
	if _, err := pg.Raw[row](ctx, db, `SELECT 1 AS extra`); err == nil || !strings.Contains(err.Error(), `column "extra" has no field`) {
		t.Fatalf("an unknown column is an error: %v", err)
	}
}

func TestMigrations(t *testing.T) {
	db := connect(t)
	ctx := context.Background()
	ms := []pg.Migration{
		{Version: 2, Name: "posts", Up: "CREATE TABLE posts (id int)", Down: "DROP TABLE posts"},
		{Version: 1, Name: "users", Up: "CREATE TABLE users (id int); CREATE TABLE audit (id int);", Down: "DROP TABLE users; DROP TABLE audit;"},
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := pg.Migrate(ctx, db, ms); err != nil {
				t.Error("concurrent runners apply each migration once:", err)
			}
		})
	}
	wg.Wait()
	if v, _ := pg.Applied(ctx, db); !slices.Equal(v, []int64{1, 2}) {
		t.Fatalf("applied %v", v)
	}
	must(t, pg.Rollback(ctx, db, ms, 1))
	if v, _ := pg.Applied(ctx, db); !slices.Equal(v, []int64{1}) {
		t.Fatalf("rollback undoes the newest: %v", v)
	}
	bad := append(ms, pg.Migration{Version: 3, Name: "broken", Up: "CREATE TABLE half (id int); SELEC oops"})
	if err := pg.Migrate(ctx, db, bad); err == nil || !strings.Contains(err.Error(), "migration 3 broken") {
		t.Fatalf("the failure names the migration: %v", err)
	}
	if v, _ := pg.Applied(ctx, db); !slices.Equal(v, []int64{1, 2}) {
		t.Fatalf("a failed migration is rolled back whole: %v", v)
	}
	must(t, pg.Rollback(ctx, db, ms, 5))
	if v, _ := pg.Applied(ctx, db); len(v) != 0 {
		t.Fatalf("rolling back past the start stops at empty: %v", v)
	}
}
