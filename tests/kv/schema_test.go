package kv_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/swiftlylabs/weave/kv"
)

type session struct {
	User  string   `json:"user"`
	Roles []string `json:"roles"`
}

type job struct {
	ID int `json:"id"`
}

var (
	sessions = kv.NewModel[session]("session:", kv.TTL(time.Hour))
	names    = kv.NewModel[string]("name:")
	profiles = kv.NewHash[int]("profile:")
	tags     = kv.NewSet[string]("tags:")
	board    = kv.NewSortedSet[string]("board:")
	queue    = kv.NewList[job]("queue:")
	views    = kv.NewCounter("views:", kv.TTL(time.Hour))
)

func TestModel(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, sessions.Set(ctx, s, "a", session{"ada", []string{"admin"}}))
		if got, err := sessions.Get(ctx, s, "a"); err != nil || got.User != "ada" || got.Roles[0] != "admin" {
			t.Fatalf("Get: %+v %v", got, err)
		}
		if d, _ := s.TTL(ctx, sessions.Key("a")); d <= 0 {
			t.Fatalf("the model's TTL applies: %v", d)
		}
		if inserted, err := sessions.Insert(ctx, s, "a", session{User: "eve"}); inserted || err != nil {
			t.Fatalf("Insert does not replace: %v %v", inserted, err)
		}
		if inserted, _ := sessions.Insert(ctx, s, "b", session{User: "bo"}); !inserted {
			t.Fatal("Insert takes a free id")
		}
		if _, err := sessions.Get(ctx, s, "none"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
		if ids, _ := sessions.IDs(ctx, s); !slices.Equal(ids, []string{"a", "b"}) {
			t.Fatalf("IDs: %v", ids)
		}
		all, err := sessions.All(ctx, s)
		if err != nil || len(all) != 2 || all["b"].User != "bo" {
			t.Fatalf("All: %+v %v", all, err)
		}
		ok(t, sessions.Delete(ctx, s, "a", "b"))
		if all, _ := sessions.All(ctx, s); len(all) != 0 {
			t.Fatalf("deleted: %v", all)
		}

		ok(t, names.Set(ctx, s, "1", "Ada"))
		if raw, _ := s.Get(ctx, "name:1"); string(raw) != "Ada" {
			t.Fatalf("strings are stored raw: %q", raw)
		}
	})
}

func TestTypedCollections(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, profiles.SetMany(ctx, s, "u1", map[string]int{"age": 36, "posts": 2}))
		ok(t, profiles.Set(ctx, s, "u1", "posts", 3))
		if all, _ := profiles.All(ctx, s, "u1"); !maps.Equal(all, map[string]int{"age": 36, "posts": 3}) {
			t.Fatalf("hash: %v", all)
		}
		if v, err := profiles.Get(ctx, s, "u1", "age"); v != 36 || err != nil {
			t.Fatalf("hash Get: %v %v", v, err)
		}
		ok(t, profiles.Remove(ctx, s, "u1", "age"))
		if _, err := profiles.Get(ctx, s, "u1", "age"); !errors.Is(err, kv.ErrNotFound) {
			t.Fatalf("removed field: %v", err)
		}

		ok(t, tags.Add(ctx, s, "p1", "go", "db", "go"))
		if m, _ := tags.Members(ctx, s, "p1"); !slices.Equal(m, []string{"db", "go"}) {
			t.Fatalf("set: %v", m)
		}
		if has, _ := tags.Has(ctx, s, "p1", "db"); !has {
			t.Fatal("Has")
		}
		ok(t, tags.Remove(ctx, s, "p1", "db"))

		ok(t, board.Add(ctx, s, "w1", 10, "ada"))
		ok(t, board.Add(ctx, s, "w1", 30, "bo"))
		ok(t, board.Add(ctx, s, "w1", 20, "cy"))
		top, err := board.Range(ctx, s, "w1", 0, 1, true)
		if err != nil || len(top) != 2 || top[0] != (kv.Scored[string]{Value: "bo", Score: 30}) || top[1].Value != "cy" {
			t.Fatalf("top two: %+v %v", top, err)
		}
		if mid, _ := board.RangeByScore(ctx, s, "w1", 15, 25); len(mid) != 1 || mid[0].Value != "cy" {
			t.Fatalf("by score: %+v", mid)
		}
		if sc, _ := board.Score(ctx, s, "w1", "ada"); sc != 10 {
			t.Fatalf("score %v", sc)
		}
		ok(t, board.Remove(ctx, s, "w1", "ada"))

		ok(t, queue.Push(ctx, s, "q", job{1}, job{2}))
		ok(t, queue.PushFront(ctx, s, "q", job{0}))
		if l, _ := queue.Range(ctx, s, "q", 0, -1); !slices.Equal(l, []job{{0}, {1}, {2}}) {
			t.Fatalf("list: %v", l)
		}
		if j, _ := queue.PopFront(ctx, s, "q"); j.ID != 0 {
			t.Fatalf("PopFront: %v", j)
		}
		if j, _ := queue.Pop(ctx, s, "q"); j.ID != 2 {
			t.Fatalf("Pop: %v", j)
		}
		if n, _ := queue.Len(ctx, s, "q"); n != 1 {
			t.Fatalf("Len %d", n)
		}

		if n, _ := views.Get(ctx, s, "p1"); n != 0 {
			t.Fatalf("a missing counter is 0: %d", n)
		}
		views.Incr(ctx, s, "p1", 1)
		if n, err := views.Incr(ctx, s, "p1", 4); n != 5 || err != nil {
			t.Fatalf("Incr: %d %v", n, err)
		}
		if n, _ := views.Get(ctx, s, "p1"); n != 5 {
			t.Fatalf("Get %d", n)
		}
		if d, _ := s.TTL(ctx, views.Key("p1")); d <= 0 {
			t.Fatalf("the counter's TTL applies after writes: %v", d)
		}
		if set, _ := tags.Expire(ctx, s, "p1", time.Minute); !set {
			t.Fatal("Expire on a keyspace")
		}
		ok(t, views.Delete(ctx, s, "p1"))
		if n, _ := views.Get(ctx, s, "p1"); n != 0 {
			t.Fatal("deleted counter")
		}
	})
}
