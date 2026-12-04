package kv

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"
)

type Migration struct {
	Version int64
	Name    string
	Up      func(ctx context.Context, s Store) error
	Down    func(ctx context.Context, s Store) error
}

const (
	stateKey = "weave:migrations"
	lockKey  = "weave:migrations:lock"
	// shortcut: a run longer than lockTTL can overlap with another runner, raise it if migrations rewrite huge keyspaces.
	lockTTL = 5 * time.Minute
)

// Migrate runs every Up not yet recorded, in version order. A key-value store has no transactions, so an Up that fails
// halfway leaves its partial writes behind: write each Up so that running it again is safe.
func Migrate(ctx context.Context, s Store, ms []Migration) error {
	if err := checkMigrations(ms); err != nil {
		return err
	}
	ms = slices.Clone(ms)
	slices.SortFunc(ms, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
	return withLock(ctx, s, func(applied []int64) error {
		for _, m := range ms {
			if slices.Contains(applied, m.Version) {
				continue
			}
			if err := m.Up(ctx, s); err != nil {
				return fmt.Errorf("weave: migration %d %s: %w", m.Version, m.Name, err)
			}
			applied = append(applied, m.Version)
			if err := SetJSON(ctx, s, stateKey, applied, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

func Rollback(ctx context.Context, s Store, ms []Migration, steps int) error {
	if err := checkMigrations(ms); err != nil {
		return err
	}
	return withLock(ctx, s, func(applied []int64) error {
		for ; steps > 0 && len(applied) > 0; steps-- {
			v := slices.Max(applied)
			i := slices.IndexFunc(ms, func(m Migration) bool { return m.Version == v })
			if i < 0 || ms[i].Down == nil {
				return fmt.Errorf("weave: migration %d has no down migration", v)
			}
			if err := ms[i].Down(ctx, s); err != nil {
				return fmt.Errorf("weave: rolling back migration %d %s: %w", v, ms[i].Name, err)
			}
			applied = slices.DeleteFunc(applied, func(a int64) bool { return a == v })
			if err := SetJSON(ctx, s, stateKey, applied, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

func withLock(ctx context.Context, s Store, run func(applied []int64) error) error {
	token := []byte(rand.Text())
	for {
		ok, err := s.SetNX(ctx, lockKey, token, lockTTL)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer func() {
		ctx := context.WithoutCancel(ctx)
		if cur, err := s.Get(ctx, lockKey); err == nil && string(cur) == string(token) {
			s.Delete(ctx, lockKey)
		}
	}()
	applied, err := GetJSON[[]int64](ctx, s, stateKey)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return run(applied)
}

func checkMigrations(ms []Migration) error {
	seen := map[int64]bool{}
	for _, m := range ms {
		switch {
		case m.Version <= 0:
			return fmt.Errorf("weave: migration %q needs a positive version", m.Name)
		case seen[m.Version]:
			return fmt.Errorf("weave: migration version %d appears twice", m.Version)
		case m.Up == nil:
			return fmt.Errorf("weave: migration %d has no up migration", m.Version)
		}
		seen[m.Version] = true
	}
	return nil
}
