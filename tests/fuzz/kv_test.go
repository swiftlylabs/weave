package fuzz_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/bolt"
	"github.com/swiftlylabs/weave/kv/memory"
)

var (
	opKeys   = []string{"a", "b", "ab"}
	opValues = []string{"", "x", "y", "a,b", "\x00", "ü"}
)

const opCount = 17

type op struct {
	code       byte
	key, a, b  string
	start, end int64
}

// decodeOps reads four bytes per operation: the operation, a key, two values and a range.
func decodeOps(data []byte) []op {
	var ops []op
	for i := 0; i+4 <= len(data) && len(ops) < 150; i += 4 {
		ops = append(ops, op{
			code:  data[i] % opCount,
			key:   opKeys[int(data[i+1])%len(opKeys)],
			a:     opValues[int(data[i+2])%len(opValues)],
			b:     opValues[int(data[i+3])%len(opValues)],
			start: int64(int8(data[i+2])) % 4,
			end:   int64(int8(data[i+3])) % 4,
		})
	}
	return ops
}

// outcome is an operation's result reduced to something comparable: the error class and the rendered value.
type outcome struct{ class, out string }

func classify(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, kv.ErrNotFound):
		return "notfound"
	case errors.Is(err, kv.ErrWrongType):
		return "wrongtype"
	}
	return "error: " + err.Error()
}

type mval struct {
	kind string
	str  []byte
	hash map[string][]byte
	set  map[string]bool
	list [][]byte
}

// model is Redis's behaviour for the operations decodeOps produces: a key holds one type, an empty collection
// disappears, and ranges follow LRANGE's rules.
type model map[string]*mval

func (m model) ensure(key, kind string) (*mval, string) {
	v, ok := m[key]
	if !ok {
		v = &mval{kind: kind, hash: map[string][]byte{}, set: map[string]bool{}}
		m[key] = v
		return v, "ok"
	}
	if v.kind != kind {
		return nil, "wrongtype"
	}
	return v, "ok"
}

func (m model) existing(key, kind string) (*mval, string) {
	v, ok := m[key]
	if !ok {
		return nil, "ok"
	}
	if v.kind != kind {
		return nil, "wrongtype"
	}
	return v, "ok"
}

func lrangeSpan(n int, start, stop int64) (int, int) {
	s, e := int(start), int(stop)
	if s < 0 {
		s += n
	}
	if e < 0 {
		e += n
	}
	s = max(s, 0)
	e = min(e, n-1)
	if s > e || s >= n {
		return 0, -1
	}
	return s, e
}

