---
name: weave
description: Work with weave, a Drizzle-style Go database layer. PostgreSQL (package pg): schema as Go structs with //weave:table, //weave:enum and //weave:check, //weave:index, //weave:fk directives and db, default, dbtype, references, rel tags; go generate writes typed tables; typed queries Select, SelectAs (joins, GROUP BY, aggregates), Insert with upserts, Update, Delete, Batch, set operations (SetOf), CTEs, filters, relations with With and Load, Raw, ViewSQL; schema tooling in pg/schema (Introspect, Diff, Push); the weave CLI (codegen, generate, migrate, push, pull, check, up) with migration files and snapshots. Key-value (packages kv, kv/memory, kv/bolt, kv/redis): kv.Store over memory, bbolt, Redis, Valkey and Redis Cluster with strings, hashes, sets, sorted sets, lists, streams, counters and TTLs; typed keyspaces (kv.NewModel, NewHash, NewSet, NewSortedSet, NewList, NewCounter); pub/sub through kv.Bus; kv.Migrate. Use when a Go project imports github.com/swiftlylabs/weave/pg or weave/kv, has //weave:table structs or a weave.json, or when asked to add a table, column, relation, query, migration, cache, session store, leaderboard, queue, stream or pub/sub channel in such a project.
---

# weave

Go database layer modelled on Drizzle. `pg` is typed SQL for PostgreSQL on pgx: the schema is Go structs, `go generate` turns them into typed columns, and the `weave` CLI writes migrations from them. `kv` is one interface over memory, bbolt, etcd, Redis, Valkey and Redis Cluster, with typed keyspaces on top. No runtime reflection beyond struct tags; no code generation besides `weave_gen.go`.

## Setup

```bash
go get github.com/swiftlylabs/weave/pg            # PostgreSQL
go get github.com/swiftlylabs/weave/kv github.com/swiftlylabs/weave/kv/memory   # or kv/bolt, kv/redis, kv/etcd
go install github.com/swiftlylabs/weave/cmd/weave@latest
```

Needs Go 1.26+. Connections are pgx's: `pgxpool.New(ctx, url)` from `github.com/jackc/pgx/v5/pgxpool`.

```go
pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))

//go:embed migrations
var files embed.FS

dir, _ := fs.Sub(files, "migrations")
ms, err := pg.LoadMigrations(dir)
err = pg.Migrate(ctx, pool, ms) // at startup; replicas that start together apply each migration once
```

## Schema change workflow

1. Edit the structs in the schema package (usually `db/`; see `weave.json`).
2. `go generate ./db` (same as `weave codegen db`) refreshes `weave_gen.go`. Never edit that file by hand.
3. `weave generate -name <what_changed>` writes `migrations/NNNN_<name>.up.sql`, `.down.sql` and `meta/NNNN_snapshot.json`. When it asks "Was it renamed from one of these?", answer with the number, or 0 for a new table or column. Read the SQL and edit it if needed (data backfills).
4. `weave check` must pass. Commit the schema, generated file, migrations and snapshot together.
5. Apply with `weave migrate` or `pg.Migrate` at startup. `weave push` is for local development only.

Never edit an applied migration or a snapshot; generate a new one. In CI, run `go generate ./...`, fail if `git diff --exit-code` is not clean, and run `weave check`.

## Schema

```go
package db

//go:generate go run github.com/swiftlylabs/weave/cmd/weave codegen

//weave:enum role
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

//weave:table users
//weave:check users_name_not_empty length(name) > 0
//weave:index users_lower_email unique lower(email)
type User struct {
	ID        int64      `db:"id,pk,identity"`
	Email     string     `db:",unique"`
	Role      Role       `default:"'member'"`
	TeamID    *int64     `db:",index" references:"teams.id" onDelete:"set null"`
	Roles     *[]Role
	Price     string     `dbtype:"numeric(10,2)"`
	CreatedAt time.Time  `default:"now()"`
	Note      string     `db:"-"`
	Posts     []Post     `rel:"author_id"`
}
```

