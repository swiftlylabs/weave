package kv_test

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/bolt"
	"go.etcd.io/bbolt"
)

func idLess(t *testing.T, a, b string) bool {
	t.Helper()
	parse := func(s string) (uint64, uint64) {
		ms, seq, _ := strings.Cut(s, "-")
		m, err1 := strconv.ParseUint(ms, 10, 64)
		q, err2 := strconv.ParseUint(seq, 10, 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("not a stream ID: %q", s)
		}
		return m, q
	}
	am, aq := parse(a)
	bm, bq := parse(b)
	return am < bm || am == bm && aq < bq
}

func ids(es []kv.Entry) string {
	out := []string{}
	for _, e := range es {
		out = append(out, e.ID)
	}
	return strings.Join(out, " ")
}

func TestStreamAppendRange(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		var got []string
		for i := range 5 {
			id, err := s.Append(ctx, "log", map[string][]byte{"n": []byte(strconv.Itoa(i)), "k": []byte("v")})
			ok(t, err)
			if len(got) > 0 && !idLess(t, got[len(got)-1], id) {
				t.Fatalf("IDs must increase: %s then %s", got[len(got)-1], id)
			}
			got = append(got, id)
		}
		all, err := s.Range(ctx, "log", "-", "+", 0)
		ok(t, err)
		if len(all) != 5 || all[0].ID != got[0] || all[4].ID != got[4] || string(all[2].Fields["n"]) != "2" {
			t.Fatalf("Range - + returns every entry in order: %s", ids(all))
		}
		two, err := s.Range(ctx, "log", "-", "+", 2)
		ok(t, err)
		if ids(two) != got[0]+" "+got[1] {
			t.Fatalf("count limits from the start: %s", ids(two))
		}
		one, err := s.Range(ctx, "log", got[2], got[2], 0)
		ok(t, err)
		if ids(one) != got[2] {
			t.Fatalf("a range of one ID: %s", ids(one))
		}
		none, err := s.Range(ctx, "log", got[3], got[1], 0)
		ok(t, err)
		if len(none) != 0 {
			t.Fatalf("from after to is empty: %s", ids(none))
		}
		if n, _ := s.StreamLen(ctx, "log"); n != 5 {
			t.Fatalf("StreamLen %d", n)
		}
		if n, err := s.StreamLen(ctx, "missing"); err != nil || n != 0 {
			t.Fatalf("StreamLen of a missing key: %d %v", n, err)
		}
		if empty, err := s.Range(ctx, "missing", "-", "+", 0); err != nil || empty == nil || len(empty) != 0 {
			t.Fatalf("Range of a missing key is an empty slice: %#v %v", empty, err)
		}
		// returned fields are copies, as for every other value
		all[0].Fields["n"][0] = 'x'
		again, _ := s.Range(ctx, "log", "-", "+", 1)
		if string(again[0].Fields["n"]) != "0" {
			t.Fatal("returned fields must not alias the store")
		}
	})
}

func TestStreamRejectsBadInput(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		if _, err := s.Append(ctx, "log", nil); err == nil {
			t.Fatal("an entry needs at least one field")
		}
		if _, err := s.Range(ctx, "log", "nope", "+", 0); err == nil {
			t.Fatal("a bad ID is an error")
		}
		if _, err := s.Trim(ctx, "log", -1); err == nil {
			t.Fatal("a negative length is an error")
		}
	})
}

func TestStreamTrim(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		var last string
		var first []string
		for i := range 5 {
			id, err := s.Append(ctx, "log", map[string][]byte{"n": []byte(strconv.Itoa(i))})
			ok(t, err)
			first = append(first, id)
			last = id
		}
		removed, err := s.Trim(ctx, "log", 2)
		ok(t, err)
		if removed != 3 {
			t.Fatalf("Trim to 2 of 5 removes 3, removed %d", removed)
		}
		kept, _ := s.Range(ctx, "log", "-", "+", 0)
		if ids(kept) != first[3]+" "+first[4] {
			t.Fatalf("the newest two remain: %s", ids(kept))
		}
		if again, _ := s.Trim(ctx, "log", 2); again != 0 {
			t.Fatalf("trimming to the current length removes nothing: %d", again)
		}
		id, err := s.Append(ctx, "log", map[string][]byte{"n": []byte("new")})
		ok(t, err)
		if !idLess(t, last, id) {
			t.Fatalf("IDs continue after a trim: %s after %s", id, last)
		}
		if removed, _ := s.Trim(ctx, "log", 0); removed != 3 {
			t.Fatalf("Trim to 0 removes everything: %d", removed)
		}
		if typ, _ := s.Type(ctx, "log"); typ != "none" {
			t.Fatalf("an emptied stream disappears: %s", typ)
		}
		if removed, err := s.Trim(ctx, "missing", 1); err != nil || removed != 0 {
			t.Fatalf("trimming a missing key: %d %v", removed, err)
		}
	})
}

