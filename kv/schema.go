package kv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

type Option func(*keyspace)

// TTL sets a keyspace's expiry. Models use it on every Set and Insert; collections and counters refresh it after
// every write, so a key expires ttl after it was last written.
func TTL(d time.Duration) Option {
	return func(k *keyspace) { k.ttl = d }
}

type keyspace struct {
	prefix string
	ttl    time.Duration
}

func newKeyspace(prefix string, opts []Option) keyspace {
	k := keyspace{prefix: prefix}
	for _, o := range opts {
		o(&k)
	}
	return k
}

func (k keyspace) Key(id string) string {
	return k.prefix + id
}

func (k keyspace) Delete(ctx context.Context, s Store, ids ...string) error {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = k.Key(id)
	}
	return s.Delete(ctx, keys...)
}

func (k keyspace) Expire(ctx context.Context, s Store, id string, ttl time.Duration) (bool, error) {
	return s.Expire(ctx, k.Key(id), ttl)
}

func (k keyspace) IDs(ctx context.Context, s Store) ([]string, error) {
	keys, err := s.Keys(ctx, k.prefix)
	for i, key := range keys {
		keys[i] = strings.TrimPrefix(key, k.prefix)
	}
	return keys, err
}

func (k keyspace) touch(ctx context.Context, s Store, id string, err error) error {
	if err == nil && k.ttl > 0 {
		_, err = s.Expire(ctx, k.Key(id), k.ttl)
	}
	return err
}

// strings and []byte are stored as they are, so they read well in redis-cli; everything else is JSON.
func encode[V any](v V) ([]byte, error) {
	switch x := any(v).(type) {
	case string:
		return []byte(x), nil
	case []byte:
		return bytes.Clone(x), nil
	}
	return json.Marshal(v)
}

func decode[V any](b []byte) (V, error) {
	var v V
	switch p := any(&v).(type) {
	case *string:
		*p = string(b)
	case *[]byte:
		*p = b
	default:
		return v, json.Unmarshal(b, &v)
	}
	return v, nil
}

