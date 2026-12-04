package kv_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/memory"
	"github.com/swiftlylabs/weave/kv/studio"
)

const token = "test-token"

func TestStudioPageCSPAllowsItsOwnIcon(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "localhost:4984"
	rec := httptest.NewRecorder()
	studio.Handler(memory.New(), token).ServeHTTP(rec, req)
	body, csp := rec.Body.String(), rec.Header().Get("Content-Security-Policy")
	if strings.Contains(body, `href="data:,"`) && !strings.Contains(csp, "img-src 'self' data:") {
		t.Fatalf("the page links a data: icon but the policy blocks it: %s", csp)
	}
}

// The page finds out whether a key exists with a one-key prefix listing, which must return the key itself even when
// longer keys share its prefix, and nothing when it is absent.
func TestStudioPrefixLookupFindsExactKey(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		for _, k := range []string{"user", "user:1", "user:2", "users"} {
			if err := s.Set(ctx, k, []byte("x"), 0); err != nil {
				t.Fatal(err)
			}
		}
		h := studio.Handler(s, token)
		var found struct {
			Keys []studio.KeyInfo `json:"keys"`
		}
		if code := call(t, h, "GET", "/api/keys?limit=1&prefix=user", "", token, nil, &found); code != http.StatusOK ||
			len(found.Keys) != 1 || found.Keys[0].Key != "user" || found.Keys[0].Type != "string" {
			t.Fatalf("exact key first: %d %+v", code, found.Keys)
		}
		found.Keys = nil
		if code := call(t, h, "GET", "/api/keys?limit=1&prefix=nope", "", token, nil, &found); code != http.StatusOK || len(found.Keys) != 0 {
			t.Fatalf("absent key: %d %+v", code, found.Keys)
		}
	})
}

func call(t *testing.T, h http.Handler, method, path, host, tok string, body any, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	req.Host = "localhost:4984"
	if host != "" {
		req.Host = host
	}
	if tok != "" {
		req.Header.Set("X-Weave-Token", tok)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: bad JSON %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Code
}

func TestStudioGuards(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		h := studio.Handler(s, token)
		if code := call(t, h, "GET", "/api/keys", "", "", nil, nil); code != http.StatusUnauthorized {
			t.Fatalf("no token: %d", code)
		}
		if code := call(t, h, "GET", "/api/keys", "", "wrong", nil, nil); code != http.StatusUnauthorized {
			t.Fatalf("wrong token: %d", code)
		}
		if code := call(t, h, "GET", "/api/keys", "evil.example:80", token, nil, nil); code != http.StatusForbidden {
			t.Fatalf("foreign Host: %d", code)
		}
		if code := call(t, h, "GET", "/api/keys", "127.0.0.1:4984", token, nil, nil); code != http.StatusOK {
			t.Fatalf("an IP Host with the token: %d", code)
		}
	})
}

func TestStudioPage(t *testing.T) {
	h := studio.Handler(nil, token)
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "localhost:4984"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "weave kv studio") {
		t.Fatalf("the page renders: %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("CSP header: %q", csp)
	}
}

