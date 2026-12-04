package memory

import (
	"strings"
	"sync"
	"time"

	"github.com/swiftlylabs/weave/internal/emu"
	"github.com/swiftlylabs/weave/kv"
)

type Store struct {
	*emu.Engine
	*emu.Hub
}

var (
	_ kv.Store = (*Store)(nil)
	_ kv.Bus   = (*Store)(nil)
)

func New() *Store {
	return &Store{emu.New(&backend{data: map[string]*emu.Value{}}), emu.NewHub()}
}

func (s *Store) Close() error {
	s.Hub.CloseAll()
	return s.Engine.Close()
}

type backend struct {
	mu        sync.Mutex
	data      map[string]*emu.Value
	lastSweep time.Time
}

func (b *backend) View(fn func(emu.Tx) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return fn(b)
}

func (b *backend) Update(fn func(emu.Tx) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := time.Now(); now.Sub(b.lastSweep) >= time.Minute {
		b.lastSweep = now
		for k, v := range b.data {
			if !v.Expires.IsZero() && !now.Before(v.Expires) {
				delete(b.data, k)
			}
		}
	}
	return fn(b)
}

func (b *backend) Close() error {
	return nil
}

func (b *backend) Get(key string) (*emu.Value, error) {
	return b.data[key], nil
}

func (b *backend) Put(key string, v *emu.Value) error {
	b.data[key] = v
	return nil
}

func (b *backend) Delete(key string) error {
	delete(b.data, key)
	return nil
}

func (b *backend) Scan(prefix string, fn func(string, time.Time) error) error {
	for k, v := range b.data {
		if strings.HasPrefix(k, prefix) {
			if err := fn(k, v.Expires); err != nil {
				return err
			}
		}
	}
	return nil
}
