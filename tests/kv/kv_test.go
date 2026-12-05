package kv_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/internal/emu"
	"github.com/swiftlylabs/weave/kv/bolt"
	"github.com/swiftlylabs/weave/kv/etcd"
	"github.com/swiftlylabs/weave/kv/memory"
	"github.com/swiftlylabs/weave/kv/redis"
)

func server[S kv.Store](open func(string) (S, error)) func(string) (kv.Store, error) {
	return func(url string) (kv.Store, error) {
		s, err := open(url)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}

func stores(t *testing.T, fn func(t *testing.T, s kv.Store)) {
	t.Run("memory", func(t *testing.T) { fn(t, memory.New()) })
	t.Run("replay", func(t *testing.T) { fn(t, replayStore{emu.New(newReplay()), emu.NewHub()}) })
	t.Run("bolt", func(t *testing.T) {
		s, err := bolt.Open(filepath.Join(t.TempDir(), "kv.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		fn(t, s)
	})
	for _, srv := range []struct {
		name, env string
		open      func(string) (kv.Store, error)
	}{
		{"redis", "WEAVE_REDIS_URL", server(redis.Open)},
		{"valkey", "WEAVE_VALKEY_URL", server(redis.Open)},
		{"redis-cluster", "WEAVE_REDIS_CLUSTER_URL", server(redis.OpenCluster)},
		{"etcd", "WEAVE_ETCD_URL", server(etcd.Open)},
	} {
		t.Run(srv.name, func(t *testing.T) {
			url := os.Getenv(srv.env)
			if url == "" {
				t.Skip(srv.env + " is not set")
			}
			s, err := srv.open(url)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			if err := s.Delete(context.Background(), mustKeys(t, s, "")...); err != nil {
				t.Fatal(err)
			}
			fn(t, s)
		})
	}
}

func mustKeys(t *testing.T, s kv.Store, prefix string) []string {
	t.Helper()
	keys, err := s.Keys(context.Background(), prefix)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestGetSetDelete(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		if _, err := s.Get(ctx, "missing"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("a missing key is ErrNotFound: %v", err)
		}
		s.Set(ctx, "a", []byte("1"), 0)
		s.Set(ctx, "a", []byte("2"), 0)
		s.Set(ctx, "b", []byte{}, 0)
		if v, err := s.Get(ctx, "a"); err != nil || string(v) != "2" {
			t.Fatalf("Set overwrites: %q %v", v, err)
		}
		if v, err := s.Get(ctx, "b"); err != nil || len(v) != 0 {
			t.Fatalf("an empty value is stored: %q %v", v, err)
		}
		if err := s.Delete(ctx, "a", "b", "never"); err != nil {
			t.Fatalf("deleting a missing key is fine: %v", err)
		}
		if keys := mustKeys(t, s, ""); len(keys) != 0 {
			t.Fatalf("everything is deleted: %v", keys)
		}
	})
}

func TestValuesAreCopied(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		in := []byte("abc")
		s.Set(ctx, "k", in, 0)
		in[0] = 'x'
		out, _ := s.Get(ctx, "k")
		out[1] = 'y'
		if v, _ := s.Get(ctx, "k"); string(v) != "abc" {
			t.Fatalf("callers can not change stored bytes: %q", v)
		}
	})
}

func TestTTL(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		s.Set(ctx, "short", []byte("x"), 300*time.Millisecond)
		s.Set(ctx, "forever", []byte("x"), 0)
		s.Set(ctx, "negative", []byte("x"), -time.Second)
		if ok, _ := s.SetNX(ctx, "short", []byte("y"), 0); ok {
			t.Fatal("SetNX does not replace a live key")
		}
		time.Sleep(450 * time.Millisecond)
		if _, err := s.Get(ctx, "short"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("an expired key is gone: %v", err)
		}
		if keys := mustKeys(t, s, ""); !slices.Equal(keys, []string{"forever", "negative"}) {
			t.Fatalf("Keys skips expired keys, a negative ttl never expires: %v", keys)
		}
		if ok, err := s.SetNX(ctx, "short", []byte("y"), 0); !ok || err != nil {
			t.Fatalf("SetNX takes an expired key: %v %v", ok, err)
		}
	})
}

func TestKeysPrefix(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		for _, k := range []string{"user:2", "user:1", "users", "u*:1", "u*x", "team:1"} {
			s.Set(ctx, k, []byte("x"), 0)
		}
		if keys := mustKeys(t, s, "user:"); !slices.Equal(keys, []string{"user:1", "user:2"}) {
			t.Fatalf("prefix match, sorted: %v", keys)
		}
		if keys := mustKeys(t, s, "u*"); !slices.Equal(keys, []string{"u*:1", "u*x"}) {
			t.Fatalf("glob characters in a prefix are literal: %v", keys)
		}
	})
}

func TestJSON(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		type session struct {
			User  string
			Roles []string
		}
		if err := kv.SetJSON(ctx, s, "s", session{"ada", []string{"admin"}}, 0); err != nil {
			t.Fatal(err)
		}
		got, err := kv.GetJSON[session](ctx, s, "s")
		if err != nil || got.User != "ada" || !slices.Equal(got.Roles, []string{"admin"}) {
			t.Fatalf("round trip: %+v %v", got, err)
		}
		if _, err := kv.GetJSON[session](ctx, s, "none"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
	})
}

func TestBoltPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	ctx := context.Background()
	s, err := bolt.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Set(ctx, "k", []byte("v"), 0)
	s.Close()
	if s, err = bolt.Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.Get(ctx, "k"); err != nil || string(v) != "v" {
		t.Fatalf("data survives a reopen: %q %v", v, err)
	}
}
