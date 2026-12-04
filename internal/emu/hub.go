package emu

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/swiftlylabs/weave/kv"
)

const hubBuffer = 256

// Hub is the pub/sub of one in-process store: it reaches only subscribers of that store object.
type Hub struct {
	mu   sync.Mutex
	subs map[*sub]bool
}

type sub struct {
	channels map[string]bool
	patterns []string
	out      chan kv.Message
}

func (s *sub) matches(channel string) bool {
	return s.channels[channel] || slices.ContainsFunc(s.patterns, func(p string) bool { return Glob(p, channel) })
}

func NewHub() *Hub {
	return &Hub{subs: map[*sub]bool{}}
}

// Publish never blocks: a subscriber whose buffer is full drops the newest message, and the count only includes
// subscribers that received it.
func (h *Hub) Publish(_ context.Context, channel string, msg []byte) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var n int64
	for s := range h.subs {
		if !s.matches(channel) {
			continue
		}
		select {
		case s.out <- kv.Message{Channel: channel, Payload: bytes.Clone(msg)}:
			n++
		default:
		}
	}
	return n, nil
}

func (h *Hub) Subscribe(_ context.Context, channels ...string) (kv.Subscription, error) {
	if len(channels) == 0 {
		return nil, errors.New("weave: subscribe needs at least one channel")
	}
	s := &sub{channels: map[string]bool{}, out: make(chan kv.Message, hubBuffer)}
	for _, c := range channels {
		s.channels[c] = true
	}
	return h.add(s), nil
}

func (h *Hub) PSubscribe(_ context.Context, patterns ...string) (kv.Subscription, error) {
	if len(patterns) == 0 {
		return nil, errors.New("weave: psubscribe needs at least one pattern")
	}
	return h.add(&sub{patterns: slices.Clone(patterns), out: make(chan kv.Message, hubBuffer)}), nil
}

func (h *Hub) add(s *sub) kv.Subscription {
	h.mu.Lock()
	h.subs[s] = true
	h.mu.Unlock()
	return &subscription{hub: h, s: s}
}

func (h *Hub) CloseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		delete(h.subs, s)
		close(s.out)
	}
}

type subscription struct {
	hub *Hub
	s   *sub
}

func (u *subscription) Messages() <-chan kv.Message {
	return u.s.out
}

func (u *subscription) Close() error {
	u.hub.mu.Lock()
	defer u.hub.mu.Unlock()
	if u.hub.subs[u.s] {
		delete(u.hub.subs, u.s)
		close(u.s.out)
	}
	return nil
}