- `//weave:table <name>` is required and names the table (`app.users` for another database schema). The generated variable is the Go-cased name (`users` becomes `db.Users`, type `UsersTable`), so the struct must not be named `Users`; use the singular `User`.
- `//weave:enum <name>` marks a string type. Its typed constants are the values, in declaration order.
- Column name: the `db` tag name, else snake case of the field (`TeamID` becomes `team_id`).
- `db` options: `pk` (several make a composite key), `identity`, `unique` or `unique=name`, `index` or `index=name`, `uindex` or `uindex=name` (fields with the same name share one constraint or index, columns in field order).
- `default:"<SQL>"` is raw SQL, so strings need their own quotes: `default:"'member'"`, `default:"gen_random_uuid()"`, `default:"0"`. A zero value on insert writes `DEFAULT` for fields with `identity` or `default`.
- `generated:"<SQL>"` is a stored generated column (`GENERATED ALWAYS AS (...) STORED`, PostgreSQL 12+). `Insert` and `Copy` never write it; it cannot also have `default` or `identity`. `push` ignores parentheses, casts and spaces when comparing expressions; changing one needs PostgreSQL 17.
- `references:"table.column"` with `onDelete` and `onUpdate` set to `cascade`, `restrict`, `set null`, `set default` (write `set_null` in the tag).
- Struct-level directives go above `type`, one per line:
  - `//weave:check <name> <expr>`: a CHECK constraint.
  - `//weave:index <name> [unique] <expr>[,<expr>...] [where <predicate>]`: an index over columns or expressions, optionally partial.
  - `//weave:fk <name> <col>[,<col>...] <table>(<refcols>) [onDelete=<action>] [onUpdate=<action>]`: a foreign key, composite allowed. Actions: `cascade`, `restrict`, `set_null`, `set_default`, `no_action`.
- Type mapping: `int8`, `int16`, `uint8` become `smallint`; `int32`, `uint16` become `integer`; `int`, `int64`, `uint32`, `uint`, `uint64` become `bigint`; `float32` becomes `real`; `float64` becomes `double precision`; `string` becomes `text`; `bool` becomes `boolean`; `time.Time` becomes `timestamp with time zone`; `time.Duration` becomes `interval`; `[]byte` becomes `bytea`; `[16]byte` (and `uuid.UUID`) becomes `uuid`; `[]T` of a scalar becomes an array; `[]E` of an enum becomes `e[]`; structs, maps, `any` and `json.RawMessage` become `jsonb`; enum types become the enum. `pgtype.Numeric`, `Date`, `Timestamp`, `Timestamptz` and `Interval` map to their SQL types. Anything else needs `dbtype:"..."`.
- Nullable: only pointers and `{Value, Valid}` structs (`sql.NullString`, `sql.Null[T]`, `pgtype.Int8`). Everything else is `NOT NULL`.
- Embedded untagged structs are flattened (`Timestamps` with `CreatedAt`). Unexported fields are ignored.
- Enum arrays (`[]Role`, `*[]Role`) work in columns, filters and `Set`.

## Queries

Queries take the database first, then the table: `pg.Select(pool, db.Users)`. `u := db.Users` makes the chains shorter. Every builder ends in a call that runs it with `ctx`.

```go
pg.Select(pool, u).Where(pg.Eq(u.Role, db.RoleAdmin)).OrderBy(pg.Desc(u.ID)).Limit(20).Offset(40).All(ctx) // []User, empty not nil
pg.Select(pool, u).Where(pg.Eq(u.ID, id)).First(ctx)                 // pgx.ErrNoRows when none
pg.Select(pool, u).Where(cond).Count(ctx)                            // ignores order, limit, offset
pg.Select(pool, u).Distinct().ForUpdate().SQL()                      // also ForShare, ForNoKeyUpdate, ForKeyShare; after a LeftJoin name the table: ForUpdate(u). SQL() returns (string, []any)
pg.Select(pool, u).DistinctOn(u.TeamID).OrderBy(u.TeamID, pg.Desc(u.ID)).All(ctx) // first row per team; OrderBy must start with the same columns
pg.Select(tx, j).ForUpdate().SkipLocked().First(ctx)                 // or NoWait(); both need a For... lock, else a panic
for row, err := range pg.Select(pool, u).OrderBy(u.ID).Each(ctx) {}  // streams rows (iter.Seq2); no With, holds a connection until the loop ends
pg.Select(pool, u).InnerJoin(t, on).LeftJoin(t, on).All(ctx)         // reads only u's columns; use SelectAs for more
```