func TestStudioKeysAndValues(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		h := studio.Handler(s, token)
		ok(t, s.Set(ctx, "app:a", []byte("hello"), 0))
		ok(t, s.Set(ctx, "app:b", []byte{0xff, 0x00, 0x01}, 0))
		ok(t, s.Set(ctx, "app:c", []byte("expiring"), 0))
		_, err := s.Expire(ctx, "app:c", 60*time.Second)
		ok(t, err)
		ok(t, s.HSet(ctx, "app:h", map[string][]byte{"f": []byte("v")}))
		ok(t, s.SAdd(ctx, "app:set", []byte("m")))
		ok(t, s.ZAdd(ctx, "app:z", kv.ZMember{Member: []byte("m"), Score: 2.5}))
		ok(t, s.RPush(ctx, "app:list", []byte("x"), []byte("y")))
		_, err = s.Append(ctx, "app:stream", map[string][]byte{"k": []byte("v")})
		ok(t, err)
		ok(t, s.Set(ctx, "other", []byte("x"), 0))

		type page struct {
			Keys []struct {
				Key  string `json:"key"`
				Type string `json:"type"`
				TTL  int64  `json:"ttlMs"`
			} `json:"keys"`
			Next string `json:"next"`
		}
		var p page
		if code := call(t, h, "GET", "/api/keys?prefix=app:&limit=3", "", token, nil, &p); code != 200 {
			t.Fatalf("first page: %d", code)
		}
		if len(p.Keys) != 3 || p.Keys[0].Key != "app:a" || p.Next != "app:c" {
			t.Fatalf("first page: %+v", p)
		}
		var rest page
		call(t, h, "GET", "/api/keys?prefix=app:&limit=100&after="+p.Next, "", token, nil, &rest)
		if len(rest.Keys) != 5 || rest.Keys[0].Key != "app:h" || rest.Next != "" {
			t.Fatalf("second page after the cursor: %+v", rest)
		}
		if p.Keys[2].TTL <= 0 || p.Keys[0].TTL != -1 {
			t.Fatalf("TTL in ms, -1 for no expiry: %+v", p.Keys)
		}

		type value struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		}
		get := func(key string) value {
			var v value
			if code := call(t, h, "GET", "/api/key?key="+key, "", token, nil, &v); code != 200 {
				t.Fatalf("get %s: %d", key, code)
			}
			return v
		}
		if v := get("app:a"); v.Type != "string" || !strings.Contains(string(v.Value), `"enc":"text"`) || !strings.Contains(string(v.Value), `"v":"hello"`) {
			t.Fatalf("text string: %s", v.Value)
		}
		if v := get("app:b"); !strings.Contains(string(v.Value), `"enc":"base64"`) {
			t.Fatalf("binary string is base64: %s", v.Value)
		}
		for key, want := range map[string]string{"app:h": `"f"`, "app:set": `"m"`, "app:z": `2.5`, "app:list": `"y"`, "app:stream": `"k"`} {
			if v := get(key); !strings.Contains(string(v.Value), want) {
				t.Fatalf("%s value %s lacks %s", key, v.Value, want)
			}
		}
		if v := get("app:stream"); v.Type != "stream" || !strings.Contains(string(v.Value), `"id":"`) {
			t.Fatalf("stream entries carry IDs: %s", v.Value)
		}

		var del map[string]bool
		if code := call(t, h, "DELETE", "/api/key?key=app:a", "", token, nil, &del); code != 200 || !del["ok"] {
			t.Fatalf("delete: %d %v", code, del)
		}
		if code := call(t, h, "GET", "/api/key?key=app:a", "", token, nil, nil); code != http.StatusNotFound {
			t.Fatalf("a deleted key is 404: %d", code)
		}

		var set map[string]bool
		body := map[string]any{"key": "new", "value": map[string]string{"enc": "text", "v": "made in studio"}, "ttlSeconds": 30}
		if code := call(t, h, "PUT", "/api/key", "", token, body, &set); code != 200 || !set["ok"] {
			t.Fatalf("set: %d %v", code, set)
		}
		if v := get("new"); v.Type != "string" || !strings.Contains(string(v.Value), "made in studio") {
			t.Fatalf("the set value reads back: %s", v.Value)
		}
		if ttl, err := s.TTL(context.Background(), "new"); err != nil || ttl <= 0 {
			t.Fatalf("the ttl was set: %v %v", ttl, err)
		}
		bad := map[string]any{"key": "x", "value": map[string]string{"enc": "rot13", "v": "x"}}
		if code := call(t, h, "PUT", "/api/key", "", token, bad, nil); code != http.StatusBadRequest {
			t.Fatalf("an unknown encoding is refused: %d", code)
		}
		b64 := map[string]any{"key": "bin", "value": map[string]string{"enc": "base64", "v": "/wAB"}}
		call(t, h, "PUT", "/api/key", "", token, b64, nil)
		if got, _ := s.Get(ctx, "bin"); !bytes.Equal(got, []byte{0xff, 0x00, 0x01}) {
			t.Fatalf("base64 values are stored as bytes: %v", got)
		}
	})
}

