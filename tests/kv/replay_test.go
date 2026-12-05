package kv_test

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swiftlylabs/weave/internal/emu"
)

type replay struct {
	mu   sync.Mutex
	data map[string][]byte
}

func newReplay() *replay { return &replay{data: map[string][]byte{}} }

type replayTx struct {
	data map[string][]byte
	temp map[string][]byte
}

func (t *replayTx) Get(key string) (*emu.Value, error) {
	raw, ok := t.temp[key]
	if !ok {
		raw = t.data[key]
	}
	if raw == nil {
		return nil, nil
	}
	return emu.Decode(raw)
}

func (t *replayTx) Put(key string, v *emu.Value) error {
	raw, err := emu.Encode(v)
	if err == nil {
		t.temp[key] = raw
	}
	return err
}

func (t *replayTx) Delete(key string) error {
	t.temp[key] = nil
	return nil
}

func (t *replayTx) Scan(prefix string, fn func(string, time.Time) error) error {
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range t.data {
			if strings.HasPrefix(k, prefix) && !yield(k) {
				return
			}
		}
	}) {
		if err := fn(k, emu.Expires(t.data[k])); err != nil {
			return err
		}
	}
	return nil
}

func (b *replay) View(fn func(emu.Tx) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fn(&replayTx{data: b.data, temp: map[string][]byte{}})
}

func (b *replay) Update(fn func(emu.Tx) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := fn(&replayTx{data: b.data, temp: map[string][]byte{}}); err != nil {
		return err
	}
	t := &replayTx{data: b.data, temp: map[string][]byte{}}
	if err := fn(t); err != nil {
		return err
	}
	for k, raw := range t.temp {
		if raw == nil {
			delete(b.data, k)
		} else {
			b.data[k] = raw
		}
	}
	return nil
}

func (b *replay) Close() error { return nil }

type replayStore struct {
	*emu.Engine
	*emu.Hub
}

func (s replayStore) Close() error {
	s.Hub.CloseAll()
	return s.Engine.Close()
}
