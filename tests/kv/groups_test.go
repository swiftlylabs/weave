package kv_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swiftlylabs/weave/internal/emu"
	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/bolt"
)

func appendN(t *testing.T, s kv.Store, key string, n int) []string {
	t.Helper()
	var out []string
	for range n {
		id, err := s.Append(context.Background(), key, map[string][]byte{"k": []byte("v")})
		ok(t, err)
		out = append(out, id)
	}
	return out
}

func pendingIDs(t *testing.T, s kv.Store, key, group string) string {
	t.Helper()
	ps, err := s.Pending(context.Background(), key, group)
	ok(t, err)
	var out []string
	for _, p := range ps {
		out = append(out, p.ID+"="+p.Consumer)
	}
	return strings.Join(out, ",")
}

func TestConsumerGroups(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		ok(t, s.GroupCreate(ctx, "jobs", "workers", "$"))
		if typ, _ := s.Type(ctx, "jobs"); typ != "stream" {
			t.Fatalf("creating a group creates the stream: %q", typ)
		}
		if err := s.GroupCreate(ctx, "jobs", "workers", "$"); !errors.Is(err, kv.ErrGroupExists) {
			t.Fatalf("a second group of that name: %v", err)
		}
		if got, err := s.GroupRead(ctx, "jobs", "workers", "c1", 0); err != nil || len(got) != 0 {
			t.Fatalf("an empty stream has nothing to read: %v %v", got, err)
		}

		ids := appendN(t, s, "jobs", 3)
		first, err := s.GroupRead(ctx, "jobs", "workers", "c1", 2)
		ok(t, err)
		if got := ids2(first); got != ids[0]+","+ids[1] {
			t.Fatalf("count limits the read: %s", got)
		}
		second, err := s.GroupRead(ctx, "jobs", "workers", "c2", 0)
		ok(t, err)
		if got := ids2(second); got != ids[2] {
			t.Fatalf("a second consumer gets the rest, never an entry twice: %s", got)
		}
		if string(second[0].Fields["k"]) != "v" {
			t.Fatalf("fields come with the entries: %v", second[0].Fields)
		}
		if again, _ := s.GroupRead(ctx, "jobs", "workers", "c1", 0); len(again) != 0 {
			t.Fatalf("delivered entries are not delivered again: %v", again)
		}
		if got, want := pendingIDs(t, s, "jobs", "workers"), ids[0]+"=c1,"+ids[1]+"=c1,"+ids[2]+"=c2"; got != want {
			t.Fatalf("pending: %s, want %s", got, want)
		}

		if n, err := s.Ack(ctx, "jobs", "workers", ids[0]); err != nil || n != 1 {
			t.Fatalf("ack of a pending entry: %d %v", n, err)
		}
		if n, _ := s.Ack(ctx, "jobs", "workers", ids[0], "1-1"); n != 0 {
			t.Fatalf("an entry acked already, and one never delivered, count for nothing: %d", n)
		}
		if n, _ := s.Ack(ctx, "jobs", "workers", ids[1], ids[2]); n != 2 {
			t.Fatalf("several at once: %d", n)
		}
		if got := pendingIDs(t, s, "jobs", "workers"); got != "" {
			t.Fatalf("everything acked: %s", got)
		}
		if _, err := s.Ack(ctx, "jobs", "workers", "not-an-id"); err == nil {
			t.Fatal("a malformed ID is an error")
		}

		ok(t, s.GroupCreate(ctx, "jobs", "replay", "0"))
		if got, _ := s.GroupRead(ctx, "jobs", "replay", "c1", 0); ids2(got) != strings.Join(ids, ",") {
			t.Fatalf("a group created at 0 reads the whole stream: %s", ids2(got))
		}
		ok(t, s.GroupCreate(ctx, "jobs", "late", "$"))
		if got, _ := s.GroupRead(ctx, "jobs", "late", "c1", 0); len(got) != 0 {
			t.Fatalf("a group created at $ skips what is there: %v", got)
		}
		more := appendN(t, s, "jobs", 1)
		if got, _ := s.GroupRead(ctx, "jobs", "late", "c1", 0); ids2(got) != more[0] {
			t.Fatalf("and sees what comes after: %s", ids2(got))
		}

		n, err := s.Trim(ctx, "jobs", 0)
		ok(t, err)
		if n != 4 {
			t.Fatalf("trimmed %d", n)
		}
		if typ, _ := s.Type(ctx, "jobs"); typ != "stream" {
			t.Fatalf("a stream that has groups survives being emptied: %q", typ)
		}
		next := appendN(t, s, "jobs", 1)
		if got, _ := s.GroupRead(ctx, "jobs", "workers", "c1", 0); ids2(got) != next[0] {
			t.Fatalf("the group carries on after a trim: %s", ids2(got))
		}
	})
}

func ids2(es []kv.Entry) string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return strings.Join(out, ",")
}

