package emu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/swiftlylabs/weave/kv"
)

type id struct{ ms, seq uint64 }

func (i id) less(o id) bool { return i.ms < o.ms || i.ms == o.ms && i.seq < o.seq }

func (i id) String() string {
	return strconv.FormatUint(i.ms, 10) + "-" + strconv.FormatUint(i.seq, 10)
}

func parseID(s string, seq uint64) (id, error) {
	ms, rest, hasSeq := strings.Cut(s, "-")
	m, err := strconv.ParseUint(ms, 10, 64)
	if err != nil {
		return id{}, fmt.Errorf("weave: invalid stream ID %q", s)
	}
	if !hasSeq {
		return id{m, seq}, nil
	}
	q, err := strconv.ParseUint(rest, 10, 64)
	if err != nil {
		return id{}, fmt.Errorf("weave: invalid stream ID %q", s)
	}
	return id{m, q}, nil
}

func (e *Engine) Append(_ context.Context, key string, fields map[string][]byte) (string, error) {
	if len(fields) == 0 {
		return "", errors.New("weave: a stream entry needs at least one field")
	}
	var out string
	err := e.write(key, Stream, func(v *Value) error {
		next := id{ms: uint64(time.Now().UnixMilli())}
		if last := (id{v.LastMS, v.LastSeq}); next.ms <= last.ms {
			next = id{last.ms, last.seq + 1}
		}
		v.Stream = append(v.Stream, kv.Entry{ID: next.String(), Fields: cloneFields(fields)})
		v.LastMS, v.LastSeq = next.ms, next.seq
		out = next.String()
		return nil
	})
	return out, err
}

func (e *Engine) Range(_ context.Context, key, from, to string, count int64) ([]kv.Entry, error) {
	lo, hi := id{}, id{math.MaxUint64, math.MaxUint64}
	var err error
	if from != "-" {
		if lo, err = parseID(from, 0); err != nil {
			return nil, err
		}
	}
	if to != "+" {
		if hi, err = parseID(to, math.MaxUint64); err != nil {
			return nil, err
		}
	}
	out := []kv.Entry{}
	err = e.read(key, Stream, func(v *Value) error {
		if v == nil {
			return nil
		}
		for _, en := range v.Stream {
			i, _ := parseID(en.ID, 0)
			if i.less(lo) || hi.less(i) {
				continue
			}
			out = append(out, kv.Entry{ID: en.ID, Fields: cloneFields(en.Fields)})
			if count > 0 && int64(len(out)) == count {
				break
			}
		}
		return nil
	})
	return out, err
}

func cloneFields(fields map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(fields))
	for f, b := range fields {
		out[f] = bytes.Clone(b)
	}
	return out
}

func (e *Engine) StreamLen(_ context.Context, key string) (int64, error) {
	var n int64
	err := e.read(key, Stream, func(v *Value) error {
		if v != nil {
			n = int64(len(v.Stream))
		}
		return nil
	})
	return n, err
}

func (e *Engine) Trim(_ context.Context, key string, maxLen int64) (int64, error) {
	if maxLen < 0 {
		return 0, errors.New("weave: stream length cannot be negative")
	}
	var removed int64
	err := e.write(key, Stream, func(v *Value) error {
		removed = 0
		if n := int64(len(v.Stream)) - maxLen; n > 0 {
			removed = n
			v.Stream = slices.Clone(v.Stream[n:])
		}
		return nil
	})
	return removed, err
}