- `Where` calls are ANDed. Each condition is a `pg.Cond`; each order key is a `pg.Expr` (`pg.Asc`, `pg.Desc` or a bare column).
- `All` returns `[]T`, empty rather than nil.
- `Select` on a type with no table name panics, as does a `Sql` call with the wrong argument count. Those are bugs, found the first time the code runs.

### Filters

| Function | SQL |
| --- | --- |
| `Eq`, `Ne`, `Gt`, `Gte`, `Lt`, `Lte` (col, value) | `=`, `<>`, `>`, `>=`, `<`, `<=` |
| `EqCol`, `NeCol`, `GtCol`, `GteCol`, `LtCol`, `LteCol` (col, col) | the same, between two columns or expressions (joins) |
| `In(col, vs...)`, `NotIn` | `= ANY($1)`, `<> ALL($1)`: one parameter for any number of values; no values gives `false` or `true` |
| `IsDistinctFrom(col, v)`, `IsNotDistinctFrom`, `IsDistinctFromCol`, `IsNotDistinctFromCol` | `IS [NOT] DISTINCT FROM`: NULL is a value (`Ne` skips NULL rows) |
| `Contains`, `StartsWith`, `EndsWith`, `IContains`, `IStartsWith`, `IEndsWith` (string col, text) | `LIKE` / `ILIKE` with `%`, `_`, `\` in the text escaped; use these for user input |
| `RowGt`, `RowGte`, `RowLt`, `RowLte` (`pg.Row(cols...)`, values...) | `(a, b) > ($1, $2)` for keyset pagination; panics on a count mismatch |
| `InQuery(e, sub)`, `NotInQuery`, `Exists(sub)`, `NotExists` | subqueries |
| `IsNull(e)`, `IsNotNull(e)` | `IS [NOT] NULL` |
| `Between(col, lo, hi)`, `NotBetween` | `BETWEEN` |
| `Like`, `NotLike`, `ILike`, `NotILike` (string col, pattern) | pattern matching |
| `ArrayContains`, `ArrayContained`, `ArrayOverlaps` (array col, values) | `@>`, `<@`, `&&` |
| `And(...)`, `Or(...)`, `Not(c)` | `nil` conditions are skipped, so optional filters can be built as `var c pg.Cond` |
| `pg.Sql[bool]("...", args...)` | raw SQL as a condition |

Aggregates: `Count()`, `CountOf(e)`, `CountDistinct(e)` give `int64`; `Sum` and `Avg` give `*float64`; `Min` and `Max` give `*T`, nil for no rows. `pg.Coalesce(pg.Sum(p.Score), 0.0)` turns such a pointer into a plain value.

`pg.Sql[T](sql, args...)` writes expressions in place and sends other arguments as parameters. A `?` inside quotes is left alone, and `??` writes a literal `?` (for the jsonb operator). Never concatenate user input into SQL.

- Window functions: `pg.Over(e, pg.PartitionBy(cols...).OrderBy(...))` over `RowNumber()`, `Rank()`, `DenseRank()` (`int64`), `Lag(e, n)`, `Lead(e, n)` (`*T`) or an aggregate; name them with `pg.As`. They cannot be in `Where`: filter through a `pg.CTE`.
- `pg.Lateral[R]("alias", query)` is a subquery that may use earlier tables ("top N per row"). Join with `LeftJoin(lat, pg.Sql[bool]("true"))`; read it with `SelectAs` into a field of type `R` or `*R`; columns for `Where` come from `pg.NewColumn[T](lat, "name")`.

Comparisons are typed: `pg.Eq(u.Name, 5)` does not compile. A nullable column compares by its value type (`*int64` is `pg.Column[int64]`). Use `IsNull` to test for NULL and `pg.SetNull` to write it.

### Custom shapes with SelectAs

`SelectAs[R]` reads named columns, expressions and whole tables into any struct. Use it for joins, `GROUP BY`, aggregates and arbitrary projections.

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
	Having(pg.Gt(pg.CountOf(p.ID), 1)).
	OrderBy(pg.Desc(pg.CountOf(p.ID))).
	Limit(10).
	All(ctx)

type WithTeam struct {
	User db.User
	Team *db.Team
}
rows, err := pg.SelectAs[WithTeam](pool, db.Users, db.Teams).From(db.Users).
	LeftJoin(db.Teams, pg.EqCol(u.TeamID, db.Teams.ID)).All(ctx)
```

