package kv_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/swiftlylabs/weave/kv"
)

func b(s string) []byte { return []byte(s) }

func strs(bs [][]byte) string {
	out := make([]string, len(bs))
	for i, x := range bs {
		out[i] = string(x)
	}
	return strings.Join(out, ",")
}

func zstr(ms []kv.ZMember) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = string(m.Member)
	}
	return strings.Join(out, ",")
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetManyExpireTTL(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.Set(ctx, "a", b("1"), 0))
		ok(t, s.HSet(ctx, "h", map[string][]byte{"f": b("v")}))
		got, err := s.GetMany(ctx, "a", "missing", "h")
		if err != nil || string(got[0]) != "1" || got[1] != nil || got[2] != nil {
			t.Fatalf("GetMany: %q %v", got, err)
		}
		if d, err := s.TTL(ctx, "a"); err != nil || d != -1 {
			t.Fatalf("no expiry is -1: %v %v", d, err)
		}
		if _, err := s.TTL(ctx, "missing"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("TTL of a missing key: %v", err)
		}
		if set, err := s.Expire(ctx, "missing", time.Hour); set || err != nil {
			t.Fatalf("Expire on a missing key: %v %v", set, err)
		}
		if set, err := s.Expire(ctx, "a", time.Hour); !set || err != nil {
			t.Fatalf("Expire: %v %v", set, err)
		}
		if d, _ := s.TTL(ctx, "a"); d <= 59*time.Minute || d > time.Hour {
			t.Fatalf("TTL after Expire: %v", d)
		}
		if set, err := s.Expire(ctx, "a", 0); !set || err != nil {
			t.Fatalf("Expire 0 persists: %v %v", set, err)
		}
		if d, _ := s.TTL(ctx, "a"); d != -1 {
			t.Fatalf("persisted: %v", d)
		}
		if set, _ := s.Expire(ctx, "a", 0); !set {
			t.Fatal("persisting a key without expiry still finds it")
		}
	})
}

func TestIncr(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		if n, err := s.Incr(ctx, "n", 2); n != 2 || err != nil {
			t.Fatalf("a missing counter starts at 0: %d %v", n, err)
		}
		if n, _ := s.Incr(ctx, "n", -5); n != -3 {
			t.Fatalf("negative steps: %d", n)
		}
		if v, _ := s.Get(ctx, "n"); string(v) != "-3" {
			t.Fatalf("stored as a decimal string: %q", v)
		}
		s.Expire(ctx, "n", time.Hour)
		s.Incr(ctx, "n", 1)
		if d, _ := s.TTL(ctx, "n"); d <= 0 {
			t.Fatalf("Incr keeps the expiry: %v", d)
		}
		s.Set(ctx, "x", b("abc"), 0)
		if _, err := s.Incr(ctx, "x", 1); err == nil {
			t.Fatal("a non-integer value is an error")
		}
	})
}

func TestHash(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.HSet(ctx, "h", map[string][]byte{"a": b("1"), "b": b("2")}))
		ok(t, s.HSet(ctx, "h", map[string][]byte{"b": b("3")}))
		if v, err := s.HGet(ctx, "h", "b"); string(v) != "3" || err != nil {
			t.Fatalf("HGet: %q %v", v, err)
		}
		if _, err := s.HGet(ctx, "h", "zz"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("missing field: %v", err)
		}
		if _, err := s.HGet(ctx, "none", "a"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("missing key: %v", err)
		}
		all, err := s.HGetAll(ctx, "h")
		if err != nil || len(all) != 2 || string(all["a"]) != "1" {
			t.Fatalf("HGetAll: %q %v", all, err)
		}
		if all, err := s.HGetAll(ctx, "none"); err != nil || all == nil || len(all) != 0 {
			t.Fatalf("HGetAll of a missing key is an empty map: %v %v", all, err)
		}
		ok(t, s.HDel(ctx, "h", "a", "b", "zz"))
		if keys := mustKeys(t, s, ""); len(keys) != 0 {
			t.Fatalf("an empty hash disappears: %v", keys)
		}
	})
}

