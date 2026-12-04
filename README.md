# Weave

[![Build Status](https://img.shields.io/github/actions/workflow/status/swiftlylabs/weave/build.yml?branch=main)](https://github.com/swiftlylabs/weave/actions)
[![Release](https://img.shields.io/github/v/release/swiftlylabs/weave?include_prereleases)](https://github.com/swiftlylabs/weave/releases)

Database layer for Go in the spirit of [Drizzle](https://orm.drizzle.team). For PostgreSQL: the schema is Go structs, queries are typed and read like SQL, relations load in one query each, and the `weave` CLI generates migrations, pushes, pulls and browses the database. For key-value data: keyspaces and Redis data types (hashes, sets, sorted sets, lists, counters) declared once and typed, over Redis, Valkey, bbolt and an in-memory store.

Built on [pgx](https://github.com/jackc/pgx), [go-redis](https://github.com/redis/go-redis) and [bbolt](https://github.com/etcd-io/bbolt).

## Install

```bash
go get github.com/swiftlylabs/weave/pg              # PostgreSQL
go get github.com/swiftlylabs/weave/kv              # key-value, plus a store: kv/memory, kv/bolt, kv/redis
go install github.com/swiftlylabs/weave/cmd/weave@latest   # the CLI (or download it from the releases)
```

## Layout

| Package            | Purpose                                                                                       |
| ------------------ | --------------------------------------------------------------------------------------------- |
| `pg`               | Typed queries (`Select`, `SelectAs`, `Insert`, `Update`, `Delete`), filters, relations, `Raw`, migrations. |
| `pg/schema`        | The schema model: snapshots, diffs to SQL, introspection of a live database, `Push`.         |
| `pg/codegen`       | Reads `//weave:table` structs and writes the typed tables; turns a database back into structs. |
| `cmd/weave`        | The CLI: `codegen`, `generate`, `migrate`, `push`, `pull`, `check`, `up`, `studio`.           |
| `kv`               | The `Store` interface, typed keyspaces (`Model`, `Hash`, `Set`, `SortedSet`, `List`, `Counter`) and migrations. |
| `kv/memory`, `kv/bolt`, `kv/redis` | The stores. `kv/redis` serves Redis and Valkey: single node, sentinel or cluster. |
| `kv/studio`        | The browser UI and JSON API behind `cmd/kvstudio`.                                            |
| `cmd/kvstudio`     | A browser UI over one bbolt or Redis store.                                                   |
| `studio`           | Source of both studio pages: React with [Kumiko](https://kumiko.swiftlylabs.net) components. `npm ci && npm run build` there writes `kv/studio/studio.html` and `cmd/weave/studio.html`, which are committed so Go users need no Node. |
| `tests`            | External tests, mirroring the package layout.                                                 |
| `skills/weave`     | A skill that teaches coding agents to use weave.                                              |
| `example/postgres` | A schema package, generated migrations, inserts, upserts, filters, relations and aggregates.  |
| `example/kv`       | Every keyspace kind and a migration, on any store.                                            |

## Quick start

Declare the schema in a package of its own, say `db`:

```go
package db

//go:generate go run github.com/swiftlylabs/weave/cmd/weave codegen

//weave:table users
type User struct {
	ID    int64  `db:"id,pk,identity"`
	Name  string
	Email string `db:",unique"`
	Posts []Post `rel:"author_id"`
}

//weave:table posts
type Post struct {
	ID       int64 `db:"id,pk,identity"`
	AuthorID int64 `references:"users.id" onDelete:"cascade"`
	Title    string
}
```

Generate the typed tables, then the first migration, then apply it:

```bash
go generate ./db          # writes db/weave_gen.go: db.Users, db.Users.Name, db.Users.Posts, ...
weave generate -name init # writes migrations/0001_init.up.sql, .down.sql and a snapshot
weave migrate             # or pg.Migrate at startup, see below
```

Query:

```go
pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
u := db.Users

ada, err := pg.Insert(pool, u).Values(db.User{Name: "Ada", Email: "ada@x.com"}).ReturningOne(ctx)

users, err := pg.Select(pool, u).
	Where(pg.And(pg.Like(u.Email, "%@x.com"), pg.Gt(u.ID, 10))).
	OrderBy(pg.Desc(u.ID)).
	Limit(20).
	With(u.Posts).
	All(ctx)
```

`pg.Eq(u.Name, 5)` does not compile: every column carries its Go type.

## Schema

A table is a struct with a `//weave:table <name>` comment (`<schema>.<name>` for another database schema). Each exported field is a column, named in snake case (`TeamID` → `team_id`) unless the `db` tag names it. Embedded structs without a tag are flattened, so shared columns can live in one struct.

| Tag                                    | Meaning                                                                      |
| -------------------------------------- | ---------------------------------------------------------------------------- |
| `db:"email_address"`                   | Column name.                                                                 |
| `db:",pk"`                             | Primary key; several make a composite key.                                   |
| `db:",identity"`                       | `GENERATED BY DEFAULT AS IDENTITY` (integer columns).                        |
| `db:",unique"`, `db:",unique=name"`    | A unique constraint; fields with the same name share one.                    |
| `db:",index"`, `db:",index=name"`      | An index; fields with the same name share one, in field order.               |
| `db:",uindex"`, `db:",uindex=name"`    | A unique index (not a constraint).                                           |
| `default:"now()"`                      | The column default, as SQL. A zero value on insert writes `DEFAULT`.         |
| `dbtype:"varchar(64)"`                 | The column type, instead of the one the Go type gives.                       |
| `references:"users.id"`                | A foreign key (`schema.table.column` for another schema), with `onDelete:"cascade"` and `onUpdate:"..."`: `cascade`, `restrict`, `set null`, `set default`. |
| `rel:"author_id"`                      | A relation, not a column. See [Relations](#relations).                       |
| `db:"-"`                               | Not a column.                                                                |

Options combine: `db:"email,unique,index=users_lookup"`. Constraints and indexes get PostgreSQL's default names (`users_pkey`, `users_email_key`, `users_name_idx`, `posts_author_id_fkey`), so introspection finds them again.

An enum is a string type with `//weave:enum <name>`; its typed constants are the values, in declaration order:

```go
//weave:enum role
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)
```

| Go type                                                    | Column                                |
| ---------------------------------------------------------- | ------------------------------------- |
| `bool`                                                     | `boolean`                             |
| `int8`, `int16`, `uint8` / `int32`, `uint16` / `int`, `int64`, `uint32`, `uint`, `uint64` | `smallint` / `integer` / `bigint` |
| `float32`, `float64`                                       | `real`, `double precision`            |
| `string`                                                   | `text`                                |
| a `//weave:enum` type                                      | the enum                              |
| `time.Time`, `time.Duration`                               | `timestamp with time zone`, `interval` |
| `[]byte`, `[16]byte` (e.g. `uuid.UUID`)                    | `bytea`, `uuid`                       |
| `[]T` of the types above                                   | `T[]`                                 |
| other structs, maps and slices, `any`, `json.RawMessage`   | `jsonb`                               |
| `pgtype.Numeric`, `Date`, `Timestamp`, `Timestamptz`, `Interval` | `numeric`, `date`, `timestamp without time zone`, `timestamp with time zone`, `interval` (nullable) |

A slice of an enum type (`[]Role`) is a `role[]` column. Its values travel as PostgreSQL's array text, so no pgx codec has to be registered.

Columns are `NOT NULL` except for pointers and `{Value, Valid}` structs (`sql.NullString`, `sql.Null[T]`, `pgtype.Int8`, ...). A type that is not in the table above needs a `dbtype` tag.

### Checks, partial and expression indexes, composite keys

Struct-level directives, one per line above the `type`:

```go
//weave:check users_name_not_empty length(name) > 0
//weave:index users_lower_email unique lower(email)
//weave:index posts_published_idx author_id where published
//weave:fk reviews_post_tag_fkey post_id,tag_id post_tags(post_id,tag_id) onDelete=cascade
type User struct { ... }
```

- `check` names a CHECK constraint and gives its expression.
- `index` names an index over columns or expressions (`lower(email)`, `price DESC`), optionally `unique`, optionally partial with `where`.
- `fk` names a foreign key over one or more columns, referencing `table(columns)` (`schema.table(columns)` for another schema). `onDelete=` and `onUpdate=` take `cascade`, `restrict`, `set_null`, `set_default` or `no_action`.

`push`, `generate` and `pull` all see these, and `pull` writes them back, so a database pulled into structs and generated again comes out the same.

### Generated code

`weave codegen` (or `go generate` with the directive above) writes `weave_gen.go` next to the structs. For a table `users` it declares `db.Users`, whose fields are typed columns and relations:

```go
type UsersTable struct {
	*pg.Table[User]
	ID    pg.Column[int64]
	Name  pg.Column[string]
	Email pg.Column[string]
	Posts pg.Relation[User, Post]
}
```

A nullable column compares as its value type (`*int64` and `sql.NullInt64` give `pg.Column[int64]`). The file also holds `db.Schema`, the schema as data, for `schema.Push`. The variable is the table name in Go case (`users` gives `db.Users`), so the struct itself has to be named differently (`User`). Rerun codegen after changing the structs; CI can check it with `go generate ./... && git diff --exit-code`.

## Queries

Every query starts from a `pg.DB` (a `*pgxpool.Pool`, `*pgx.Conn` or `pgx.Tx`) and a table, and runs with `ctx`.

### Select

```go
u := db.Users
q := pg.Select(pool, u).
	Where(pg.Eq(u.Role, db.RoleAdmin)). // several Where calls are ANDed
	OrderBy(u.Name, pg.Desc(u.ID)).
	Limit(20).Offset(40)

users, err := q.All(ctx)   // []User, empty (not nil) when nothing matches
user, err := q.First(ctx)  // pgx.ErrNoRows when nothing matches
n, err := q.Count(ctx)     // ignores order, limit and offset
sql, args := q.SQL()       // for logging or EXPLAIN
```

`InnerJoin(t, on)` and `LeftJoin(t, on)` filter by another table; `Distinct()`, `ForUpdate()` and `ForShare()` do what they say.

### Filters

| Function                                                   | SQL                                   |
| ---------------------------------------------------------- | ------------------------------------- |
| `Eq`, `Ne`, `Gt`, `Gte`, `Lt`, `Lte` `(col, value)`        | `=`, `<>`, `>`, `>=`, `<`, `<=`       |
| `EqCol`, `NeCol`, `GtCol`, ... `(a, b)`                    | the same between two expressions      |
| `In(col, values...)`, `NotIn`                              | `IN (...)`; no values is `false` / `true` |
| `InQuery(col, subquery)`, `NotInQuery`, `Exists(subquery)`, `NotExists` | subqueries                |
| `IsNull(e)`, `IsNotNull(e)`                                | `IS NULL`, `IS NOT NULL`              |
| `Between(col, lo, hi)`, `NotBetween`                       | `BETWEEN`                             |
| `Like`, `NotLike`, `ILike`, `NotILike` `(col, pattern)`    | pattern matching                      |
| `ArrayContains`, `ArrayContained`, `ArrayOverlaps` `(col, values)` | `@>`, `<@`, `&&`               |
| `And(conds...)`, `Or(conds...)`, `Not(cond)`               | `nil` conditions are skipped, so filters can be built conditionally |
| `Asc(e)`, `Desc(e)`                                        | order                                 |
| `Count()`, `CountOf(e)`, `CountDistinct(e)`, `Sum`, `Avg`, `Min`, `Max` | aggregates; `Sum`, `Avg`, `Min` and `Max` return pointers, nil for no rows |
| `Sql[T]("lower(?) = ?", u.Email, "ada@x.com")`             | raw SQL as a typed expression: an expression argument is written in place, anything else is a parameter |

In `Sql`, a `?` inside quotes is left alone and `??` writes a literal `?` (for the jsonb operator).

### Custom selects, joins and aggregates

`SelectAs[R]` reads chosen columns, named expressions and whole tables into any struct. A column or `As` name goes to the field with that column name (snake case or `db` tag); a table goes to the field of its row type, or of a pointer to it, which stays nil when a left join finds nothing.

```go
type Stats struct {
	Name  string
	Posts int64
	Best  *float64
}
stats, err := pg.SelectAs[Stats](pool, u.Name, pg.As(pg.CountOf(p.ID), "posts"), pg.As(pg.Max(p.Score), "best")).
	From(u).
	LeftJoin(p, pg.EqCol(p.AuthorID, u.ID)).
	GroupBy(u.Name).
	Having(pg.Gt(pg.CountOf(p.ID), 2)).
	OrderBy(pg.Desc(pg.CountOf(p.ID))).
	All(ctx)

type WithTeam struct {
	User db.User
	Team *db.Team
}
rows, err := pg.SelectAs[WithTeam](pool, db.Users, db.Teams).From(db.Users).LeftJoin(db.Teams, pg.EqCol(u.TeamID, db.Teams.ID)).All(ctx)
```

It also has `RightJoin`, `FullJoin`, `Distinct`, `Limit`, `Offset` and `First`. Any `Select` or `SelectAs` can be a subquery:

```go
published := pg.SelectAs[struct{ AuthorID int64 }](pool, p.AuthorID).From(p).Where(pg.Eq(p.Published, true))
authors, err := pg.Select(pool, u).Where(pg.InQuery(u.ID, published)).All(ctx)
```

### Insert and upsert

```go
ada, err := pg.Insert(pool, u).Values(db.User{Name: "Ada"}).ReturningOne(ctx) // identity and defaults filled in
rows, err := pg.Insert(pool, u).Values(a, b, c).Returning(ctx)                // in input order
n, err := pg.Insert(pool, u).Values(rows...).Exec(ctx)

pg.Insert(pool, u).Values(row).OnConflict(u.Email).DoUpdate(pg.SetExpr(u.Name, pg.Excluded(u.Name)))
pg.Insert(pool, u).Values(row).OnConflict().DoNothing() // ReturningOne gives pgx.ErrNoRows when skipped
```

A zero field marked `identity` or with a `default` tag is written as `DEFAULT` for that row. Large inserts are split under PostgreSQL's 65535-parameter limit; when that takes several statements they run in one transaction, so a failure writes nothing.

`Returning` gives the rows in the order they were given. PostgreSQL does not formally promise that order for a multi-row `VALUES`, so if strict order matters, insert one row per statement.

### Update and delete

```go
n, err := pg.Update(pool, u).Set(pg.Set(u.Name, "Ada L."), pg.SetNull(u.TeamID)).Where(pg.Eq(u.ID, 1)).Exec(ctx)
rows, err := pg.Update(pool, u).Set(pg.SetExpr(u.Name, pg.Sql[string]("upper(?)", u.Name))).Where(cond).Returning(ctx)
rows, err = pg.Delete(pool, u).Where(pg.Eq(u.ID, 1)).Returning(ctx)
```

Both refuse to run without `Where`; write `Where(pg.Sql[bool]("true"))` to touch every row.

### Raw SQL

```go
rows, err := pg.Raw[Row](ctx, pool, `SELECT name, count(*) AS total FROM users GROUP BY name HAVING count(*) > $1`, 2)
```

`Raw` uses PostgreSQL's own `$1` placeholders and scans into any struct by column name; a column with no field is an error.

### Relations

A field with a `rel` tag holds related rows. It is never a column, and weave never saves it.

```go
type User struct {
	...
	Posts   []Post   `rel:"author_id"`               // has many: posts.author_id = users.id
	Profile *Profile `rel:"user_id"`                 // has one: profiles.user_id = users.id
}
type Post struct {
	...
	Author *User `rel:"author_id"`                   // belongs to: posts.author_id = users.id
	Tags   []Tag `rel:"post_tags(post_id,tag_id)"`   // many to many through post_tags
}
```

The tag names the foreign key column: when this struct has it, the field is the row it points to; otherwise the other struct has it. Many to many names the join table, its column for this table's key, then its column for the other's. The side whose primary key is matched needs exactly one `pk` field.

```go
users, err := pg.Select(pool, u).With(
	u.Posts.Where(pg.Eq(p.Published, true)).OrderBy(pg.Desc(p.Score)).Limit(3).With(p.Tags),
	u.Profile,
).All(ctx)

err = pg.Load(ctx, pool, posts, p.Author) // rows you already have, filled in place
```

Each relation costs one query for all rows, never one per row. `Limit` is per parent row. Without `OrderBy`, related rows come by primary key. A loaded slice with nothing in it is empty, not nil, and a `NULL` foreign key leaves a pointer nil. `Where`, `OrderBy`, `Limit` and `With` return a copy, so `u.Posts` stays reusable.

`Columns` limits what is read from the related rows: `u.Posts.Columns(p.Title)` reads the title, plus the primary key and the keys that relations of `Post` need, and nothing else.

### Set operations and CTEs

`Union`, `UnionAll`, `Intersect` and `Except` combine queries of the same rows. Columns are read into `R` by name, and `pg.Out("name")` orders by an output column:

```go
mine := pg.Select(pool, u).Where(pg.Eq(u.TeamID, teamID))
admins := pg.Select(pool, u).Where(pg.Eq(u.Role, db.RoleAdmin))
both, err := pg.SetOf[db.User](pool, mine).Union(admins).OrderBy(pg.Out("name")).Limit(20).All(ctx)
```

A CTE names a query, so later queries read it as a table. The query is written as a `WITH` clause ahead of each statement that uses it:

```go
recent := pg.CTE[db.Post]("recent_posts", pg.Select(pool, p).Where(pg.Gt(p.Score, 3.0)))
score := pg.NewColumn[float64](recent, "score")
rows, err := pg.Select(pool, recent).Where(pg.Lt(score, 10.0)).All(ctx)
```

`pg.RecursiveCTE` writes `WITH RECURSIVE`: a base query that runs once, and a step that runs on the rows found so far until it finds none. The step receives a handle on the CTE itself to join with a table. The result includes the base rows.

```go
cats := db.Categories
parent := cats.ParentID
tree := pg.RecursiveCTE[db.Category]("tree",
	pg.Select(pool, cats).Where(pg.Eq(cats.Name, "root")),
	func(self *pg.Table[db.Category]) pg.Setable[db.Category] {
		return pg.Select(pool, cats).InnerJoin(self, pg.EqCol(parent, pg.NewColumn[int64](self, "id")))
	})
rows, err := pg.Select(pool, tree).OrderBy(pg.NewColumn[string](tree, "name")).All(ctx)
```

`pg.RecursiveCTEUnion` uses `UNION` instead of `UNION ALL`, which drops duplicate rows and so ends on cyclic data. Neither part may have `ORDER BY` or `LIMIT`; order and limit the query that reads the CTE.

### Batches

`pg.Batch` sends several statements in one round trip, inside one transaction. All of them apply or none do, and the result lists the rows each one affected:

```go
n, err := pg.Batch(
	pg.Update(pool, u).Set(pg.Set(u.Name, "Ada L.")).Where(pg.Eq(u.ID, 1)),
	pg.Delete(pool, p).Where(pg.Eq(p.AuthorID, 1)),
).Exec(ctx, pool)
```

A failing statement is reported by its index. Statements are sent as written, so an insert with more rows than PostgreSQL's parameter limit is not split: use `Insert` for that.

### Transactions

Use pgx's `BeginFunc` and pass the `pgx.Tx` as the db. It commits when the function returns nil; a nested `BeginFunc` on a `Tx` is a savepoint.

```go
err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
	order, err := pg.Insert(tx, db.Orders).Values(o).ReturningOne(ctx)
	if err != nil {
		return err
	}
	_, err = pg.Update(tx, db.Stock).Set(pg.SetExpr(s.Count, pg.Sql[int64]("? - 1", s.Count))).Where(pg.Eq(s.ID, order.ItemID)).Exec(ctx)
	return err
})
```

## The weave CLI

| Command          | Does                                                                                          |
| ---------------- | --------------------------------------------------------------------------------------------- |
| `weave codegen [dir]` | Writes `weave_gen.go` for the schema package.                                            |
| `weave generate -name x` | Diffs the schema package against the last snapshot and writes `NNNN_x.up.sql`, `NNNN_x.down.sql` and `meta/NNNN_snapshot.json`. |
| `weave migrate`  | Applies pending migrations.                                                                   |
| `weave push`     | Makes the database match the schema package directly, no files. Asks before anything that drops data (`-force` does not ask). For development. |
| `weave pull -package db` | Reads the database and writes `schema.go`, `weave_gen.go` and a baseline snapshot, so `generate` continues from what the database has. Never overwrites `schema.go`. |
| `weave check`    | Fails when snapshots and migrations disagree, when two branches both generated the next migration, or when the schema package has changes no migration holds. For CI. |
| `weave up`       | Rewrites snapshots in the current snapshot format.                                            |
| `weave studio`   | A local pgAdmin-style web UI at `http://127.0.0.1:4983`: a schema tree; per table, Browse (filter, sort, page, edit cells in place, insert and delete rows) and Structure (columns, keys, indexes, foreign keys, checks); and a SQL tab that runs any statement. |

Flags: `-schema` (default `./db`), `-out` (default `./migrations`), `-url` (default `$DATABASE_URL`), `-schemas` (extra database schemas for `pull` and `studio`), `-name` (migration name for `generate`), `-force` (apply data-losing changes without asking, for `push`), `-package` (package name for `pull`, default `db`), `-addr` (listen address for `studio`, default `127.0.0.1:4983`). A `weave.json` in the working directory sets the same keys:

```json
{ "schema": "./db", "out": "./migrations", "url": "postgres://localhost:5432/app", "schemas": ["auth"] }
```

When a table or column disappears and another appears, `generate` and `push` ask whether it is a rename; the answer becomes `RENAME` statements (and the down migration renames back) instead of a drop and an add. Constraints and indexes that only changed name are renamed too.

`generate` writes plain SQL: read it, edit it if you need to, commit it. Things PostgreSQL cannot do in place, such as removing an enum value, come out as a `-- weave:` comment and a warning. Statements that cannot run in a transaction (`CREATE INDEX CONCURRENTLY`) are not supported in migrations.

`push` and `pull` report what they leave alone: views, materialized views, triggers and policies. A view cannot take parameters, so `pg.ViewSQL("active_users", query)` returns its `CREATE VIEW` text for a migration. Read a view with `pg.Raw` into a struct, not with a `//weave:table` struct, because `push` would try to create that table.

Apply migrations at startup from embedded files:

```go
//go:embed migrations
var files embed.FS

dir, _ := fs.Sub(files, "migrations")
migrations, err := pg.LoadMigrations(dir)
err = pg.Migrate(ctx, pool, migrations)        // each migration in its own transaction, recorded in weave_migrations
err = pg.Rollback(ctx, pool, migrations, 1)    // runs the newest applied migration's down file
```

Every migration and push takes one PostgreSQL advisory lock, so replicas starting together apply each change once. `schema.Push(ctx, pool, db.Schema, false)` does what `weave push` does from code, which suits tests; it refuses to drop data unless the last argument is true.

`weave studio` listens on `127.0.0.1:4983` by default (`-addr` changes it) and prints a URL with a one-time token. API calls without the token, or with a Host header that is not localhost or an IP address, are refused. The SQL tab runs whatever is typed with the connection's rights, so treat the URL like the database password.

Introspection reads tables, columns, primary keys, unique constraints, checks, indexes (including partial and expression indexes, with their `DESC` and `NULLS` ordering), foreign keys and enums in the current schema. It does not read views, materialized views, triggers or policies: `push` neither creates nor drops those, so keep them in migrations.

## Key-value stores

```go
s := memory.New()                                    // in process
s, err := bolt.Open("data/app.db")                   // one file, one process
s, err := redis.Open("redis://:pass@host:6379/0")    // Redis or Valkey
s, err := redis.OpenCluster("redis://host1:7000?addr=host2:7000&addr=host3:7000")
s := redis.New(goredisClient)                        // any go-redis UniversalClient except Ring
defer s.Close()
```

### Keyspaces

Like tables, keyspaces are declared once with their value type. A key is the prefix plus an id. Strings and `[]byte` are stored as they are, anything else as JSON.

```go
var (
	Sessions = kv.NewModel[Session]("session:", kv.TTL(time.Hour))
	Profiles = kv.NewHash[string]("profile:")
	Tags     = kv.NewSet[string]("post-tags:")
	Board    = kv.NewSortedSet[string]("leaderboard:")
	Outbox   = kv.NewList[Email]("outbox:")
	Views    = kv.NewCounter("views:", kv.TTL(24*time.Hour))
)

err := Sessions.Set(ctx, s, "abc", Session{User: "ada"})
sess, err := Sessions.Get(ctx, s, "abc")                // kv.ErrNotFound when missing or expired
created, err := Sessions.Insert(ctx, s, "abc", sess)    // only if absent
err = Board.Add(ctx, s, "weekly", 42, "ada")
top, err := Board.Range(ctx, s, "weekly", 0, 9, true)   // []kv.Scored[string], highest first
n, err := Views.Incr(ctx, s, "post-7", 1)
```

| Keyspace       | Methods (each takes `ctx, store, id`)                                                       |
| -------------- | ------------------------------------------------------------------------------------------- |
| `Model[T]`     | `Get`, `Set`, `Insert`, `All` (every id to value)                                           |
| `Hash[V]`      | `Set(field, v)`, `SetMany(map)`, `Get(field)`, `All`, `Remove(fields...)`                   |
| `Set[V]`       | `Add(vs...)`, `Remove(vs...)`, `Members` (sorted), `Has(v)`                                 |
| `SortedSet[V]` | `Add(score, v)`, `Remove(vs...)`, `Range(start, stop, rev)`, `RangeByScore(min, max)`, `Score(v)` |
| `List[V]`      | `Push`, `PushFront`, `Pop`, `PopFront`, `Range(start, stop)`, `Len`                         |
| `Counter`      | `Incr(by)`, `Get` (0 when missing)                                                          |

All of them also have `Key(id)`, `Delete(ids...)`, `Expire(id, ttl)` and `IDs()`. `kv.TTL` is the expiry of each `Model` write; on collections and counters it is refreshed after every write.

### The Store interface

Keyspaces sit on `kv.Store`, which every store implements and which can be used directly (streams and `Type` are covered below): `Get`, `Set` (with a ttl; 0 or less never expires), `SetNX`, `GetMany`, `Delete`, `Keys(prefix)`, `Expire`, `TTL`, `Incr`, `HSet`/`HGet`/`HGetAll`/`HDel`, `SAdd`/`SRem`/`SMembers`/`SIsMember`, `ZAdd`/`ZRem`/`ZRange`/`ZRangeByScore`/`ZScore`, `LPush`/`RPush`/`LPop`/`RPop`/`LRange`/`LLen`, `Close`. The memory and bbolt stores behave like Redis: a key holding another type gives `kv.ErrWrongType`, an empty collection disappears, writing to a collection keeps its expiry and `Set` clears it.

Limits worth knowing:

- `Keys`, `IDs` and `Model.All` load every matching key, and on Redis and Valkey walk the keyspace with `SCAN` (every master's, on a cluster). Use them for admin work and migrations, not per request.
- bbolt and memory rewrite a whole collection on each write: fine for small ones, slow for a hash or list with millions of entries.
- bbolt keeps expired keys on disk until they are overwritten or deleted; they are never returned.
- A bbolt file written by an earlier weave is refused with an error, because the value layout changed. Export its keys and write them again.

### Streams

Streams are append-only logs, on every store:

```go
id, err := s.Append(ctx, "events", map[string][]byte{"kind": []byte("login")}) // "<unixms>-<seq>", increasing
entries, err := s.Range(ctx, "events", "-", "+", 100)                          // []kv.Entry{ID, Fields}, oldest first
n, err := s.Trim(ctx, "events", 10000)                                          // keeps the newest 10000; returns how many were removed
```

Consumer groups share a stream between workers: each entry goes to one consumer and stays pending until it is acknowledged.

```go
err := s.GroupCreate(ctx, "events", "workers", "$")      // "$" = only entries from now on, "0" = from the start; creates the stream if missing
batch, err := s.GroupRead(ctx, "events", "workers", "worker-1", 10) // never blocks; count 0 or less = everything new
for _, e := range batch {
	// ... handle e ...
	_, err = s.Ack(ctx, "events", "workers", e.ID)       // returns how many were pending
}
left, err := s.Pending(ctx, "events", "workers")         // []kv.PendingEntry{ID, Consumer}, oldest first
```

`GroupRead` and `Pending` return `kv.ErrNoGroup` for a missing group or stream, `GroupCreate` returns `kv.ErrGroupExists` for a second group of the same name, and `Ack` counts 0 for a missing group, as `XACK` does. There is no claiming of other consumers' entries. A stream that has groups is kept when it is trimmed empty.

`StreamLen` counts entries. A stream without groups disappears when it is empty, like any empty collection. `Type(ctx, key)` returns `"string"`, `"hash"`, `"set"`, `"zset"`, `"list"`, `"stream"` or `"none"`.

### Publish and subscribe

Pub/sub is its own interface, `kv.Bus`, which the stores implement. It is not part of `kv.Store`:

```go
bus := s.(kv.Bus)
sub, err := bus.Subscribe(ctx, "orders")
defer sub.Close()
n, err := bus.Publish(ctx, "orders", []byte("created")) // how many subscribers were reached
msg := <-sub.Messages()                                // kv.Message{Channel, Payload}
```

`PSubscribe(ctx, patterns...)` follows every channel that matches a glob pattern (`*`, `?`, `[abc]`, `[a-z]`, `[^abc]`, `\` to escape, matched byte by byte as Redis does); `Message.Channel` is the channel the message was published to:

```go
sub, err := bus.PSubscribe(ctx, "orders.*", "user:[0-9]?")
```

Redis and Valkey deliver to any client. Memory and bbolt deliver only to subscribers of the same open store object. A subscriber whose buffer is full misses the newest message, so a slow reader cannot block `Publish`.

### Key-value studio

`cmd/kvstudio` is a local web UI over one store. It shows keys as a tree grouped on `:`, creates keys of every type, edits them (hash fields, set and sorted-set members and scores, list pushes and pops, stream appends, strings), sets or clears any key's TTL, and deletes keys. On Redis and Valkey a Console tab runs raw commands as `redis-cli` does; it refuses commands that hold the connection open, such as `SUBSCRIBE` and `MONITOR`.

```bash
go run ./cmd/kvstudio -store bolt:app.db
go run ./cmd/kvstudio -store redis://localhost:6379/0
go run ./cmd/kvstudio -store cluster:redis://localhost:7000?addr=localhost:7001&addr=localhost:7002
```

It listens on `127.0.0.1:4984` by default and prints a one-time token URL. Memory is refused, since nothing else could read it. The API needs the token in `X-Weave-Token`, and refuses Host headers that are not localhost or an IP address. Paging loads every matching key first, so use it on stores that are not huge.

### Key-value migrations

```go
var migrations = []kv.Migration{{
	Version: 1,
	Name:    "rename flag keys",
	Up:      func(ctx context.Context, s kv.Store) error { ... },
	Down:    func(ctx context.Context, s kv.Store) error { ... }, // optional, needed for Rollback
}}

err := kv.Migrate(ctx, s, migrations)
err = kv.Rollback(ctx, s, migrations, 1)
```

Applied versions live under the `weave:migrations` key. A run holds the `weave:migrations:lock` key (5-minute expiry), so replicas wait for each other. A key-value store has no transactions: an `Up` that fails halfway keeps its writes and runs again next time, so write each `Up` so it is safe to repeat.

## Example

```bash
cd example/postgres
DATABASE_URL=postgres://postgres:postgres@localhost:5432/postgres go run .        # migrate, insert, query; safe to run twice
DATABASE_URL=postgres://postgres:postgres@localhost:5432/postgres go run . down   # roll everything back
go run ../../cmd/weave generate -name next    # after changing db/schema.go (weave.json points at db and migrations)

go run ./example/kv                                  # in-memory store
STORE=bolt:app.db go run ./example/kv                # bbolt file
STORE=redis://localhost:6379/0 go run ./example/kv   # Redis or Valkey
go run ./cmd/kvstudio -store bolt:app.db             # browse and edit the store in a browser
```

## Development

```bash
go vet ./...
go test ./...
go generate ./...   # after changing tests/pg/testdb or example/postgres/db
```

Without servers only the memory, bbolt, query-building, schema, codegen and CLI file tests run. To run everything, start the databases and point the tests at them. Each PostgreSQL test works in its own schema and drops it after. **Every key in the Redis, Valkey and cluster databases is deleted**, so use throwaway ones:

```bash
docker run -d --rm -p 5432:5432 -e POSTGRES_PASSWORD=weave postgres:17-alpine
docker run -d --rm -p 6379:6379 redis:8-alpine
docker run -d --rm -p 6380:6379 valkey/valkey:8-alpine
docker run -d --rm --name redis-cluster -p 7000-7002:7000-7002 redis:8-alpine sh -c 'for p in 7000 7001 7002; do redis-server --port $p --protected-mode no --cluster-enabled yes --cluster-bus-port-protected-mode no --cluster-config-file /tmp/n$p.conf --save "" --daemonize yes; done; sleep 1; redis-cli --cluster create 127.0.0.1:7000 127.0.0.1:7001 127.0.0.1:7002 --cluster-yes; tail -f /dev/null'

export WEAVE_POSTGRES_URL=postgres://postgres:weave@localhost:5432/postgres
export WEAVE_REDIS_URL=redis://localhost:6379/0
export WEAVE_VALKEY_URL=redis://localhost:6380/0
export WEAVE_REDIS_CLUSTER_URL='redis://127.0.0.1:7000?addr=127.0.0.1:7001&addr=127.0.0.1:7002'
go test ./...
```

On a Redis Cluster, the bus port is the node port plus 10000. A node port above 55535 needs `--cluster-port` set explicitly.

`-race` needs cgo. On Windows without a C compiler, run the tests in a `golang` container instead. CI also checks that generated files and the example's migrations are current, runs the examples, fuzzes every target for 30 seconds, and builds the `weave` CLI for Windows, Linux and macOS.

### Fuzzing

The fuzz targets live in `tests/fuzz`. Their seed inputs run as ordinary tests with `go test`. To fuzz one for longer:

```bash
go test -run='^$' -fuzz='^FuzzKVDifferential$' -fuzztime=10m ./tests/fuzz/
```

| Target | What it checks |
| ------ | -------------- |
| `FuzzKVDifferential` | Random operation sequences on the memory or bbolt store against a model of Redis semantics: results, error classes and live keys after every step. |
| `FuzzKVCodec` | Arbitrary bytes as keys, values, hash fields and typed keyspace values, read back through the store and prefix scans. |
| `FuzzGlob` | The pattern-subscription matcher on arbitrary patterns and strings: no panic, no runaway backtracking, and a pattern without special characters matches only itself. |
| `FuzzStudioAPI` | Arbitrary methods, targets, bodies and Host headers against the KV studio: no panic, no 5xx, valid JSON, nothing succeeds without the token, and a Host that is neither localhost nor an IP address never gets a success response. |
| `FuzzSqlPlaceholders` | `pg.Sql` with arbitrary text: only the documented placeholder panic, and every argument reaches the statement. |
| `FuzzParseField` | Arbitrary struct tags: a field that is not skipped always has a column name. |
| `FuzzNormalizeType`, `FuzzNormalizeDefault` | Normalising column types and defaults is idempotent, so tags and database values compare equal. |
| `FuzzSchemaJSON` | Arbitrary snapshot bytes: anything accepted is stable across a write and a read. |
| `FuzzEnumArrayRoundTrip` | Arbitrary strings written as a `text[]` column and read back, by row and by filter. Needs `WEAVE_POSTGRES_URL`; skipped without it. |

When a target fails, Go writes the input under `tests/fuzz/testdata/fuzz/<target>/`. Fix the bug, then commit that file: `go test` replays it from then on. CI uploads these files as the `fuzz-failures` artifact.