func encodeAll[V any](vs []V) ([][]byte, error) {
	out := make([][]byte, len(vs))
	for i, v := range vs {
		b, err := encode(v)
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

func decodeAll[V any](bs [][]byte, err error) ([]V, error) {
	if err != nil {
		return nil, err
	}
	out := make([]V, len(bs))
	for i, b := range bs {
		if out[i], err = decode[V](b); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func decodeOne[V any](b []byte, err error) (V, error) {
	if err != nil {
		var zero V
		return zero, err
	}
	return decode[V](b)
}

type Model[T any] struct{ keyspace }

func NewModel[T any](prefix string, opts ...Option) Model[T] {
	return Model[T]{newKeyspace(prefix, opts)}
}

func (m Model[T]) Get(ctx context.Context, s Store, id string) (T, error) {
	return decodeOne[T](s.Get(ctx, m.Key(id)))
}

func (m Model[T]) Set(ctx context.Context, s Store, id string, v T) error {
	b, err := encode(v)
	if err != nil {
		return err
	}
	return s.Set(ctx, m.Key(id), b, m.ttl)
}

func (m Model[T]) Insert(ctx context.Context, s Store, id string, v T) (bool, error) {
	b, err := encode(v)
	if err != nil {
		return false, err
	}
	return s.SetNX(ctx, m.Key(id), b, m.ttl)
}

func (m Model[T]) All(ctx context.Context, s Store) (map[string]T, error) {
	ids, err := m.IDs(ctx, s)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = m.Key(id)
	}
	vals, err := s.GetMany(ctx, keys...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]T, len(ids))
	for i, b := range vals {
		// nil: expired or deleted since Keys ran.
		if b == nil {
			continue
		}
		if out[ids[i]], err = decode[T](b); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type Hash[V any] struct{ keyspace }

func NewHash[V any](prefix string, opts ...Option) Hash[V] {
	return Hash[V]{newKeyspace(prefix, opts)}
}

func (h Hash[V]) Set(ctx context.Context, s Store, id, field string, v V) error {
	return h.SetMany(ctx, s, id, map[string]V{field: v})
}

func (h Hash[V]) SetMany(ctx context.Context, s Store, id string, fields map[string]V) error {
	raw := make(map[string][]byte, len(fields))
	for f, v := range fields {
		b, err := encode(v)
		if err != nil {
			return err
		}
		raw[f] = b
	}
	return h.touch(ctx, s, id, s.HSet(ctx, h.Key(id), raw))
}

func (h Hash[V]) Get(ctx context.Context, s Store, id, field string) (V, error) {
	return decodeOne[V](s.HGet(ctx, h.Key(id), field))
}

func (h Hash[V]) All(ctx context.Context, s Store, id string) (map[string]V, error) {
	raw, err := s.HGetAll(ctx, h.Key(id))
	if err != nil {
		return nil, err
	}
	out := make(map[string]V, len(raw))
	for f, b := range raw {
		if out[f], err = decode[V](b); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (h Hash[V]) Remove(ctx context.Context, s Store, id string, fields ...string) error {
	return s.HDel(ctx, h.Key(id), fields...)
}

type Set[V any] struct{ keyspace }

func NewSet[V any](prefix string, opts ...Option) Set[V] {
	return Set[V]{newKeyspace(prefix, opts)}
}

func (st Set[V]) Add(ctx context.Context, s Store, id string, vs ...V) error {
	bs, err := encodeAll(vs)
	if err != nil {
		return err
	}
	return st.touch(ctx, s, id, s.SAdd(ctx, st.Key(id), bs...))
}

func (st Set[V]) Remove(ctx context.Context, s Store, id string, vs ...V) error {
	bs, err := encodeAll(vs)
	if err != nil {
		return err
	}
	return s.SRem(ctx, st.Key(id), bs...)
}

func (st Set[V]) Members(ctx context.Context, s Store, id string) ([]V, error) {
	return decodeAll[V](s.SMembers(ctx, st.Key(id)))
}

func (st Set[V]) Has(ctx context.Context, s Store, id string, v V) (bool, error) {
	b, err := encode(v)
	if err != nil {
		return false, err
	}
	return s.SIsMember(ctx, st.Key(id), b)
}

type Scored[V any] struct {
	Value V
	Score float64
}

type SortedSet[V any] struct{ keyspace }

func NewSortedSet[V any](prefix string, opts ...Option) SortedSet[V] {
	return SortedSet[V]{newKeyspace(prefix, opts)}
}

func (z SortedSet[V]) Add(ctx context.Context, s Store, id string, score float64, v V) error {
	b, err := encode(v)
	if err != nil {
		return err
	}
	return z.touch(ctx, s, id, s.ZAdd(ctx, z.Key(id), ZMember{Member: b, Score: score}))
}

func (z SortedSet[V]) Remove(ctx context.Context, s Store, id string, vs ...V) error {
	bs, err := encodeAll(vs)
	if err != nil {
		return err
	}
	return s.ZRem(ctx, z.Key(id), bs...)
}

func (z SortedSet[V]) Range(ctx context.Context, s Store, id string, start, stop int64, rev bool) ([]Scored[V], error) {
	return scored[V](s.ZRange(ctx, z.Key(id), start, stop, rev))
}

func (z SortedSet[V]) RangeByScore(ctx context.Context, s Store, id string, min, max float64) ([]Scored[V], error) {
	return scored[V](s.ZRangeByScore(ctx, z.Key(id), min, max))
}

func (z SortedSet[V]) Score(ctx context.Context, s Store, id string, v V) (float64, error) {
	b, err := encode(v)
	if err != nil {
		return 0, err
	}
	return s.ZScore(ctx, z.Key(id), b)
}

func scored[V any](ms []ZMember, err error) ([]Scored[V], error) {
	if err != nil {
		return nil, err
	}
	out := make([]Scored[V], len(ms))
	for i, m := range ms {
		if out[i].Value, err = decode[V](m.Member); err != nil {
			return nil, err
		}
		out[i].Score = m.Score
	}
	return out, nil
}

// List pushes to the back with Push; Pop takes from the back (a stack) and PopFront from the front (a queue).
type List[V any] struct{ keyspace }

func NewList[V any](prefix string, opts ...Option) List[V] {
	return List[V]{newKeyspace(prefix, opts)}
}

func (l List[V]) Push(ctx context.Context, s Store, id string, vs ...V) error {
	bs, err := encodeAll(vs)
	if err != nil {
		return err
	}
	return l.touch(ctx, s, id, s.RPush(ctx, l.Key(id), bs...))
}

func (l List[V]) PushFront(ctx context.Context, s Store, id string, vs ...V) error {
	bs, err := encodeAll(vs)
	if err != nil {
		return err
	}
	return l.touch(ctx, s, id, s.LPush(ctx, l.Key(id), bs...))
}

func (l List[V]) Pop(ctx context.Context, s Store, id string) (V, error) {
	return decodeOne[V](s.RPop(ctx, l.Key(id)))
}

func (l List[V]) PopFront(ctx context.Context, s Store, id string) (V, error) {
	return decodeOne[V](s.LPop(ctx, l.Key(id)))
}

func (l List[V]) Range(ctx context.Context, s Store, id string, start, stop int64) ([]V, error) {
	return decodeAll[V](s.LRange(ctx, l.Key(id), start, stop))
}

func (l List[V]) Len(ctx context.Context, s Store, id string) (int64, error) {
	return s.LLen(ctx, l.Key(id))
}

type Counter struct{ keyspace }

func NewCounter(prefix string, opts ...Option) Counter {
	return Counter{newKeyspace(prefix, opts)}
}

func (c Counter) Incr(ctx context.Context, s Store, id string, by int64) (int64, error) {
	n, err := s.Incr(ctx, c.Key(id), by)
	return n, c.touch(ctx, s, id, err)
}

func (c Counter) Get(ctx context.Context, s Store, id string) (int64, error) {
	b, err := s.Get(ctx, c.Key(id))
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(b), 10, 64)
}
