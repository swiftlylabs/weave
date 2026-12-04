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
	"github.com/swiftlylabs/weave/pg/schema"
)

type Migration struct {
	Version int64
	Name    string
	Up      string
	Down    string
}

const migrationTable = `CREATE TABLE IF NOT EXISTS weave_migrations (
	version bigint PRIMARY KEY,
	name text NOT NULL,
	applied_at timestamptz NOT NULL DEFAULT now()
)`

// LoadMigrations reads <version>_<name>.up.sql and optional .down.sql files; other files and directories (such as
// the meta directory of snapshots) are skipped.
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
		slot := &m.Down
		if up {
			slot = &m.Up
		}
		if *slot != "" {
			return nil, fmt.Errorf("weave: migration file %q is a duplicate", file)
		}
		*slot = string(body)
	}
	out := make([]Migration, 0, len(byVersion))
	for _, v := range slices.Sorted(maps.Keys(byVersion)) {
		out = append(out, *byVersion[v])
	}
	return out, checkMigrations(out)
}

// Migrate applies every migration not yet in weave_migrations, in version order, each in its own transaction
// under the schema advisory lock, so replicas starting together apply each one once.
func Migrate(ctx context.Context, db DB, ms []Migration) error {
	if err := checkMigrations(ms); err != nil {
		return err
	}
	ms = slices.Clone(ms)
	slices.SortFunc(ms, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	for _, m := range ms {
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			if err := lockMigrations(ctx, tx); err != nil {
				return err
			}
			var done bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM weave_migrations WHERE version = $1)", m.Version).Scan(&done); err != nil || done {
				return err
			}
			if _, err := tx.Exec(ctx, m.Up); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO weave_migrations (version, name) VALUES ($1, $2)", m.Version, m.Name)
			return err
		})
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
		rolled := false
		err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			if err := lockMigrations(ctx, tx); err != nil {
				return err
			}
			var v int64
			err := tx.QueryRow(ctx, "SELECT version FROM weave_migrations ORDER BY version DESC LIMIT 1").Scan(&v)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			i := slices.IndexFunc(ms, func(m Migration) bool { return m.Version == v })
			if i < 0 || ms[i].Down == "" {
				return fmt.Errorf("weave: migration %d has no down migration", v)
			}
			if _, err := tx.Exec(ctx, ms[i].Down); err != nil {
				return fmt.Errorf("weave: rolling back migration %d %s: %w", v, ms[i].Name, err)
			}
			_, err = tx.Exec(ctx, "DELETE FROM weave_migrations WHERE version = $1", v)
			rolled = err == nil
			return err
		})
		if err != nil || !rolled {
			return err
		}
	}
	return nil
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
