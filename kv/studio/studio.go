// Package studio serves a browser UI and a JSON API over a kv.Store. Every API call needs the token the server prints,
// and the Host header must name this machine, so other web pages cannot reach the store through it.
package studio

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/swiftlylabs/weave/kv"
)

//go:embed studio.html
var page []byte

// maxPage caps one page of keys. Paging calls Keys, which loads every key with the prefix, so large keyspaces are slow.
const maxPage = 500

// Encoded is a value shown as text when it is valid UTF-8, otherwise as base64 with enc "base64".
type Encoded struct {
	Enc string `json:"enc"`
	V   string `json:"v"`
}

func encode(b []byte) Encoded {
	if utf8.Valid(b) {
		return Encoded{"text", string(b)}
	}
	return Encoded{"base64", base64.StdEncoding.EncodeToString(b)}
}

func decode(e Encoded) ([]byte, error) {
	switch e.Enc {
	case "", "text":
		return []byte(e.V), nil
	case "base64":
		return base64.StdEncoding.DecodeString(e.V)
	}
	return nil, errors.New("weave: encoding must be text or base64")
}

type KeyInfo struct {
	Key  string `json:"key"`
	Type string `json:"type"`
	TTL  int64  `json:"ttlMs"`
}

type Member struct {
	Member Encoded `json:"member"`
	Score  float64 `json:"score"`
}

type Entry struct {
	ID     string             `json:"id"`
	Fields map[string]Encoded `json:"fields"`
}

type Value struct {
	KeyInfo
	V any `json:"value"`
}

type writeBody struct {
	Key        string  `json:"key"`
	Value      Encoded `json:"value"`
	TTLSeconds int64   `json:"ttlSeconds"`
}

func Handler(s kv.Store, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; script-src 'unsafe-inline'; style-src 'unsafe-inline'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Write(page)
	})
	api := func(fn func(ctx context.Context, r *http.Request) (any, int, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Weave-Token")), []byte(token)) != 1 {
				http.Error(w, "missing or wrong token", http.StatusUnauthorized)
				return
			}
			out, status, err := fn(r.Context(), r)
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				if status == 0 {
					status = http.StatusBadRequest
				}
				w.WriteHeader(status)
				out = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(out)
		}
	}
	mux.HandleFunc("GET /api/keys", api(func(ctx context.Context, r *http.Request) (any, int, error) {
		return list(ctx, s, r.URL.Query().Get("prefix"), r.URL.Query().Get("after"), r.URL.Query().Get("limit"))
	}))
	mux.HandleFunc("GET /api/key", api(func(ctx context.Context, r *http.Request) (any, int, error) {
		v, err := read(ctx, s, r.URL.Query().Get("key"))
		if errors.Is(err, kv.ErrNotFound) || err == nil && v == nil {
			return nil, http.StatusNotFound, errors.New("weave: no such key")
		}
		return v, 0, err
	}))
	mux.HandleFunc("PUT /api/key", api(func(ctx context.Context, r *http.Request) (any, int, error) {
		var body writeBody
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&body); err != nil {
			return nil, 0, err
		}
		if body.Key == "" || body.TTLSeconds < 0 {
			return nil, 0, errors.New("weave: a key and a non-negative ttlSeconds are needed")
		}
		b, err := decode(body.Value)
		if err != nil {
			return nil, 0, err
		}
		// Set replaces a key of any type, as Redis SET does; the page asks before doing that.
		err = s.Set(ctx, body.Key, b, time.Duration(body.TTLSeconds)*time.Second)
		return map[string]bool{"ok": err == nil}, 0, err
	}))
	mux.HandleFunc("DELETE /api/key", api(func(ctx context.Context, r *http.Request) (any, int, error) {
		err := s.Delete(ctx, r.URL.Query().Get("key"))
		return map[string]bool{"ok": err == nil}, 0, err
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "localhost" && net.ParseIP(host) == nil {
			http.Error(w, "studio only answers on localhost or an IP address", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func list(ctx context.Context, s kv.Store, prefix, after, limitParam string) (any, int, error) {
	limit, err := strconv.Atoi(limitParam)
	if err != nil || limit <= 0 {
		limit = 100
	}
	limit = min(limit, maxPage)
	keys, err := s.Keys(ctx, prefix)
	if err != nil {
		return nil, 0, err
	}
	out := []KeyInfo{}
	next := ""
	for _, k := range keys {
		if k <= after {
			continue
		}
		if len(out) == limit {
			next = out[len(out)-1].Key
			break
		}
		info, err := describe(ctx, s, k)
		if err != nil {
			return nil, 0, err
		}
		if info.Type == "none" {
			continue
		}
		out = append(out, info)
	}
	return map[string]any{"keys": out, "next": next}, 0, nil
}

func describe(ctx context.Context, s kv.Store, key string) (KeyInfo, error) {
	info := KeyInfo{Key: key, TTL: -1}
	typ, err := s.Type(ctx, key)
	if err != nil {
		return info, err
	}
	info.Type = typ
	if typ == "none" {
		return info, nil
	}
	ttl, err := s.TTL(ctx, key)
	if err != nil && !errors.Is(err, kv.ErrNotFound) {
		return info, err
	}
	if ttl >= 0 {
		info.TTL = ttl.Milliseconds()
	}
	return info, nil
}

func read(ctx context.Context, s kv.Store, key string) (*Value, error) {
	info, err := describe(ctx, s, key)
	if err != nil || info.Type == "none" {
		return nil, err
	}
	out := &Value{KeyInfo: info}
	switch info.Type {
	case "string":
		b, err := s.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		out.V = encode(b)
	case "hash":
		m, err := s.HGetAll(ctx, key)
		if err != nil {
			return nil, err
		}
		fields := map[string]Encoded{}
		for f, b := range m {
			fields[f] = encode(b)
		}
		out.V = fields
	case "set":
		ms, err := s.SMembers(ctx, key)
		if err != nil {
			return nil, err
		}
		out.V = encodeAll(ms)
	case "zset":
		zs, err := s.ZRange(ctx, key, 0, -1, false)
		if err != nil {
			return nil, err
		}
		members := []Member{}
		for _, z := range zs {
			members = append(members, Member{Member: encode(z.Member), Score: z.Score})
		}
		out.V = members
	case "list":
		vs, err := s.LRange(ctx, key, 0, -1)
		if err != nil {
			return nil, err
		}
		out.V = encodeAll(vs)
	case "stream":
		es, err := s.Range(ctx, key, "-", "+", 0)
		if err != nil {
			return nil, err
		}
		entries := []Entry{}
		for _, e := range es {
			fields := map[string]Encoded{}
			for f, b := range e.Fields {
				fields[f] = encode(b)
			}
			entries = append(entries, Entry{ID: e.ID, Fields: fields})
		}
		out.V = entries
	}
	return out, nil
}

func encodeAll(bs [][]byte) []Encoded {
	out := []Encoded{}
	for _, b := range bs {
		out = append(out, encode(b))
	}
	return out
}
