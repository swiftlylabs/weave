package pg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/swiftlylabs/weave/pg/schema"
)

type Migration struct {
	Version  int64
	Name     string
	Up       string
	Down     string
	NoTx     bool
	DownNoTx bool
}

const noTxMarker = "-- weave:notx"

func hasNoTx(body string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	return strings.TrimSpace(first) == noTxMarker
}

const migrationTable = `CREATE TABLE IF NOT EXISTS weave_migrations (
	version bigint PRIMARY KEY,
	name text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
)`

func LoadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	byVersion := map[int64]*Migration{}
	for _, e := range entries {
		file := e.Name()
		base, up := strings.CutSuffix(file, ".up.sql")
		if !up {
			var down bool
			if base, down = strings.CutSuffix(file, ".down.sql"); !down {
				continue
			}
		}
		ver, name, _ := strings.Cut(base, "_")
		v, err := strconv.ParseInt(ver, 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("weave: migration file %q must start with a positive version number", file)
		}
		body, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		m := byVersion[v]
		if m == nil {
			m = &Migration{Version: v, Name: name}
			byVersion[v] = m
		}
		if m.Name != name {
			return nil, fmt.Errorf("weave: migration %d has two names, %q and %q", v, m.Name, name)
		}
		slot, noTx := &m.Down, &m.DownNoTx
		if up {
			slot, noTx = &m.Up, &m.NoTx
		}
		if *slot != "" {
			return nil, fmt.Errorf("weave: migration file %q is a duplicate", file)
		}
		*slot, *noTx = string(body), hasNoTx(string(body))
	}
	out := make([]Migration, 0, len(byVersion))
	for _, v := range slices.Sorted(maps.Keys(byVersion)) {
		out = append(out, *byVersion[v])
	}
	return out, checkMigrations(out)
}

func Migrate(ctx context.Context, db DB, ms []Migration) error {
	if err := checkMigrations(ms); err != nil {
		return err
	}
	ms = slices.Clone(ms)
	slices.SortFunc(ms, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	for _, m := range ms {
		apply := func(q DB) error {
			var done bool
			if err := q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM weave_migrations WHERE version = $1)", m.Version).Scan(&done); err != nil || done {
				return err
			}
			if _, err := q.Exec(ctx, m.Up); err != nil {
				return err
			}
			_, err := q.Exec(ctx, "INSERT INTO weave_migrations (version, name) VALUES ($1, $2)", m.Version, m.Name)
			return err
		}
		var err error
		if m.NoTx {
			err = withSessionLock(ctx, db, func(c *pgx.Conn) error { return apply(c) })
		} else {
			err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
				if err := lockMigrations(ctx, tx); err != nil {
					return err
				}
				return apply(tx)
			})
		}
		if err != nil {
			return fmt.Errorf("weave: migration %d %s: %w", m.Version, m.Name, err)
		}
	}
	return nil
}

func Rollback(ctx context.Context, db DB, ms []Migration, steps int) error {
	if err := checkMigrations(ms); err != nil {
		return err
	}
	for range steps {
		rolled, err := rollbackOne(ctx, db, ms)
		if err != nil || !rolled {
			return err
		}
	}
	return nil
}

func rollbackOne(ctx context.Context, db DB, ms []Migration) (bool, error) {
	applied, err := Applied(ctx, db)
	if err != nil || len(applied) == 0 {
		return false, err
	}
	latest := applied[len(applied)-1]
	i := slices.IndexFunc(ms, func(m Migration) bool { return m.Version == latest })
	if i < 0 || ms[i].Down == "" {
		return false, fmt.Errorf("weave: migration %d has no down migration", latest)
	}
	down := ms[i]
	step := func(q DB) (bool, error) {
		var v int64
		err := q.QueryRow(ctx, "SELECT version FROM weave_migrations ORDER BY version DESC LIMIT 1").Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if v != down.Version {
			return false, fmt.Errorf("weave: migration %d was changed by another process while rolling back; run it again", down.Version)
		}
		if _, err := q.Exec(ctx, down.Down); err != nil {
			return false, fmt.Errorf("weave: rolling back migration %d %s: %w", v, down.Name, err)
		}
		_, err = q.Exec(ctx, "DELETE FROM weave_migrations WHERE version = $1", v)
		return err == nil, err
	}
	var rolled bool
	if down.DownNoTx {
		err = withSessionLock(ctx, db, func(c *pgx.Conn) (e error) { rolled, e = step(c); return })
	} else {
		err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (e error) {
			if e = lockMigrations(ctx, tx); e != nil {
				return
			}
			rolled, e = step(tx)
			return
		})
	}
	return rolled && err == nil, err
}

func Applied(ctx context.Context, db DB) ([]int64, error) {
	var exists bool
	if err := db.QueryRow(ctx, "SELECT to_regclass('weave_migrations') IS NOT NULL").Scan(&exists); err != nil || !exists {
		return []int64{}, err
	}
	rows, err := db.Query(ctx, "SELECT version FROM weave_migrations ORDER BY version")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func lockMigrations(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(schema.Lock)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, migrationTable)
	return err
}

func withSessionLock(ctx context.Context, db DB, fn func(c *pgx.Conn) error) error {
	var c *pgx.Conn
	switch d := db.(type) {
	case *pgxpool.Pool:
		pc, err := d.Acquire(ctx)
		if err != nil {
			return err
		}
		defer pc.Release()
		c = pc.Conn()
	case *pgx.Conn:
		c = d
	default:
		return errors.New("weave: a -- weave:notx migration needs a *pgxpool.Pool or *pgx.Conn, not a transaction")
	}
	if _, err := c.Exec(ctx, "SELECT pg_advisory_lock($1)", int64(schema.Lock)); err != nil {
		return err
	}
	defer func() {
		bg := context.WithoutCancel(ctx)
		if _, err := c.Exec(bg, "SELECT pg_advisory_unlock($1)", int64(schema.Lock)); err != nil {
			c.Close(bg)
		}
	}()
	if _, err := c.Exec(ctx, migrationTable); err != nil {
		return err
	}
	return fn(c)
}

func checkMigrations(ms []Migration) error {
	seen := map[int64]bool{}
	for _, m := range ms {
		switch {
		case m.Version <= 0:
			return fmt.Errorf("weave: migration %q needs a positive version", m.Name)
		case seen[m.Version]:
			return fmt.Errorf("weave: migration version %d appears twice", m.Version)
		case strings.TrimSpace(m.Up) == "":
			return fmt.Errorf("weave: migration %d has no up migration", m.Version)
		}
		seen[m.Version] = true
	}
	return nil
}
