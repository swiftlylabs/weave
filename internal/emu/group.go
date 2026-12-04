package emu

import (
	"context"
	"slices"

	"github.com/swiftlylabs/weave/kv"
)

// Group is a consumer group of a stream: the last entry handed out and, per entry not yet acknowledged, its consumer.
type Group struct {
	LastMS, LastSeq uint64
	Pending         map[string]string
}

func (v *Value) group(name string) *Group {
	if v == nil {
		return nil
	}
	return v.Groups[name]
}

func (e *Engine) GroupCreate(_ context.Context, key, group, start string) error {
	return e.write(key, Stream, func(v *Value) error {
		if v.Groups[group] != nil {
			return kv.ErrGroupExists
		}
		last := id{v.LastMS, v.LastSeq}
		if start != "$" {
			var err error
			if last, err = parseID(start, 0); err != nil {
				return err
			}
		}
		if v.Groups == nil {
			v.Groups = map[string]*Group{}
		}
		v.Groups[group] = &Group{LastMS: last.ms, LastSeq: last.seq, Pending: map[string]string{}}
		return nil
	})
}

func (e *Engine) GroupRead(_ context.Context, key, group, consumer string, count int64) ([]kv.Entry, error) {
	out := []kv.Entry{}
	err := e.b.Update(func(tx Tx) error {
		v, err := typed(tx, key, Stream)
		if err != nil {
			return err
		}
		g := v.group(group)
		if g == nil {
			return kv.ErrNoGroup
		}
		if g.Pending == nil {
			g.Pending = map[string]string{}
		}
		for _, en := range v.Stream {
			i, _ := parseID(en.ID, 0)
			if !(id{g.LastMS, g.LastSeq}).less(i) {
				continue
			}
			g.LastMS, g.LastSeq = i.ms, i.seq
			g.Pending[en.ID] = consumer
			out = append(out, kv.Entry{ID: en.ID, Fields: cloneFields(en.Fields)})
			if count > 0 && int64(len(out)) == count {
				break
			}
		}
		if len(out) == 0 {
			return nil
		}
		return tx.Put(key, v)
	})
	return out, err
}

// Ack answers 0 for a missing key or group, as XACK does.
func (e *Engine) Ack(_ context.Context, key, group string, ids ...string) (int64, error) {
	var n int64
	err := e.b.Update(func(tx Tx) error {
		v, err := typed(tx, key, Stream)
		if err != nil {
			return err
		}
		g := v.group(group)
		if g == nil {
			return nil
		}
		for _, s := range ids {
			i, err := parseID(s, 0)
			if err != nil {
				return err
			}
			if _, ok := g.Pending[i.String()]; ok {
				delete(g.Pending, i.String())
				n++
			}
		}
		if n == 0 {
			return nil
		}
		return tx.Put(key, v)
	})
	return n, err
}

func (e *Engine) Pending(_ context.Context, key, group string) ([]kv.PendingEntry, error) {
	out := []kv.PendingEntry{}
	err := e.read(key, Stream, func(v *Value) error {
		g := v.group(group)
		if g == nil {
			return kv.ErrNoGroup
		}
		for s, consumer := range g.Pending {
			out = append(out, kv.PendingEntry{ID: s, Consumer: consumer})
		}
		slices.SortFunc(out, func(a, b kv.PendingEntry) int {
			x, _ := parseID(a.ID, 0)
			y, _ := parseID(b.ID, 0)
			switch {
			case x.less(y):
				return -1
			case y.less(x):
				return 1
			}
			return 0
		})
		return nil
	})
	return out, err
}
