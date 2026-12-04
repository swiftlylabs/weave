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
	"fmt"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	mux.HandleFunc("POST /api/op", api(func(ctx context.Context, r *http.Request) (any, int, error) {
		var body opBody
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&body); err != nil {
			return nil, 0, err
		}
		err := apply(ctx, s, body)
		return map[string]bool{"ok": err == nil}, 0, err
	}))
	mux.HandleFunc("POST /api/command", api(func(ctx context.Context, r *http.Request) (any, int, error) {
		c, ok := s.(commander)
		if !ok {
			return nil, 0, errors.New("weave: the console needs a Redis or Valkey store")
		}
		var body struct {
			Command string `json:"command"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&body); err != nil {
			return nil, 0, err
		}
		args, err := splitArgs(body.Command)
		if err != nil || len(args) == 0 {
			return nil, 0, cmpErr(err, "weave: type a command")
		}
		switch strings.ToUpper(args[0]) {
		case "SUBSCRIBE", "PSUBSCRIBE", "SSUBSCRIBE", "MONITOR", "SYNC", "PSYNC":
			return nil, 0, fmt.Errorf("weave: %s keeps the connection open, so the console cannot run it", args[0])
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // a blocking command must not hold a connection forever
		defer cancel()
		anyArgs := make([]any, len(args))
		for i, a := range args {
			anyArgs[i] = a
		}
		out, err := c.Do(ctx, anyArgs...)
		return map[string]string{"out": format(out)}, 0, err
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

// commander is a store that runs raw commands. kv/redis is one, so the console works on Redis and Valkey only.
type commander interface {
	Do(ctx context.Context, args ...any) (any, error)
}

// opBody is one change to a key: op names it, and the other fields are the ones that op reads.
type opBody struct {
	Key        string             `json:"key"`
	Op         string             `json:"op"`
	Field      string             `json:"field"`
	Value      Encoded            `json:"value"`
	Score      float64            `json:"score"`
	Fields     map[string]Encoded `json:"fields"`
	TTLSeconds int64              `json:"ttlSeconds"`
}

func apply(ctx context.Context, s kv.Store, b opBody) error {
	if b.Key == "" {
		return errors.New("weave: a key is needed")
	}
	v, err := decode(b.Value)
	if err != nil {
		return err
	}
	switch b.Op {
	case "hset":
		return s.HSet(ctx, b.Key, map[string][]byte{b.Field: v})
	case "hdel":
		return s.HDel(ctx, b.Key, b.Field)
	case "sadd":
		return s.SAdd(ctx, b.Key, v)
	case "srem":
		return s.SRem(ctx, b.Key, v)
	case "zadd":
		return s.ZAdd(ctx, b.Key, kv.ZMember{Member: v, Score: b.Score})
	case "zrem":
		return s.ZRem(ctx, b.Key, v)
	case "lpush":
		return s.LPush(ctx, b.Key, v)
	case "rpush":
		return s.RPush(ctx, b.Key, v)
	case "lpop":
		_, err := s.LPop(ctx, b.Key)
		return err
	case "rpop":
		_, err := s.RPop(ctx, b.Key)
		return err
	case "xadd":
		if len(b.Fields) == 0 {
			return errors.New("weave: a stream entry needs at least one field")
		}
		fields := map[string][]byte{}
		for f, e := range b.Fields {
			if fields[f], err = decode(e); err != nil {
				return err
			}
		}
		_, err := s.Append(ctx, b.Key, fields)
		return err
	case "expire":
		if b.TTLSeconds < 0 || b.TTLSeconds > math.MaxInt64/int64(time.Second) {
			return errors.New("weave: ttlSeconds must be 0 (no expiry) or a positive number of seconds")
		}
		ok, err := s.Expire(ctx, b.Key, time.Duration(b.TTLSeconds)*time.Second)
		if err == nil && !ok {
			err = errors.New("weave: no such key")
		}
		return err
	}
	return fmt.Errorf("weave: unknown op %q", b.Op)
}

// splitArgs splits a console line as redis-cli does: on spaces, with "double quotes" (\n, \t, \r, \" and \\ escapes)
// or 'single quotes' around arguments that hold spaces.
func splitArgs(line string) ([]string, error) {
	var args []string
	var cur strings.Builder
	in := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case ' ', '\t', '\n', '\r':
			if in {
				args = append(args, cur.String())
				cur.Reset()
				in = false
			}
		case '"', '\'':
			in = true
			j := i + 1
			for ; j < len(line) && line[j] != c; j++ {
				e := line[j]
				if c == '"' && e == '\\' && j+1 < len(line) {
					j++
					e = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r'}[line[j]]
					if e == 0 {
						e = line[j]
					}
				}
				cur.WriteByte(e)
			}
			if j == len(line) {
				return nil, errors.New("weave: unterminated quote")
			}
			i = j
		default:
			in = true
			cur.WriteByte(c)
		}
	}
	if in {
		args = append(args, cur.String())
	}
	return args, nil
}

// format prints a reply the way redis-cli does.
func format(v any) string {
	switch v := v.(type) {
	case nil:
		return "(nil)"
	case string:
		if strings.Contains(v, "\n") { // INFO, CLIENT LIST and the like: redis-cli prints these as they are
			return strings.ReplaceAll(v, "\r\n", "\n")
		}
		return strconv.Quote(v)
	case int64:
		return "(integer) " + strconv.FormatInt(v, 10)
	case float64:
		return "(double) " + strconv.FormatFloat(v, 'g', -1, 64)
	case bool:
		return "(" + strconv.FormatBool(v) + ")"
	case error:
		return "(error) " + v.Error()
	case map[any]any:
		// RESP3 maps: shown as key, value pairs, sorted so the output is stable.
		keys := make([]any, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		flat := make([]any, 0, 2*len(v))
		for _, k := range keys {
			flat = append(flat, k, v[k])
		}
		return format(flat)
	case []any:
		if len(v) == 0 {
			return "(empty array)"
		}
		var b strings.Builder
		for i, e := range v {
			prefix := strconv.Itoa(i+1) + ") "
			for j, line := range strings.Split(format(e), "\n") {
				if i > 0 || j > 0 {
					b.WriteByte('\n')
				}
				if j == 0 {
					b.WriteString(prefix)
				} else {
					b.WriteString(strings.Repeat(" ", len(prefix)))
				}
				b.WriteString(line)
			}
		}
		return b.String()
	}
	return fmt.Sprint(v)
}

func cmpErr(err error, msg string) error {
	if err != nil {
		return err
	}
	return errors.New(msg)
}

func encodeAll(bs [][]byte) []Encoded {
	out := []Encoded{}
	for _, b := range bs {
		out = append(out, encode(b))
	}
	return out
}