func TestSets(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.SAdd(ctx, "s", b("c"), b("a"), b("b"), b("a")))
		if m, err := s.SMembers(ctx, "s"); strs(m) != "a,b,c" || err != nil {
			t.Fatalf("members are unique and sorted: %q %v", m, err)
		}
		if in, _ := s.SIsMember(ctx, "s", b("b")); !in {
			t.Fatal("b is a member")
		}
		if in, _ := s.SIsMember(ctx, "none", b("b")); in {
			t.Fatal("a missing set has no members")
		}
		if m, err := s.SMembers(ctx, "none"); len(m) != 0 || err != nil {
			t.Fatalf("missing: %q %v", m, err)
		}
		ok(t, s.SRem(ctx, "s", b("a"), b("b"), b("c")))
		if keys := mustKeys(t, s, ""); len(keys) != 0 {
			t.Fatalf("an empty set disappears: %v", keys)
		}
	})
}

func TestSortedSets(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.ZAdd(ctx, "z", kv.ZMember{Member: b("b"), Score: 1}, kv.ZMember{Member: b("a"), Score: 1}, kv.ZMember{Member: b("c"), Score: 2}, kv.ZMember{Member: b("d"), Score: 0}))
		for _, c := range []struct {
			start, stop int64
			rev         bool
			want        string
		}{
			{0, -1, false, "d,a,b,c"},
			{0, -1, true, "c,b,a,d"},
			{1, 2, false, "a,b"},
			{-2, -1, false, "b,c"},
			{0, 0, true, "c"},
			{-100, 1, false, "d,a"},
			{10, 20, false, ""},
			{2, 1, false, ""},
		} {
			got, err := s.ZRange(ctx, "z", c.start, c.stop, c.rev)
			if err != nil || zstr(got) != c.want {
				t.Errorf("ZRange %d %d rev=%v: %q %v, want %q", c.start, c.stop, c.rev, zstr(got), err, c.want)
			}
		}
		if got, _ := s.ZRangeByScore(ctx, "z", 1, 1); zstr(got) != "a,b" || got[0].Score != 1 {
			t.Fatalf("by score, ties by member: %+v", got)
		}
		if got, _ := s.ZRangeByScore(ctx, "z", math.Inf(-1), math.Inf(1)); zstr(got) != "d,a,b,c" {
			t.Fatalf("infinite bounds: %q", zstr(got))
		}
		ok(t, s.ZAdd(ctx, "z", kv.ZMember{Member: b("d"), Score: 9.5}))
		if sc, err := s.ZScore(ctx, "z", b("d")); sc != 9.5 || err != nil {
			t.Fatalf("ZAdd updates the score: %v %v", sc, err)
		}
		if _, err := s.ZScore(ctx, "z", b("zz")); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("missing member: %v", err)
		}
		if got, err := s.ZRange(ctx, "none", 0, -1, false); len(got) != 0 || err != nil {
			t.Fatalf("missing key: %v %v", got, err)
		}
		ok(t, s.ZRem(ctx, "z", b("a"), b("b"), b("c"), b("d")))
		if keys := mustKeys(t, s, ""); len(keys) != 0 {
			t.Fatalf("an empty sorted set disappears: %v", keys)
		}
	})
}

func TestLists(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.RPush(ctx, "l", b("a"), b("b")))
		ok(t, s.LPush(ctx, "l", b("x"), b("y")))
		if l, _ := s.LRange(ctx, "l", 0, -1); strs(l) != "y,x,a,b" {
			t.Fatalf("LPush puts the last value first: %q", strs(l))
		}
		if l, _ := s.LRange(ctx, "l", -2, -1); strs(l) != "a,b" {
			t.Fatalf("negative range: %q", strs(l))
		}
		if l, _ := s.LRange(ctx, "l", 3, 99); strs(l) != "b" {
			t.Fatalf("clamped range: %q", strs(l))
		}
		if n, _ := s.LLen(ctx, "l"); n != 4 {
			t.Fatalf("LLen %d", n)
		}
		if v, _ := s.LPop(ctx, "l"); string(v) != "y" {
			t.Fatalf("LPop %q", v)
		}
		if v, _ := s.RPop(ctx, "l"); string(v) != "b" {
			t.Fatalf("RPop %q", v)
		}
		s.LPop(ctx, "l")
		s.LPop(ctx, "l")
		if _, err := s.LPop(ctx, "l"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("popping an empty list: %v", err)
		}
		if n, err := s.LLen(ctx, "l"); n != 0 || err != nil {
			t.Fatalf("missing list: %d %v", n, err)
		}
		if keys := mustKeys(t, s, ""); len(keys) != 0 {
			t.Fatalf("an empty list disappears: %v", keys)
		}
	})
}