- A plain column goes to the field with its column name (snake case or the `db` tag). An expression must be named with `pg.As(e, "name")`.
- A whole table goes to the field whose type is that row struct, or a pointer to it. A pointer stays nil when a left join finds no row.
- `SelectAs` needs `From`. It also has `InnerJoin`, `LeftJoin`, `RightJoin`, `FullJoin`, `Where`, `GroupBy`, `Having`, `OrderBy`, `Distinct`, `DistinctOn`, `Limit`, `Offset`, `First`, `All`.

### Insert, update, delete

```go
row, err := pg.Insert(pool, u).Values(db.User{Email: "ada@x.com"}).ReturningOne(ctx) // identity and defaults filled in
rows, err := pg.Insert(pool, u).Values(a, b, c).Returning(ctx)                        // in input order
n, err := pg.Insert(pool, u).Values(a, b).Exec(ctx)                                    // rows written

pg.Insert(pool, u).Values(row).OnConflict(u.Email).DoUpdate(pg.SetExpr(u.Name, pg.Excluded(u.Name))).ReturningOne(ctx)
pg.Insert(pool, u).Values(row).OnConflict().DoNothing().ReturningOne(ctx) // pgx.ErrNoRows when skipped

n, err := pg.Update(pool, u).Set(pg.Set(u.Name, "Ada L."), pg.SetNull(u.TeamID)).Where(pg.Eq(u.ID, 1)).Exec(ctx)
rows, err = pg.Update(pool, u).Set(pg.SetExpr(u.Score, pg.Sql[int64]("? + 1", u.Score))).Where(cond).Returning(ctx)
n, err = pg.Delete(pool, u).Where(pg.Eq(u.ID, 1)).Exec(ctx)
rows, err = pg.Delete(pool, u).Where(cond).Returning(ctx)
```

