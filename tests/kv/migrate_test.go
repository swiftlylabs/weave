package kv_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/memory"
)

func setKey(key string) func(context.Context, kv.Store) error {
	return func(ctx context.Context, s kv.Store) error { return s.Set(ctx, key, []byte("x"), 0) }
}

func delKey(key string) func(context.Context, kv.Store) error {
	return func(ctx context.Context, s kv.Store) error { return s.Delete(ctx, key) }
}

func TestMigrateAndRollback(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		var order []int64
		step := func(v int64) kv.Migration {
			return kv.Migration{Version: v, Name: "step", Up: func(ctx context.Context, s kv.Store) error {
				order = append(order, v)
				return setKey("m"+string(rune('0'+v)))(ctx, s)
			}, Down: delKey("m" + string(rune('0'+v)))}
		}
		ms := []kv.Migration{step(2), step(1), step(3)}
		if err := kv.Migrate(ctx, s, ms); err != nil {
			t.Fatal(err)
		}
		if err := kv.Migrate(ctx, s, ms); err != nil {
			t.Fatal(err)
		}
		if len(order) != 3 || order[0] != 1 || order[2] != 3 {
			t.Fatalf("each migration runs once, in version order: %v", order)
		}
		if err := kv.Rollback(ctx, s, ms, 2); err != nil {
			t.Fatal(err)
		}
		if keys := mustKeys(t, s, "m"); len(keys) != 1 || keys[0] != "m1" {
			t.Fatalf("rollback undoes the newest two: %v", keys)
		}
		if err := kv.Migrate(ctx, s, ms); err != nil || len(order) != 5 {
			t.Fatalf("rolled back migrations run again: %v %v", order, err)
		}
		if keys := mustKeys(t, s, "weave:migrations:lock"); len(keys) != 0 {
			t.Fatalf("the lock is released: %v", keys)
		}
	})
}

func TestMigrateStopsAtFailure(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	boom := errors.New("boom")
	ms := []kv.Migration{
		{Version: 1, Up: setKey("a")},
		{Version: 2, Name: "bad", Up: func(context.Context, kv.Store) error { return boom }},
		{Version: 3, Up: setKey("c")},
	}
	if err := kv.Migrate(ctx, s, ms); !errors.Is(err, boom) || !strings.Contains(err.Error(), "migration 2 bad") {
		t.Fatalf("the failure names the migration: %v", err)
	}
	if _, err := s.Get(ctx, "c"); !errors.Is(err, kv.ErrNotFound) {
		t.Fatal("later migrations do not run")
	}
	ms[1].Up = setKey("b")
	if err := kv.Migrate(ctx, s, ms); err != nil {
		t.Fatal(err)
	}
	if keys := mustKeys(t, s, ""); strings.Join(keys, ",") != "a,b,c,weave:migrations" {
		t.Fatalf("the fixed migration and the rest run: %v", keys)
	}
}

func TestMigrateConcurrentRunnersApplyOnce(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		var runs atomic.Int32
		ms := []kv.Migration{{Version: 1, Up: func(context.Context, kv.Store) error { runs.Add(1); return nil }}}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := kv.Migrate(context.Background(), s, ms); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if runs.Load() != 1 {
			t.Fatalf("ran %d times", runs.Load())
		}
	})
}

func TestMigrationValidation(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	for name, ms := range map[string][]kv.Migration{
		"positive version": {{Version: 0, Up: setKey("a")}},
		"appears twice":    {{Version: 1, Up: setKey("a")}, {Version: 1, Up: setKey("b")}},
		"no up migration":  {{Version: 1}},
	} {
		if err := kv.Migrate(ctx, s, ms); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	kv.Migrate(ctx, s, []kv.Migration{{Version: 1, Up: setKey("a")}})
	if err := kv.Rollback(ctx, s, []kv.Migration{{Version: 1, Up: setKey("a")}}, 1); err == nil || !strings.Contains(err.Error(), "no down migration") {
		t.Fatalf("rolling back without Down fails: %v", err)
	}
}