func (m model) apply(o op) outcome {
	switch o.code {
	case 0:
		m[o.key] = &mval{kind: "string", str: []byte(o.a)}
		return outcome{"ok", ""}
	case 1:
		v, ok := m[o.key]
		if !ok {
			return outcome{"notfound", ""}
		}
		if v.kind != "string" {
			return outcome{"wrongtype", ""}
		}
		return outcome{"ok", fmt.Sprintf("%q", v.str)}
	case 2:
		delete(m, o.key)
		return outcome{"ok", ""}
	case 3:
		v, c := m.ensure(o.key, "hash")
		if c != "ok" {
			return outcome{c, ""}
		}
		v.hash[o.a] = []byte(o.b)
		return outcome{"ok", ""}
	case 4:
		v, c := m.existing(o.key, "hash")
		if c != "ok" {
			return outcome{c, ""}
		}
		if v == nil {
			return outcome{"notfound", ""}
		}
		f, ok := v.hash[o.a]
		if !ok {
			return outcome{"notfound", ""}
		}
		return outcome{"ok", fmt.Sprintf("%q", f)}
	case 5:
		v, c := m.existing(o.key, "hash")
		if c != "ok" {
			return outcome{c, ""}
		}
		if v != nil {
			delete(v.hash, o.a)
			if len(v.hash) == 0 {
				delete(m, o.key)
			}
		}
		return outcome{"ok", ""}
	case 6:
		v, c := m.ensure(o.key, "set")
		if c != "ok" {
			return outcome{c, ""}
		}
		v.set[o.a] = true
		return outcome{"ok", ""}
	case 7:
		v, c := m.existing(o.key, "set")
		if c != "ok" {
			return outcome{c, ""}
		}
		if v != nil {
			delete(v.set, o.a)
			if len(v.set) == 0 {
				delete(m, o.key)
			}
		}
		return outcome{"ok", ""}
	case 8:
		v, c := m.existing(o.key, "set")
		if c != "ok" {
			return outcome{c, ""}
		}
		var members [][]byte
		if v != nil {
			for k := range v.set {
				members = append(members, []byte(k))
			}
		}
		slices.SortFunc(members, bytes.Compare)
		return outcome{"ok", fmt.Sprintf("%q", members)}
	case 9, 10:
		v, c := m.ensure(o.key, "list")
		if c != "ok" {
			return outcome{c, ""}
		}
		if o.code == 9 {
			v.list = append(v.list, []byte(o.a))
		} else {
			v.list = append([][]byte{[]byte(o.a)}, v.list...)
		}
		return outcome{"ok", ""}
	case 11, 12:
		v, c := m.existing(o.key, "list")
		if c != "ok" {
			return outcome{c, ""}
		}
		if v == nil {
			return outcome{"notfound", ""}
		}
		var popped []byte
		if o.code == 11 {
			popped, v.list = v.list[0], v.list[1:]
		} else {
			popped, v.list = v.list[len(v.list)-1], v.list[:len(v.list)-1]
		}
		if len(v.list) == 0 {
			delete(m, o.key)
		}
		return outcome{"ok", fmt.Sprintf("%q", popped)}
	case 13:
		v, c := m.existing(o.key, "list")
		if c != "ok" {
			return outcome{c, ""}
		}
		if v == nil {
			return outcome{"ok", fmt.Sprintf("%q", [][]byte{})}
		}
		s, e := lrangeSpan(len(v.list), o.start, o.end)
		var out [][]byte
		if s <= e {
			out = v.list[s : e+1]
		}
		return outcome{"ok", fmt.Sprintf("%q", out)}
	case 14:
		v, c := m.existing(o.key, "list")
		if c != "ok" {
			return outcome{c, ""}
		}
		n := 0
		if v != nil {
			n = len(v.list)
		}
		return outcome{"ok", strconv.Itoa(n)}
	case 15:
		v, ok := m[o.key]
		if !ok {
			return outcome{"ok", "none"}
		}
		return outcome{"ok", v.kind}
	case 16:
		return outcome{"ok", fmt.Sprintf("%q", m.keys())}
	}
	panic("unknown op")
}

func (m model) keys() []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func storeApply(ctx context.Context, s kv.Store, o op) outcome {
	rendered, err := storeOp(ctx, s, o)
	if err != nil {
		return outcome{classify(err), ""}
	}
	return outcome{"ok", rendered}
}

func storeOp(ctx context.Context, s kv.Store, o op) (string, error) {
	switch o.code {
	case 0:
		return "", s.Set(ctx, o.key, []byte(o.a), 0)
	case 1:
		v, err := s.Get(ctx, o.key)
		return fmt.Sprintf("%q", v), err
	case 2:
		return "", s.Delete(ctx, o.key)
	case 3:
		return "", s.HSet(ctx, o.key, map[string][]byte{o.a: []byte(o.b)})
	case 4:
		v, err := s.HGet(ctx, o.key, o.a)
		return fmt.Sprintf("%q", v), err
	case 5:
		return "", s.HDel(ctx, o.key, o.a)
	case 6:
		return "", s.SAdd(ctx, o.key, []byte(o.a))
	case 7:
		return "", s.SRem(ctx, o.key, []byte(o.a))
	case 8:
		v, err := s.SMembers(ctx, o.key)
		return fmt.Sprintf("%q", v), err
	case 9:
		return "", s.RPush(ctx, o.key, []byte(o.a))
	case 10:
		return "", s.LPush(ctx, o.key, []byte(o.a))
	case 11:
		v, err := s.LPop(ctx, o.key)
		return fmt.Sprintf("%q", v), err
	case 12:
		v, err := s.RPop(ctx, o.key)
		return fmt.Sprintf("%q", v), err
	case 13:
		v, err := s.LRange(ctx, o.key, o.start, o.end)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%q", v), nil
	case 14:
		n, err := s.LLen(ctx, o.key)
		return strconv.FormatInt(n, 10), err
	case 15:
		t, err := s.Type(ctx, o.key)
		return t, err
	case 16:
		keys, err := s.Keys(ctx, "")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%q", keys), nil
	}
	panic("unknown op")
}