- `Update` writes only the columns you `Set`, so partial updates are the normal case.
- `Update` and `Delete` refuse to run without `Where`. To touch every row, write `Where(pg.Sql[bool]("true"))`.
- `Insert` without `Values` is an error. Large inserts are split under PostgreSQL's 65535-parameter limit; when that takes several statements they share one transaction, so a failure writes nothing.
- `Insert` returns rows in input order (PostgreSQL does not formally promise this). For strict ordering, use `Batch` with one `Insert` per row.
- `Excluded(col)` is the value the insert tried to write, inside `DoUpdate`. `DoUpdateWhere(cond, sets...)` updates only when `cond` holds (the table's own columns are the existing row).
- `Update` and `Delete` also have `ReturningOne` (first affected row, `pgx.ErrNoRows` when none).
- `pg.Copy(ctx, pool, u, rows)` bulk loads with `COPY` (pool, `*pgx.Conn` or `pgx.Tx`). Zero identity and `default` fields are left to the database, all rows must agree on them, there is no `OnConflict`, and enum array columns are refused.
- `pg.IsUniqueViolation(err)` and `pg.IsForeignKeyViolation(err)` return the constraint name and whether the error is that violation.
- `OnConflict(cols...).Where(pg.Sql[bool]("NOT deleted"))` targets a partial unique index (literal SQL, no parameters); `OnConflictConstraint("name")` names a constraint.
- `Insert(...).FromSelect(query, columns...)` is `INSERT ... SELECT` into those columns (no `Values`; `OnConflict`, `Returning` work).
- `Update(...).From(tables...)` is `UPDATE ... FROM`; `Delete(...).Using(tables...)` is `DELETE ... USING`. Join conditions go in `Where`.

### Set operations, CTEs, batches, views

```go
mine := pg.Select(pool, u).Where(pg.Eq(u.TeamID, teamID))
admins := pg.Select(pool, u).Where(pg.Eq(u.Role, db.RoleAdmin))
both, err := pg.SetOf[db.User](pool, mine).Union(admins).OrderBy(pg.Out("name")).Limit(20).All(ctx)
```

- `SetOf[R](db, first)` then `Union`, `UnionAll`, `Intersect`, `Except`. Columns are read into `R` by name. `OrderBy(pg.Out("col"))` orders by an output column. Also `Limit`, `Offset`, `All`, `First`.
- A CTE names a query so that later queries read it as a table. The `WITH` clause is written ahead of each statement that uses it. Recursive CTEs are below:

```go
recent := pg.CTE[db.Post]("recent_posts", pg.Select(pool, p).Where(pg.Gt(p.Score, 3.0)))
score := pg.NewColumn[float64](recent, "score")
rows, err := pg.Select(pool, recent).Where(pg.Lt(score, 10.0)).All(ctx)
```

- `pg.Batch(stmt1, stmt2, ...).Exec(ctx, pool)` sends several Insert, Update, Delete or Select builders in one round trip and one transaction. It returns the rows affected per statement. A failure names the statement index and rolls the whole batch back.
- `pg.ViewSQL("name", query)` returns the `CREATE VIEW` text for a migration. It refuses queries with parameters, because views cannot take them.

- `pg.RecursiveCTE[R](name, base, step)` writes `WITH RECURSIVE`: `base` runs once, `step func(self *pg.Table[R]) pg.Setable[R]` runs on the rows found so far until none are found, and `self` is the handle to join with a table (`pg.NewColumn[T](self, "id")` for its columns). The result includes the base rows. `pg.RecursiveCTEUnion` uses `UNION`, which ends on cyclic data. Neither part may have `ORDER BY` or `LIMIT`; put those on the query that reads the CTE.

```go
tree := pg.RecursiveCTE[db.Category]("tree",
	pg.Select(pool, cats).Where(pg.Eq(cats.Name, "root")),
	func(self *pg.Table[db.Category]) pg.Setable[db.Category] {
		return pg.Select(pool, cats).InnerJoin(self, pg.EqCol(cats.ParentID, pg.NewColumn[int64](self, "id")))
	})
rows, err := pg.Select(pool, tree).OrderBy(pg.NewColumn[string](tree, "name")).All(ctx)
```

### Raw SQL

```go
rows, err := pg.Raw[Row](ctx, pool, "SELECT name, count(*) AS total FROM users WHERE id > $1 GROUP BY name", 10)
```

`Raw` uses PostgreSQL's own `$1` placeholders and scans by column name, so alias every expression. A result column with no field is an error.

## Relations

```go
Posts   []Post   `rel:"author_id"`                   // has many: posts.author_id = users.id
Profile *Profile `rel:"user_id"`                     // has one
Author  *User    `rel:"author_id"`                   // belongs to: this struct has author_id
Tags    []Tag    `rel:"post_tags(post_id,tag_id)"`   // many to many through post_tags
```

- The tag names the foreign key column. If this struct has that column, the field is the row it points to. Otherwise the other struct has it.
- Load with `With` on a query, or on rows you already have:

```go
users, err := pg.Select(pool, u).OrderBy(u.Name).With(
	u.Posts.Where(pg.Eq(p.Published, true)).OrderBy(pg.Desc(p.Score)).Limit(3).With(p.Tags).Columns(p.Title),
	u.Profile,
).All(ctx)

err = pg.Load(ctx, pool, posts, p.Author) // fills posts in place
```

- One query per relation covers all parents, never one per row. Dots nest: `.With(p.Tags)` inside a relation loads a level deeper.
- `Limit` applies per parent row. Without `OrderBy`, related rows come in primary key order.
- `Columns(...)` reads only those columns of the related rows, plus the primary key and any keys that relations of that struct need.
- A slice with nothing in it is empty, not nil. A NULL foreign key leaves the pointer nil.
- Relations are read-only: `Insert` and `Update` ignore `rel` fields. Set the foreign key on the child yourself.
- Matched keys compare by value across integer sizes, named types and NULL wrappers: an `int32` foreign key matches an `int64` primary key, and a `pgtype.Int8` matches an `int64`.
- A relation needs exactly one `pk` field on the side that is matched.
- `Where`, `OrderBy`, `Limit`, `Columns` and `With` return copies, so `u.Posts` can be reused.

## Transactions

weave has no transaction wrapper. Use pgx and pass the `pgx.Tx` as the database:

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

`pgx.BeginFunc` commits when the function returns nil and rolls back otherwise.

- `pg.Retry(ctx, pool, pgx.TxOptions{IsoLevel: pgx.Serializable}, fn)` is `BeginTxFunc` that reruns `fn` (5 attempts, backoff) on serialization failure `40001` or deadlock `40P01`; `fn` must be safe to rerun. It takes a pool or `*pgx.Conn`, not a `Tx`.
- `pg.AdvisoryLock(ctx, tx, key)` and `pg.TryAdvisoryLock(ctx, tx, key)` are transaction-level locks and refuse anything but a `pgx.Tx`; `pg.AdvisoryKey(name)` makes the key.
- `pg.Explain(ctx, db, q)` returns the plan of any built query; `pg.ExplainAnalyze` also runs it, so a write needs a `pgx.Tx` you roll back.

## Migrations and the schema package

`pg.Migrate(ctx, db, ms)` runs each pending migration in its own transaction, under a PostgreSQL advisory lock, and records it in `weave_migrations`. `pg.Rollback(ctx, db, ms, n)` runs the down files of the newest `n`. `pg.Applied(ctx, db)` lists applied versions. A `pg.Migration` is `{Version, Name, Up, Down string}`; it can be written in code instead of loaded from files.

Migration files: `NNNN_name.up.sql` with optional `NNNN_name.down.sql`. A file may hold several statements. A file that cannot run inside a transaction (`CREATE INDEX CONCURRENTLY`) starts with the line `-- weave:notx` and must hold exactly one statement (use `IF NOT EXISTS`): it runs without `BEGIN` under a session advisory lock, needs a `*pgxpool.Pool` or `*pgx.Conn`, and is recorded only after it succeeds. The marker is read per file, so the down file needs its own (`Migration.NoTx`, `DownNoTx` in code).

The `pg/schema` package does the same work from Go:

- `schema.Introspect(ctx, db, schemas...)` reads a live database into a `schema.Schema`: tables, columns, primary keys, unique constraints, checks, indexes (including partial and expression indexes), foreign keys and enums in the current schema. Views, materialized views, triggers and policies are not read into the schema; they are listed in `Unmanaged`.
- `schema.Diff(from, to, schema.Renames{})` returns a `Plan` with `SQL()`, `Statements`, `Warnings` and `Destructive()`.
- `schema.Push(ctx, db, s, allowDataLoss)` makes the database match `s` in one transaction under the schema lock. It returns `schema.ErrDataLoss` when the change drops data unless `allowDataLoss` is true. Push never guesses renames.
- `schema.Apply(ctx, db, plan)` runs a plan you already have.
- A generated package exposes `db.Schema`, so `schema.Push(ctx, pool, db.Schema, false)` builds the tables in a test database.

Things that go to hand-written SQL in a migration, not generated: removing or reordering enum values (weave writes a `-- weave:` comment and a warning), views, triggers and policies.

## The weave CLI

| Command | Does |
| --- | --- |
| `weave codegen [dir]` | writes `weave_gen.go` for the schema package |
| `weave generate -name x` | diffs the schema against the last snapshot; writes `NNNN_x.up.sql`, `.down.sql` and `meta/NNNN_snapshot.json`; asks about renames |
| `weave migrate` | applies pending migrations |
| `weave push [-force]` | makes the database match the schema directly; asks before dropping data, `-force` skips the question; also asks about renames; development only |
| `weave pull -package db` | reads the database and writes `schema.go`, `weave_gen.go` and `meta/0000_snapshot.json` as the baseline for `generate`; refuses to overwrite an existing `schema.go` |
| `weave check` | fails on snapshot and migration drift, two branches that both generated the next migration, or schema changes not in any migration; for CI |
| `weave up` | rewrites snapshots in the current format |

Flags: `-schema` (default `./db`), `-out` (default `./migrations`), `-url` (default `$DATABASE_URL`), `-schemas` (extra database schemas for `pull`), `-name`, `-force`, `-package`. A `weave.json` in the working directory sets the same values as keys `schema`, `out`, `url` and `schemas`.

## Key-value

### Stores

```go
s := memory.New()                                          // in process; pub/sub only within this object
s, err := bolt.Open("data/app.db")                         // one file, one process
s, err := redis.Open("redis://:pass@host:6379/0")          // Redis or Valkey, single node or sentinel
s, err := etcd.Open("etcd://host:2379/myapp")              // etcd; every key lives under myapp/; etcds:// is TLS
s, err := redis.OpenCluster("redis://host1:7000?addr=host2:7000&addr=host3:7000")
s := redis.New(goredisClient)                              // any goredis.UniversalClient, not a Ring
defer s.Close()
```

A bbolt file written by an older weave is refused with `weave: bolt file was written by an older weave; it cannot be read, export and re-import the keys`.

### kv.Store methods

Every store implements all of these. A `ttl` of 0 or less means no expiry.

- Strings: `Get` (returns `kv.ErrNotFound`), `GetMany(keys...)` (nil for missing), `Set(key, value, ttl)`, `SetNX` (bool: whether it was set; use for locks and dedupe), `Incr(key, by)`.
- Keys: `Delete(keys...)` (missing keys are fine), `Keys(prefix)` (sorted; loads all), `Expire(key, ttl)` (bool; false if missing), `TTL(key)` (-1 for none; `ErrNotFound` if missing), `Type(key)` (`string`, `hash`, `set`, `zset`, `list`, `stream` or `none`).
- Hashes: `HSet(key, map)`, `HGet(key, field)`, `HGetAll(key)`, `HDel(key, fields...)`.
- Sets: `SAdd`, `SRem`, `SMembers` (sorted), `SIsMember`.
- Sorted sets: `ZAdd(key, kv.ZMember{Member, Score}...)`, `ZRem`, `ZRange(key, start, stop, rev)`, `ZRangeByScore(key, min, max)`, `ZScore`.
- Lists: `LPush`, `RPush`, `LPop`, `RPop` (ErrNotFound when empty), `LRange`, `LLen`.
- Streams: `Append(key, fields) (id, err)`; IDs are `<unixms>-<seq>`, increasing. `Range(key, from, to, count)` takes `-` and `+` as bounds and returns `[]kv.Entry{ID, Fields}` oldest first; count 0 or less means no limit. `StreamLen(key)`, `Trim(key, maxLen)` (returns how many were removed).
- Consumer groups: `GroupCreate(key, group, startID)` (`"$"` = only new entries, `"0"` = from the start; creates the stream; `kv.ErrGroupExists` if present), `GroupRead(key, group, consumer, count)` (non-blocking; each entry goes to one consumer and becomes pending; `kv.ErrNoGroup` for a missing group or stream), `Ack(key, group, ids...)` (returns how many were pending; 0 for a missing group), `Pending(key, group)` (`[]kv.PendingEntry{ID, Consumer}`). No claiming. A stream with groups survives being trimmed empty.
- `Close()`.

Behaviour all stores share, like Redis: a key holding another type returns `kv.ErrWrongType`; an empty collection disappears; a write to a collection keeps its expiry; `Set` clears it. Returned bytes are copies.

### Typed keyspaces

Declare each keyspace once as a package variable. The key is the prefix plus the id; strings and `[]byte` are stored raw, everything else as JSON.

```go
var (
	Sessions = kv.NewModel[Session]("session:", kv.TTL(time.Hour))
	Profiles = kv.NewHash[string]("profile:")
	Tags     = kv.NewSet[string]("post-tags:")
	Board    = kv.NewSortedSet[string]("board:")
	Outbox   = kv.NewList[Email]("outbox:")
	Views    = kv.NewCounter("views:", kv.TTL(24*time.Hour))
)

err := Sessions.Set(ctx, s, "abc", sess)
sess, err := Sessions.Get(ctx, s, "abc")          // kv.ErrNotFound when missing
ok, err := Sessions.Insert(ctx, s, "abc", sess)   // only if absent
all, err := Sessions.All(ctx, s)                  // map[string]Session
err = Board.Add(ctx, s, "weekly", 42, "ada")      // score, member
top, err := Board.Range(ctx, s, "weekly", 0, 9, true) // []kv.Scored[V]{Value, Score}, highest first
n, err := Views.Incr(ctx, s, "post-7", 1)
```

| Keyspace | Methods (each takes `ctx, store, id`, then the arguments) |
| --- | --- |
| `Model[T]` | `Get`, `Set`, `Insert` (bool), `All`, `IDs` |
| `Hash[V]` | `Set(field, v)`, `SetMany(map)`, `Get(field)`, `All`, `Remove(fields...)` |
| `Set[V]` | `Add(vs...)`, `Remove(vs...)`, `Members`, `Has(v)` |
| `SortedSet[V]` | `Add(score, v)`, `Remove(vs...)`, `Range(start, stop, rev)`, `RangeByScore(min, max)`, `Score(v)` |
| `List[V]` | `Push` (back), `PushFront`, `Pop` (back), `PopFront`, `Range(start, stop)`, `Len` |
| `Counter` | `Incr(by)`, `Get` (0 when missing) |

Every keyspace also has `Key(id)`, `Delete(ids...)`, `Expire(id, ttl)` and `IDs`. `kv.TTL(d)` sets a `Model`'s expiry on each write. On collections and counters it is refreshed after each write, so it acts as a sliding expiry.

`kv.GetJSON[T](ctx, s, key)` and `kv.SetJSON(ctx, s, key, v, ttl)` work on any store for ad hoc values.

### Pub/sub

Pub/sub is `kv.Bus`, a separate interface that the stores implement (it is not part of `kv.Store`):

```go
bus := s.(kv.Bus)
sub, err := bus.Subscribe(ctx, "orders")
defer sub.Close()
n, err := bus.Publish(ctx, "orders", []byte("created")) // subscribers reached
msg := <-sub.Messages()                                // kv.Message{Channel, Payload}
```

`bus.PSubscribe(ctx, "orders.*", "user:[0-9]?")` follows every channel matching a glob (`*`, `?`, `[abc]`, `[a-z]`, `[^abc]`, `\` escape; bytewise, as Redis); `Message.Channel` is the actual channel.

Redis and Valkey deliver to every client. Memory, bbolt and etcd deliver only to subscribers of the same open store object (etcd has no publish and subscribe). A subscriber whose buffer is full misses the newest message, so a slow reader never blocks `Publish`. On a cluster, the count is the one node's view.

### Migrations

```go
var migrations = []kv.Migration{{
	Version: 1,
	Name:    "rename flag keys",
	Up:      func(ctx context.Context, s kv.Store) error { ... },
	Down:    func(ctx context.Context, s kv.Store) error { ... }, // needed only for Rollback
}}

err := kv.Migrate(ctx, s, migrations)
err = kv.Rollback(ctx, s, migrations, 1)
```

Applied versions live under the `weave:migrations` key. A run holds `weave:migrations:lock` (5-minute expiry), so replicas wait for each other. Key-value stores have no transactions: an `Up` that fails halfway keeps its writes and runs again on the next start, so make every `Up` safe to repeat.

### Limits

- `Keys`, `IDs` and `Model.All` load every matching key into memory; on Redis and Valkey, `Keys` walks the keyspace with `SCAN` (every master on a cluster). Use them for admin work and migrations, not per request.
- bbolt, etcd and memory rewrite a whole collection on each write. Fine for small ones, slow for a hash with millions of fields.
- bbolt and etcd keep expired keys until they are overwritten or deleted. They are never returned.
- etcd stores each key's value whole in one etcd key, and etcd refuses a request over its limit (1.5 MiB by default). Use a prefix in the URL on a shared cluster, because `Keys` reads everything under it. A write that races another on the same key is retried.
- A Redis `Ring` is not supported: `Keys` would only see one shard.

## Testing

- Key-value code: use `memory.New()`. No server, no cleanup.
- PostgreSQL: use a real database. Give each test its own schema via `search_path` (`cfg.ConnConfig.RuntimeParams["search_path"] = schema`), then build the tables with `pg.Migrate` or `schema.Push(ctx, pool, db.Schema, false)`, and drop the schema afterwards.
- Assert missing rows with `errors.Is(err, pgx.ErrNoRows)` (pg) and `errors.Is(err, kv.ErrNotFound)` (kv).
- weave's own tests read `WEAVE_POSTGRES_URL`, `WEAVE_REDIS_URL`, `WEAVE_VALKEY_URL`, `WEAVE_REDIS_CLUSTER_URL` and `WEAVE_ETCD_URL` and skip the backends whose variable is unset. Redis and Valkey databases are flushed by the tests, so use throwaway servers.

## Not supported

- Databases other than PostgreSQL for SQL.
- Saving relations or cascades in Go; hooks or callbacks; soft deletes; dirty tracking; query caching.
- A prepared-statement API (pgx caches statements already).
- Creating views from Go code (use `pg.ViewSQL` text in a migration).
- Claiming or auto-claiming stream entries from another consumer, blocking reads, Lua, and `Ring`. For those, keep your own go-redis client next to the store.