func TestType(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		typ := func(key string) string {
			got, err := s.Type(ctx, key)
			ok(t, err)
			return got
		}
		if typ("nothing") != "none" {
			t.Fatal("a missing key has type none")
		}
		ok(t, s.Set(ctx, "s", []byte("x"), 0))
		ok(t, s.HSet(ctx, "h", map[string][]byte{"f": []byte("v")}))
		ok(t, s.SAdd(ctx, "set", []byte("m")))
		ok(t, s.ZAdd(ctx, "z", kv.ZMember{Member: []byte("m"), Score: 1}))
		ok(t, s.RPush(ctx, "l", []byte("x")))
		_, err := s.Append(ctx, "st", map[string][]byte{"f": []byte("v")})
		ok(t, err)
		for key, want := range map[string]string{"s": "string", "h": "hash", "set": "set", "z": "zset", "l": "list", "st": "stream"} {
			if got := typ(key); got != want {
				t.Fatalf("Type(%s) = %s, want %s", key, got, want)
			}
		}
	})
}

func TestStreamWrongType(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.Set(ctx, "str", []byte("x"), 0))
		if _, err := s.Append(ctx, "str", map[string][]byte{"f": []byte("v")}); !errors.Is(err, kv.ErrWrongType) {
			t.Fatalf("Append on a string: %v", err)
		}
		if _, err := s.Range(ctx, "str", "-", "+", 0); !errors.Is(err, kv.ErrWrongType) {
			t.Fatalf("Range on a string: %v", err)
		}
		if _, err := s.StreamLen(ctx, "str"); !errors.Is(err, kv.ErrWrongType) {
			t.Fatalf("StreamLen on a string: %v", err)
		}
		if _, err := s.Trim(ctx, "str", 1); !errors.Is(err, kv.ErrWrongType) {
			t.Fatalf("Trim on a string: %v", err)
		}
		_, err := s.Append(ctx, "st", map[string][]byte{"f": []byte("v")})
		ok(t, err)
		if _, err := s.Get(ctx, "st"); !errors.Is(err, kv.ErrWrongType) {
			t.Fatalf("Get on a stream: %v", err)
		}
		if err := s.HSet(ctx, "st", map[string][]byte{"f": []byte("v")}); !errors.Is(err, kv.ErrWrongType) {
			t.Fatalf("HSet on a stream: %v", err)
		}
	})
}

func subscribe(t *testing.T, s kv.Store, channels ...string) kv.Subscription {
	t.Helper()
	bus, ok := s.(kv.Bus)
	if !ok {
		t.Fatal("store has no bus")
	}
	sub, err := bus.Subscribe(context.Background(), channels...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sub.Close() })
	return sub
}

func receive(t *testing.T, sub kv.Subscription) kv.Message {
	t.Helper()
	select {
	case m, open := <-sub.Messages():
		if !open {
			t.Fatal("subscription closed before a message")
		}
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no message within 5s")
	}
	return kv.Message{}
}

func TestPubSub(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		bus := s.(kv.Bus)
		// a cluster node counts only its own subscribers, so counts are checked on single servers only
		exact := !strings.HasSuffix(t.Name(), "redis-cluster")
		a := subscribe(t, s, "news", "alerts")
		n, err := bus.Publish(ctx, "news", []byte("hello"))
		ok(t, err)
		if m := receive(t, a); m.Channel != "news" || string(m.Payload) != "hello" {
			t.Fatalf("delivered %+v", m)
		}
		if exact && n != 1 {
			t.Fatalf("one subscriber gets it: %d", n)
		}
		if n, _ := bus.Publish(ctx, "quiet", []byte("x")); exact && n != 0 {
			t.Fatalf("a channel nobody follows reaches nobody: %d", n)
		}
		b := subscribe(t, s, "news")
		n, err = bus.Publish(ctx, "news", []byte("again"))
		ok(t, err)
		if receive(t, a).Channel != "news" || receive(t, b).Channel != "news" {
			t.Fatal("both subscribers get the message")
		}
		if exact && n != 2 {
			t.Fatalf("two subscribers counted: %d", n)
		}
		ok(t, b.Close())
		if _, open := <-b.Messages(); open {
			t.Fatal("Close closes the messages channel")
		}
		// Redis drops a closed connection from its count once the server has read the disconnect, a moment after Close returns.
		deadline := time.Now().Add(2 * time.Second)
		for {
			n, _ := bus.Publish(ctx, "news", []byte("third"))
			if !exact || n == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("a closed subscriber is still counted: %d", n)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

func TestBoltFormat(t *testing.T) {
	ctx := context.Background()
	t.Run("new file is stamped and reopens with data", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "new.db")
		s, err := bolt.Open(path)
		ok(t, err)
		ok(t, s.Set(ctx, "k", []byte("v"), 0))
		ok(t, s.Close())
		s, err = bolt.Open(path)
		if err != nil {
			t.Fatalf("a stamped file with data opens: %v", err)
		}
		if v, err := s.Get(ctx, "k"); err != nil || string(v) != "v" {
			t.Fatalf("data survives: %q %v", v, err)
		}
		ok(t, s.Close())
	})
	t.Run("file from the older layout is refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "old.db")
		db, err := bbolt.Open(path, 0o600, nil)
		ok(t, err)
		ok(t, db.Update(func(tx *bbolt.Tx) error {
			b, err := tx.CreateBucketIfNotExists([]byte("weave"))
			if err != nil {
				return err
			}
			// 8-byte expiry then the raw value, with no layout stamp
			return b.Put([]byte("k"), append(make([]byte, 8), []byte("v")...))
		}))
		ok(t, db.Close())
		s, err := bolt.Open(path)
		if err == nil {
			s.Close()
			t.Fatal("an old file must not open")
		}
		if !strings.Contains(err.Error(), "written by an older weave") {
			t.Fatalf("error does not say why: %v", err)
		}
	})
}