// Every per-type change the page makes goes through /api/op, on every store.
func TestStudioOps(t *testing.T) {
	stores(t, func(t *testing.T, s kv.Store) {
		ctx := context.Background()
		h := studio.Handler(s, token)
		txt := func(v string) map[string]string { return map[string]string{"enc": "text", "v": v} }
		for _, b := range []map[string]any{
			{"key": "op:h", "op": "hset", "field": "a", "value": txt("1")},
			{"key": "op:h", "op": "hset", "field": "b", "value": txt("2")},
			{"key": "op:h", "op": "hdel", "field": "a"},
			{"key": "op:s", "op": "sadd", "value": txt("x")},
			{"key": "op:s", "op": "sadd", "value": txt("y")},
			{"key": "op:s", "op": "srem", "value": txt("x")},
			{"key": "op:z", "op": "zadd", "value": txt("m"), "score": 1.5},
			{"key": "op:z", "op": "zadd", "value": txt("m"), "score": 3},
			{"key": "op:l", "op": "rpush", "value": txt("b")},
			{"key": "op:l", "op": "lpush", "value": txt("a")},
			{"key": "op:l", "op": "rpush", "value": txt("c")},
			{"key": "op:l", "op": "rpop"},
			{"key": "op:x", "op": "xadd", "fields": map[string]any{"f": txt("v")}},
			{"key": "op:h", "op": "expire", "ttlSeconds": 60},
			{"key": "op:s", "op": "expire", "ttlSeconds": 60},
			{"key": "op:s", "op": "expire", "ttlSeconds": 0},
		} {
			if code := call(t, h, "POST", "/api/op", "", token, b, nil); code != 200 {
				t.Fatalf("%v: %d", b, code)
			}
		}
		if m, _ := s.HGetAll(ctx, "op:h"); len(m) != 1 || string(m["b"]) != "2" {
			t.Fatalf("hash: %v", m)
		}
		if m, _ := s.SMembers(ctx, "op:s"); len(m) != 1 || string(m[0]) != "y" {
			t.Fatalf("set: %q", m)
		}
		if score, _ := s.ZScore(ctx, "op:z", []byte("m")); score != 3 {
			t.Fatalf("zadd updates the score: %v", score)
		}
		if l, _ := s.LRange(ctx, "op:l", 0, -1); len(l) != 2 || string(l[0]) != "a" || string(l[1]) != "b" {
			t.Fatalf("list: %q", l)
		}
		if n, _ := s.StreamLen(ctx, "op:x"); n != 1 {
			t.Fatalf("stream: %d", n)
		}
		if ttl, _ := s.TTL(ctx, "op:h"); ttl <= 0 {
			t.Fatalf("expire sets a ttl: %v", ttl)
		}
		if ttl, _ := s.TTL(ctx, "op:s"); ttl >= 0 {
			t.Fatalf("expire 0 clears the ttl: %v", ttl)
		}
		for _, b := range []map[string]any{
			{"key": "op:h", "op": "nope"},
			{"key": "", "op": "sadd", "value": txt("x")},
			{"key": "op:s", "op": "hset", "field": "a", "value": txt("1")},
			{"key": "op:x", "op": "xadd"},
			{"key": "missing", "op": "expire", "ttlSeconds": 5},
			{"key": "op:h", "op": "expire", "ttlSeconds": -1},
		} {
			if code := call(t, h, "POST", "/api/op", "", token, b, nil); code != http.StatusBadRequest {
				t.Fatalf("%v is refused: %d", b, code)
			}
		}
	})
}

// consoleStore stands in for a Redis store: it records the command and answers with reply.
type consoleStore struct {
	kv.Store
	args  []any
	reply any
}

func (c *consoleStore) Do(_ context.Context, args ...any) (any, error) {
	c.args = args
	return c.reply, nil
}

func TestStudioConsole(t *testing.T) {
	c := &consoleStore{Store: memory.New(), reply: []any{"a", int64(2), []any{"b", nil}, map[any]any{"k": "v"}}}
	h := studio.Handler(c, token)
	var out map[string]string
	if code := call(t, h, "POST", "/api/command", "", token, map[string]string{"command": `SET "a b" 'c "d' "x\"y\n" ""`}, &out); code != 200 {
		t.Fatalf("command: %d %v", code, out)
	}
	if got := fmt.Sprintf("%q", c.args); got != `["SET" "a b" "c \"d" "x\"y\n" ""]` {
		t.Fatalf("arguments are split as redis-cli does: %s", got)
	}
	if want := "1) \"a\"\n2) (integer) 2\n3) 1) \"b\"\n   2) (nil)\n4) 1) \"k\"\n   2) \"v\""; out["out"] != want {
		t.Fatalf("reply:\n%s\nwant:\n%s", out["out"], want)
	}
	for _, cmd := range []string{`SET "a`, "  ", "subscribe news"} {
		if code := call(t, h, "POST", "/api/command", "", token, map[string]string{"command": cmd}, nil); code != http.StatusBadRequest {
			t.Fatalf("%q is refused: %d", cmd, code)
		}
	}
	if code := call(t, studio.Handler(memory.New(), token), "POST", "/api/command", "", token, map[string]string{"command": "PING"}, nil); code != http.StatusBadRequest {
		t.Fatalf("a store without raw commands refuses the console: %d", code)
	}
}