// FuzzKVDifferential runs random operation sequences on the memory or bbolt store and on a model of Redis
// semantics, and fails on the first operation whose error class, result or live key set differs.
func FuzzKVDifferential(f *testing.F) {
	f.Add([]byte{0, 0, 1, 2, 1, 0, 1, 2, 3, 1, 0, 1, 2, 4, 0, 0, 0, 0})
	f.Add([]byte{0, 3, 1, 2, 3, 0, 1, 2, 9, 0, 1, 2, 13, 0, 1, 5, 14, 0, 1, 2, 11, 0, 1, 2, 15, 0, 1, 2})
	f.Add([]byte{1, 2, 4, 5, 6, 0, 0, 1, 2, 8, 0, 1, 2, 7, 0, 1, 3, 13, 0, 1, 2, 16, 0, 1, 2, 2, 0, 1, 2, 16, 0, 1, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			t.Skip()
		}
		ctx := context.Background()
		var s kv.Store = memory.New()
		if data[0]%2 == 1 {
			b, err := bolt.Open(filepath.Join(t.TempDir(), "kv.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			s = b
		}
		m := model{}
		for i, o := range decodeOps(data[1:]) {
			want := m.apply(o)
			got := storeApply(ctx, s, o)
			if want != got {
				t.Fatalf("operation %d (code %d key %q a %q b %q range %d..%d): model %+v, store %+v",
					i, o.code, o.key, o.a, o.b, o.start, o.end, want, got)
			}
			keys, err := s.Keys(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(keys, m.keys()) {
				t.Fatalf("operation %d left live keys %q, model has %q", i, keys, m.keys())
			}
		}
	})
}

// FuzzKVCodec stores arbitrary bytes as keys, values and hash fields, and reads them back through the store,
// typed keyspaces and prefix scans.
func FuzzKVCodec(f *testing.F) {
	f.Add([]byte("key\x00value\x00field"))
	f.Add([]byte("\x00\x00\x00"))
	f.Add([]byte("ü/*?[]\x00\xff"))
	f.Fuzz(func(t *testing.T, data []byte) {
		parts := bytes.SplitN(data, []byte{0}, 3)
		for len(parts) < 3 {
			parts = append(parts, nil)
		}
		id, value, field := string(parts[0]), parts[1], string(parts[2])
		ctx := context.Background()
		s := memory.New()
		defer s.Close()

		if err := s.Set(ctx, "p:"+id, value, 0); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, "p:"+id)
		if err != nil || !bytes.Equal(got, value) {
			t.Fatalf("Get after Set: %q %v, want %q", got, err, value)
		}
		keys, err := s.Keys(ctx, "p:")
		if err != nil || !slices.Contains(keys, "p:"+id) {
			t.Fatalf("Keys(prefix) lost %q: %q %v", "p:"+id, keys, err)
		}

		models := kv.NewModel[string]("m:")
		if err := models.Set(ctx, s, id, string(value)); err != nil {
			t.Fatal(err)
		}
		if v, err := models.Get(ctx, s, id); err != nil || v != string(value) {
			t.Fatalf("Model round trip: %q %v, want %q", v, err, value)
		}

		hashes := kv.NewHash[string]("h:")
		if err := hashes.Set(ctx, s, id, field, string(value)); err != nil {
			t.Fatal(err)
		}
		if v, err := hashes.Get(ctx, s, id, field); err != nil || v != string(value) {
			t.Fatalf("Hash round trip: %q %v, want %q", v, err, value)
		}
	})
}