func TestConsumerGroupErrors(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		appendN(t, s, "plain", 1)
		ok(t, s.Set(ctx, "str", []byte("x"), 0))

		for name, err := range map[string]error{
			"read, missing key":      second(s.GroupRead(ctx, "none", "g", "c", 0)),
			"read, missing group":    second(s.GroupRead(ctx, "plain", "g", "c", 0)),
			"pending, missing key":   second(s.Pending(ctx, "none", "g")),
			"pending, missing group": second(s.Pending(ctx, "plain", "g")),
		} {
			if !errors.Is(err, kv.ErrNoGroup) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if n, err := s.Ack(ctx, "none", "g", "1-1"); err != nil || n != 0 {
			t.Errorf("ack on a missing key, as XACK: %d %v", n, err)
		}
		if n, err := s.Ack(ctx, "plain", "g", "1-1"); err != nil || n != 0 {
			t.Errorf("ack in a missing group, as XACK: %d %v", n, err)
		}
		if typ, _ := s.Type(ctx, "none"); typ != "none" {
			t.Errorf("failed group calls create nothing: %q", typ)
		}

		for name, err := range map[string]error{
			"create":  s.GroupCreate(ctx, "str", "g", "$"),
			"read":    second(s.GroupRead(ctx, "str", "g", "c", 0)),
			"ack":     second(s.Ack(ctx, "str", "g", "1-1")),
			"pending": second(s.Pending(ctx, "str", "g")),
		} {
			if !errors.Is(err, kv.ErrWrongType) {
				t.Errorf("%s on a string: %v", name, err)
			}
		}
		if err := s.GroupCreate(ctx, "plain", "bad", "x-y"); err == nil {
			t.Error("a malformed start ID is an error")
		}
	})
}

func TestBoltKeepsGroups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	ctx := context.Background()
	s, err := bolt.Open(path)
	ok(t, err)
	ids := appendN(t, s, "jobs", 2)
	ok(t, s.GroupCreate(ctx, "jobs", "g", "0"))
	if _, err := s.GroupRead(ctx, "jobs", "g", "c1", 1); err != nil {
		t.Fatal(err)
	}
	ok(t, s.Close())

	s, err = bolt.Open(path)
	ok(t, err)
	defer s.Close()
	if got := pendingIDs(t, s, "jobs", "g"); got != ids[0]+"=c1" {
		t.Fatalf("pending entries survive a reopen: %s", got)
	}
	if got, _ := s.GroupRead(ctx, "jobs", "g", "c2", 0); ids2(got) != ids[1] {
		t.Fatalf("so does the read position: %s", ids2(got))
	}
}

func psubscribe(t *testing.T, s kv.Store, patterns ...string) kv.Subscription {
	t.Helper()
	sub, err := s.(kv.Bus).PSubscribe(context.Background(), patterns...)
	ok(t, err)
	t.Cleanup(func() { sub.Close() })
	return sub
}

func TestPatternSubscriptions(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		bus := s.(kv.Bus)
		exact := !strings.HasSuffix(t.Name(), "redis-cluster")
		p := psubscribe(t, s, "news.*", "user:[0-9]?")

		n, err := bus.Publish(ctx, "sports.news", []byte("no"))
		ok(t, err)
		if exact && n != 0 {
			t.Fatalf("a channel that matches no pattern reaches nobody: %d", n)
		}
		n, err = bus.Publish(ctx, "news.sports", []byte("yes"))
		ok(t, err)
		if m := receive(t, p); m.Channel != "news.sports" || string(m.Payload) != "yes" {
			t.Fatalf("the actual channel is reported, and the non-matching message was not delivered: %+v", m)
		}
		if exact && n != 1 {
			t.Fatalf("one pattern subscriber: %d", n)
		}
		_, err = bus.Publish(ctx, "user:7x", []byte("class"))
		ok(t, err)
		if m := receive(t, p); m.Channel != "user:7x" {
			t.Fatalf("second pattern: %+v", m)
		}
		_, _ = bus.Publish(ctx, "user:ab", []byte("no"))
		_, _ = bus.Publish(ctx, "news.", []byte("empty tail"))
		if m := receive(t, p); m.Channel != "news." {
			t.Fatalf("* matches the empty string, [0-9] does not match a letter: %+v", m)
		}

		e := subscribe(t, s, "news.tv")
		n, _ = bus.Publish(ctx, "news.tv", []byte("both"))
		if receive(t, e).Channel != "news.tv" || receive(t, p).Channel != "news.tv" {
			t.Fatal("exact and pattern subscribers both get it")
		}
		if exact && n != 2 {
			t.Fatalf("each subscription counts: %d", n)
		}
		ok(t, p.Close())
		if _, open := <-p.Messages(); open {
			t.Fatal("Close closes the messages channel")
		}
		if _, err := bus.PSubscribe(ctx); err == nil {
			t.Fatal("PSubscribe needs a pattern")
		}
	})
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		pat, s string
		want   bool
	}{
		{"", "", true}, {"", "a", false}, {"*", "", true}, {"*", "anything", true}, {"a**b", "ab", true},
		{"a*", "abc", true}, {"*c", "abc", true}, {"*c", "abd", false}, {"a*b*c", "aXbYc", true}, {"a*b*c", "aXbY", false},
		{"a?c", "abc", true}, {"a?c", "ac", false}, {"?", "é", false}, {"é", "é", true},
		{"a[bc]d", "abd", true}, {"a[bc]d", "aed", false}, {"a[^b]d", "abd", false}, {"a[^b]d", "aed", true},
		{"a[a-c]d", "acd", true}, {"a[c-a]d", "abd", true}, {"a[a-c]d", "azd", false},
		{`a\*`, "a*", true}, {`a\*`, "ab", false}, {`a[\]]`, "a]", true}, {`\`, `\`, true},
		{"[", "[", false}, {"a[b", "ab", true}, {"[]a]", "a", false},
		{strings.Repeat("*a", 20) + "*b", strings.Repeat("a", 60) + "c", false},
	} {
		if got := emu.Glob(c.pat, c.s); got != c.want {
			t.Errorf("Glob(%q, %q) = %v, want %v", c.pat, c.s, got, c.want)
		}
	}
}
