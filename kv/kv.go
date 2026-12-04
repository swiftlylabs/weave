package kv

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrNotFound    = errors.New("weave: key not found")
	ErrWrongType   = errors.New("weave: key holds another type of value")
	ErrNoGroup     = errors.New("weave: no such consumer group")
	ErrGroupExists = errors.New("weave: consumer group already exists")
)

type ZMember struct {
	Member []byte
	Score  float64
}

// Store is a key-value database with Redis's data types. A ttl of 0 or less means no expiry. Keys returns live keys in
// sorted order. Empty hashes, sets, sorted sets and lists disappear, and using a key of another type is ErrWrongType.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error)
	GetMany(ctx context.Context, keys ...string) ([][]byte, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	SetNX(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	Delete(ctx context.Context, keys ...string) error
	Keys(ctx context.Context, prefix string) ([]string, error)
	Expire(ctx context.Context, key string, ttl time.Duration) (bool, error)
	TTL(ctx context.Context, key string) (time.Duration, error)
	Incr(ctx context.Context, key string, by int64) (int64, error)

	HSet(ctx context.Context, key string, fields map[string][]byte) error
	HGet(ctx context.Context, key, field string) ([]byte, error)
	HGetAll(ctx context.Context, key string) (map[string][]byte, error)
	HDel(ctx context.Context, key string, fields ...string) error

	SAdd(ctx context.Context, key string, members ...[]byte) error
	SRem(ctx context.Context, key string, members ...[]byte) error
	SMembers(ctx context.Context, key string) ([][]byte, error)
	SIsMember(ctx context.Context, key string, member []byte) (bool, error)

	ZAdd(ctx context.Context, key string, members ...ZMember) error
	ZRem(ctx context.Context, key string, members ...[]byte) error
	ZRange(ctx context.Context, key string, start, stop int64, rev bool) ([]ZMember, error)
	ZRangeByScore(ctx context.Context, key string, min, max float64) ([]ZMember, error)
	ZScore(ctx context.Context, key string, member []byte) (float64, error)

	LPush(ctx context.Context, key string, values ...[]byte) error
	RPush(ctx context.Context, key string, values ...[]byte) error
	LPop(ctx context.Context, key string) ([]byte, error)
	RPop(ctx context.Context, key string) ([]byte, error)
	LRange(ctx context.Context, key string, start, stop int64) ([][]byte, error)
	LLen(ctx context.Context, key string) (int64, error)

	Append(ctx context.Context, key string, fields map[string][]byte) (string, error)
	Range(ctx context.Context, key, from, to string, count int64) ([]Entry, error)
	StreamLen(ctx context.Context, key string) (int64, error)
	Trim(ctx context.Context, key string, maxLen int64) (int64, error)
	GroupCreate(ctx context.Context, key, group, startID string) error
	GroupRead(ctx context.Context, key, group, consumer string, count int64) ([]Entry, error)
	Ack(ctx context.Context, key, group string, ids ...string) (int64, error)
	Pending(ctx context.Context, key, group string) ([]PendingEntry, error)

	Type(ctx context.Context, key string) (string, error)

	Close() error
}

type Entry struct {
	ID     string
	Fields map[string][]byte
}

type PendingEntry struct {
	ID       string
	Consumer string
}

type Message struct {
	Channel string
	Payload []byte
}

type Subscription interface {
	Messages() <-chan Message
	Close() error
}

// Bus is publish/subscribe. It is separate from Store because not every store can offer it: memory and bolt deliver
// only within the process that holds the store, Redis and Valkey deliver to every client.
type Bus interface {
	Publish(ctx context.Context, channel string, msg []byte) (int64, error)
	Subscribe(ctx context.Context, channels ...string) (Subscription, error)
	PSubscribe(ctx context.Context, patterns ...string) (Subscription, error)
}

func GetJSON[T any](ctx context.Context, s Store, key string) (T, error) {
	var v T
	b, err := s.Get(ctx, key)
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	return v, err
}

func SetJSON(ctx context.Context, s Store, key string, v any, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Set(ctx, key, b, ttl)
}
