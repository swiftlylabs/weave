// Package emu implements kv.Store with Redis semantics over a simple transactional backend, for the memory and bolt stores.
package emu

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/swiftlylabs/weave/kv"
)

type Kind byte

const (
	String Kind = iota
	Hash
	Set
	ZSet
	List
	Stream
)

var typeNames = [...]string{"string", "hash", "set", "zset", "list", "stream"}

type Value struct {
	Kind    Kind
	Expires time.Time
	Str     []byte
	Hash    map[string][]byte
	Set     map[string]bool
	ZSet    map[string]float64
	List    [][]byte
	Stream  []kv.Entry
	LastMS  uint64
	LastSeq uint64
	Groups  map[string]*Group
}

func (v *Value) live(now time.Time) bool {
	return v != nil && (v.Expires.IsZero() || now.Before(v.Expires))
}

func (v *Value) empty() bool {
	switch v.Kind {
	case Hash:
		return len(v.Hash) == 0
	case Set:
		return len(v.Set) == 0
	case ZSet:
		return len(v.ZSet) == 0
	case List:
		return len(v.List) == 0
	case Stream:
		return len(v.Stream) == 0 && len(v.Groups) == 0
	}
	return false
}

// Tx.Get returns nil for a missing key; expired values are filtered here, not by the backend.
type Tx interface {
	Get(key string) (*Value, error)
	Put(key string, v *Value) error
	Delete(key string) error
	Scan(prefix string, fn func(key string, expires time.Time) error) error
}

type Backend interface {
	View(fn func(Tx) error) error
	Update(fn func(Tx) error) error
	Close() error
}

type Engine struct {
	b Backend
}

func New(b Backend) *Engine {
	return &Engine{b: b}
}

func (e *Engine) Close() error {
	return e.b.Close()
}

func get(tx Tx, key string) (*Value, error) {
	v, err := tx.Get(key)
	if err != nil || !v.live(time.Now()) {
		return nil, err
	}
	return v, nil
}

func typed(tx Tx, key string, kind Kind) (*Value, error) {
	v, err := get(tx, key)
	if err == nil && v != nil && v.Kind != kind {
		return nil, kv.ErrWrongType
	}
	return v, err
}

func (e *Engine) read(key string, kind Kind, fn func(v *Value) error) error {
	return e.b.View(func(tx Tx) error {
		v, err := typed(tx, key, kind)
		if err != nil {
			return err
		}
		return fn(v)
	})
}

// write creates the value when missing and deletes it when an operation leaves a collection empty.
func (e *Engine) write(key string, kind Kind, fn func(v *Value) error) error {
	return e.b.Update(func(tx Tx) error {
		v, err := typed(tx, key, kind)
		if err != nil {
			return err
		}
		if v == nil {
			v = &Value{Kind: kind}
		}
		switch {
		case kind == Hash && v.Hash == nil:
			v.Hash = map[string][]byte{}
		case kind == Set && v.Set == nil:
			v.Set = map[string]bool{}
		case kind == ZSet && v.ZSet == nil:
			v.ZSet = map[string]float64{}
		}
		if err := fn(v); err != nil {
			return err
		}
		if v.empty() {
			return tx.Delete(key)
		}
		return tx.Put(key, v)
	})
}

func expiry(ttl time.Duration) time.Time {
	if ttl <= 0 {
		return time.Time{}
	}
	return time.Now().Add(ttl)
}

func (e *Engine) Get(_ context.Context, key string) ([]byte, error) {
	var out []byte
	err := e.read(key, String, func(v *Value) error {
		if v == nil {
			return kv.ErrNotFound
		}
		out = bytes.Clone(v.Str)
		if out == nil {
			out = []byte{}
		}
		return nil
	})
	return out, err
}

func (e *Engine) GetMany(_ context.Context, keys ...string) ([][]byte, error) {
	out := make([][]byte, len(keys))
	err := e.b.View(func(tx Tx) error {
		for i, k := range keys {
			v, err := get(tx, k)
			if err != nil {
				return err
			}
			if v != nil && v.Kind == String {
				out[i] = append([]byte{}, v.Str...)
			}
		}
		return nil
	})
	return out, err
}

func (e *Engine) Set(_ context.Context, key string, value []byte, ttl time.Duration) error {
	return e.b.Update(func(tx Tx) error {
		return tx.Put(key, &Value{Kind: String, Str: bytes.Clone(value), Expires: expiry(ttl)})
	})
}