func TestWrongType(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		s.Set(ctx, "str", b("x"), 0)
		s.HSet(ctx, "hash", map[string][]byte{"f": b("v")})
		for name, err := range map[string]error{
			"HSet":     s.HSet(ctx, "str", map[string][]byte{"f": b("v")}),
			"SAdd":     s.SAdd(ctx, "str", b("m")),
			"ZAdd":     s.ZAdd(ctx, "str", kv.ZMember{Member: b("m")}),
			"LPush":    s.LPush(ctx, "str", b("v")),
			"HDel":     s.HDel(ctx, "str", "f"),
			"Get":      second(s.Get(ctx, "hash")),
			"Incr":     second(s.Incr(ctx, "hash", 1)),
			"HGetAll":  second(s.HGetAll(ctx, "str")),
			"SMembers": second(s.SMembers(ctx, "hash")),
			"ZRange":   second(s.ZRange(ctx, "hash", 0, -1, false)),
			"LRange":   second(s.LRange(ctx, "hash", 0, -1)),
			"LPop":     second(s.LPop(ctx, "hash")),
		} {
			if !errors.Is(err, kv.ErrWrongType) {
				t.Errorf("%s on the wrong type: %v", name, err)
			}
		}
		if v, _ := s.Get(ctx, "str"); string(v) != "x" {
			t.Fatal("a failed write leaves the value alone")
		}
		ok(t, s.Set(ctx, "hash", b("now a string"), 0))
		if v, _ := s.Get(ctx, "hash"); string(v) != "now a string" {
			t.Fatal("Set replaces a value of any type")
		}
	})
}

func second[T any](_ T, err error) error { return err }

func TestCollectionExpiry(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		s.HSet(ctx, "h", map[string][]byte{"a": b("1")})
		s.Expire(ctx, "h", time.Hour)
		s.HSet(ctx, "h", map[string][]byte{"b": b("2")})
		if d, _ := s.TTL(ctx, "h"); d <= 0 {
			t.Fatalf("writing to a collection keeps its expiry: %v", d)
		}
		s.Set(ctx, "k", b("v"), time.Hour)
		s.Set(ctx, "k", b("v"), 0)
		if d, _ := s.TTL(ctx, "k"); d != -1 {
			t.Fatalf("Set clears the expiry: %v", d)
		}

		s.RPush(ctx, "l", b("a"))
		s.Expire(ctx, "l", 50*time.Millisecond)
		time.Sleep(120 * time.Millisecond)
		if n, _ := s.LLen(ctx, "l"); n != 0 {
			t.Fatal("an expired list is empty")
		}
		if keys := mustKeys(t, s, ""); !slices.Equal(keys, []string{"h", "k"}) {
			t.Fatalf("Keys skips expired collections: %v", keys)
		}
		s.RPush(ctx, "l", b("b"))
		if l, _ := s.LRange(ctx, "l", 0, -1); strs(l) != "b" {
			t.Fatalf("pushing to an expired list starts a new one: %q", strs(l))
		}
		if d, _ := s.TTL(ctx, "l"); d != -1 {
			t.Fatalf("the new list has no expiry: %v", d)
		}
	})
}

func TestCollectionValuesAreCopied(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		in := b("abc")
		s.HSet(ctx, "h", map[string][]byte{"f": in})
		s.RPush(ctx, "l", in)
		in[0] = 'x'
		v, _ := s.HGet(ctx, "h", "f")
		v[1] = 'y'
		l, _ := s.LRange(ctx, "l", 0, -1)
		l[0][1] = 'y'
		if v, _ := s.HGet(ctx, "h", "f"); string(v) != "abc" {
			t.Fatalf("hash values are copied: %q", v)
		}
		if l, _ := s.LRange(ctx, "l", 0, -1); strs(l) != "abc" {
			t.Fatalf("list values are copied: %q", strs(l))
		}
	})
}