func (e *Engine) SetNX(_ context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	set := false
	err := e.b.Update(func(tx Tx) error {
		if v, err := get(tx, key); err != nil || v != nil {
			return err
		}
		set = true
		return tx.Put(key, &Value{Kind: String, Str: bytes.Clone(value), Expires: expiry(ttl)})
	})
	return set && err == nil, err
}

func (e *Engine) Delete(_ context.Context, keys ...string) error {
	return e.b.Update(func(tx Tx) error {
		for _, k := range keys {
			if err := tx.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *Engine) Keys(_ context.Context, prefix string) ([]string, error) {
	out := []string{}
	err := e.b.View(func(tx Tx) error {
		now := time.Now()
		return tx.Scan(prefix, func(key string, expires time.Time) error {
			if expires.IsZero() || now.Before(expires) {
				out = append(out, key)
			}
			return nil
		})
	})
	slices.Sort(out)
	return out, err
}

func (e *Engine) Expire(_ context.Context, key string, ttl time.Duration) (bool, error) {
	found := false
	err := e.b.Update(func(tx Tx) error {
		v, err := get(tx, key)
		if err != nil || v == nil {
			return err
		}
		found = true
		v.Expires = expiry(ttl)
		return tx.Put(key, v)
	})
	return found, err
}

func (e *Engine) TTL(_ context.Context, key string) (time.Duration, error) {
	var ttl time.Duration
	err := e.b.View(func(tx Tx) error {
		v, err := get(tx, key)
		switch {
		case err != nil:
			return err
		case v == nil:
			return kv.ErrNotFound
		case v.Expires.IsZero():
			ttl = -1
		default:
			ttl = time.Until(v.Expires)
		}
		return nil
	})
	return ttl, err
}

func (e *Engine) Incr(_ context.Context, key string, by int64) (int64, error) {
	var n int64
	err := e.write(key, String, func(v *Value) error {
		if len(v.Str) > 0 {
			cur, err := strconv.ParseInt(string(v.Str), 10, 64)
			if err != nil {
				return errors.New("weave: value is not an integer")
			}
			n = cur
		}
		n += by
		v.Str = strconv.AppendInt(nil, n, 10)
		return nil
	})
	return n, err
}

func (e *Engine) HSet(_ context.Context, key string, fields map[string][]byte) error {
	if len(fields) == 0 {
		return nil
	}
	return e.write(key, Hash, func(v *Value) error {
		for f, b := range fields {
			v.Hash[f] = bytes.Clone(b)
		}
		return nil
	})
}

func (e *Engine) HGet(_ context.Context, key, field string) ([]byte, error) {
	var out []byte
	err := e.read(key, Hash, func(v *Value) error {
		b, ok := []byte(nil), false
		if v != nil {
			b, ok = v.Hash[field]
		}
		if !ok {
			return kv.ErrNotFound
		}
		out = append([]byte{}, b...)
		return nil
	})
	return out, err
}

func (e *Engine) HGetAll(_ context.Context, key string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := e.read(key, Hash, func(v *Value) error {
		if v != nil {
			for f, b := range v.Hash {
				out[f] = append([]byte{}, b...)
			}
		}
		return nil
	})
	return out, err
}

func (e *Engine) HDel(_ context.Context, key string, fields ...string) error {
	return e.write(key, Hash, func(v *Value) error {
		for _, f := range fields {
			delete(v.Hash, f)
		}
		return nil
	})
}

func (e *Engine) SAdd(_ context.Context, key string, members ...[]byte) error {
	if len(members) == 0 {
		return nil
	}
	return e.write(key, Set, func(v *Value) error {
		for _, m := range members {
			v.Set[string(m)] = true
		}
		return nil
	})
}

func (e *Engine) SRem(_ context.Context, key string, members ...[]byte) error {
	return e.write(key, Set, func(v *Value) error {
		for _, m := range members {
			delete(v.Set, string(m))
		}
		return nil
	})
}

func (e *Engine) SMembers(_ context.Context, key string) ([][]byte, error) {
	out := [][]byte{}
	err := e.read(key, Set, func(v *Value) error {
		if v != nil {
			for _, m := range slices.Sorted(maps.Keys(v.Set)) {
				out = append(out, []byte(m))
			}
		}
		return nil
	})
	return out, err
}

func (e *Engine) SIsMember(_ context.Context, key string, member []byte) (bool, error) {
	ok := false
	err := e.read(key, Set, func(v *Value) error {
		ok = v != nil && v.Set[string(member)]
		return nil
	})
	return ok, err
}

func (e *Engine) ZAdd(_ context.Context, key string, members ...kv.ZMember) error {
	if len(members) == 0 {
		return nil
	}
	return e.write(key, ZSet, func(v *Value) error {
		for _, m := range members {
			v.ZSet[string(m.Member)] = m.Score
		}
		return nil
	})
}

func (e *Engine) ZRem(_ context.Context, key string, members ...[]byte) error {
	return e.write(key, ZSet, func(v *Value) error {
		for _, m := range members {
			delete(v.ZSet, string(m))
		}
		return nil
	})
}

func sorted(v *Value) []kv.ZMember {
	out := []kv.ZMember{}
	if v == nil {
		return out
	}
	for m, s := range v.ZSet {
		out = append(out, kv.ZMember{Member: []byte(m), Score: s})
	}
	slices.SortFunc(out, func(a, b kv.ZMember) int {
		return cmp.Or(cmp.Compare(a.Score, b.Score), bytes.Compare(a.Member, b.Member))
	})
	return out
}

func (e *Engine) ZRange(_ context.Context, key string, start, stop int64, rev bool) ([]kv.ZMember, error) {
	var out []kv.ZMember
	err := e.read(key, ZSet, func(v *Value) error {
		all := sorted(v)
		if rev {
			slices.Reverse(all)
		}
		out = span(all, start, stop)
		return nil
	})
	return out, err
}

func (e *Engine) ZRangeByScore(_ context.Context, key string, min, max float64) ([]kv.ZMember, error) {
	out := []kv.ZMember{}
	err := e.read(key, ZSet, func(v *Value) error {
		for _, m := range sorted(v) {
			if m.Score >= min && m.Score <= max {
				out = append(out, m)
			}
		}
		return nil
	})
	return out, err
}

func (e *Engine) ZScore(_ context.Context, key string, member []byte) (float64, error) {
	var score float64
	err := e.read(key, ZSet, func(v *Value) error {
		s, ok := 0.0, false
		if v != nil {
			s, ok = v.ZSet[string(member)]
		}
		if !ok {
			return kv.ErrNotFound
		}
		score = s
		return nil
	})
	return score, err
}

func (e *Engine) LPush(_ context.Context, key string, values ...[]byte) error {
	if len(values) == 0 {
		return nil
	}
	return e.write(key, List, func(v *Value) error {
		front := make([][]byte, len(values))
		for i, b := range values {
			front[len(values)-1-i] = bytes.Clone(b)
		}
		v.List = append(front, v.List...)
		return nil
	})
}

func (e *Engine) RPush(_ context.Context, key string, values ...[]byte) error {
	if len(values) == 0 {
		return nil
	}
	return e.write(key, List, func(v *Value) error {
		for _, b := range values {
			v.List = append(v.List, bytes.Clone(b))
		}
		return nil
	})
}

func (e *Engine) pop(key string, front bool) ([]byte, error) {
	var out []byte
	err := e.write(key, List, func(v *Value) error {
		if len(v.List) == 0 {
			return kv.ErrNotFound
		}
		if front {
			out, v.List = v.List[0], v.List[1:]
		} else {
			out, v.List = v.List[len(v.List)-1], v.List[:len(v.List)-1]
		}
		out = append([]byte{}, out...)
		return nil
	})
	return out, err
}

func (e *Engine) LPop(_ context.Context, key string) ([]byte, error) {
	return e.pop(key, true)
}

func (e *Engine) RPop(_ context.Context, key string) ([]byte, error) {
	return e.pop(key, false)
}

func (e *Engine) LRange(_ context.Context, key string, start, stop int64) ([][]byte, error) {
	out := [][]byte{}
	err := e.read(key, List, func(v *Value) error {
		if v != nil {
			for _, b := range span(v.List, start, stop) {
				out = append(out, append([]byte{}, b...))
			}
		}
		return nil
	})
	return out, err
}

func (e *Engine) LLen(_ context.Context, key string) (int64, error) {
	var n int64
	err := e.read(key, List, func(v *Value) error {
		if v != nil {
			n = int64(len(v.List))
		}
		return nil
	})
	return n, err
}

func span[T any](all []T, start, stop int64) []T {
	n := int64(len(all))
	if start < 0 {
		start = max(n+start, 0)
	}
	if stop < 0 {
		stop = n + stop
	}
	stop = min(stop, n-1)
	if start > stop {
		return []T{}
	}
	return slices.Clone(all[start : stop+1])
}

func (e *Engine) Type(_ context.Context, key string) (string, error) {
	out := "none"
	err := e.b.View(func(tx Tx) error {
		v, err := get(tx, key)
		if err == nil && v != nil {
			out = typeNames[v.Kind]
		}
		return err
	})
	return out, err
}
