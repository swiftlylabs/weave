package redis

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"github.com/swiftlylabs/weave/kv"
)

// Store works with Redis and Valkey, which speak the same protocol, on a single node, sentinel or cluster.
// A *goredis.Ring is not supported: Keys would only see one shard.
type Store struct {
	c goredis.UniversalClient
}

func New(c goredis.UniversalClient) *Store {
	return &Store{c: c}
}

func Open(url string) (*Store, error) {
	opts, err := goredis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	return New(goredis.NewClient(opts)), nil
}

func OpenCluster(url string) (*Store, error) {
	opts, err := goredis.ParseClusterURL(url)
	if err != nil {
		return nil, err
	}
	return New(goredis.NewClusterClient(opts)), nil
}

func wrap(err error) error {
	switch {
	case errors.Is(err, goredis.Nil):
		return kv.ErrNotFound
	case err != nil && strings.HasPrefix(err.Error(), "WRONGTYPE"):
		return kv.ErrWrongType
	case err != nil && strings.HasPrefix(err.Error(), "NOGROUP"):
		return kv.ErrNoGroup
	case err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP"):
		return kv.ErrGroupExists
	}
	return err
}

func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	v, err := s.c.Get(ctx, key).Bytes()
	return v, wrap(err)
}

// GetMany pipelines one GET per key, so keys in different cluster slots work.
func (s *Store) GetMany(ctx context.Context, keys ...string) ([][]byte, error) {
	cmds := make([]*goredis.StringCmd, len(keys))
	s.c.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, k := range keys {
			cmds[i] = p.Get(ctx, k)
		}
		return nil
	})
	out := make([][]byte, len(keys))
	for i, c := range cmds {
		b, err := c.Bytes()
		if err = wrap(err); err != nil && err != kv.ErrNotFound && err != kv.ErrWrongType {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.c.Set(ctx, key, value, max(ttl, 0)).Err()
}

func (s *Store) SetNX(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	return s.c.SetNX(ctx, key, value, max(ttl, 0)).Result()
}

// Delete sends one DEL per key in a pipeline, so keys in different cluster slots work.
func (s *Store) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := s.c.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for _, k := range keys {
			p.Del(ctx, k)
		}
		return nil
	})
	return err
}

func (s *Store) Keys(ctx context.Context, prefix string) ([]string, error) {
	var mu sync.Mutex
	out := []string{}
	match := globEscaper.Replace(prefix) + "*"
	scan := func(ctx context.Context, c goredis.Cmdable) error {
		it := c.Scan(ctx, 0, match, 1000).Iterator()
		for it.Next(ctx) {
			mu.Lock()
			out = append(out, it.Val())
			mu.Unlock()
		}
		return it.Err()
	}
	var err error
	if cc, ok := s.c.(*goredis.ClusterClient); ok {
		err = cc.ForEachMaster(ctx, func(ctx context.Context, c *goredis.Client) error { return scan(ctx, c) })
	} else {
		err = scan(ctx, s.c)
	}
	if err != nil {
		return nil, err
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// Do runs one raw command, for kv/studio's console. A nil reply is nil, not an error.
func (s *Store) Do(ctx context.Context, args ...any) (any, error) {
	v, err := s.c.Do(ctx, args...).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	return v, err
}

func (s *Store) Expire(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if ttl > 0 {
		return s.c.PExpire(ctx, key, ttl).Result()
	}
	// PERSIST answers false for a key without expiry too, so ask whether the key exists.
	n, err := s.c.Exists(ctx, key).Result()
	if err != nil || n == 0 {
		return false, err
	}
	return true, s.c.Persist(ctx, key).Err()
}

func (s *Store) TTL(ctx context.Context, key string) (time.Duration, error) {
	d, err := s.c.PTTL(ctx, key).Result()
	if err == nil && d == -2 {
		err = kv.ErrNotFound
	}
	return d, err
}

func (s *Store) Incr(ctx context.Context, key string, by int64) (int64, error) {
	n, err := s.c.IncrBy(ctx, key, by).Result()
	return n, wrap(err)
}

func (s *Store) HSet(ctx context.Context, key string, fields map[string][]byte) error {
	if len(fields) == 0 {
		return nil
	}
	args := make([]any, 0, 2*len(fields))
	for f, b := range fields {
		args = append(args, f, b)
	}
	return wrap(s.c.HSet(ctx, key, args...).Err())
}

func (s *Store) HGet(ctx context.Context, key, field string) ([]byte, error) {
	v, err := s.c.HGet(ctx, key, field).Bytes()
	return v, wrap(err)
}

func (s *Store) HGetAll(ctx context.Context, key string) (map[string][]byte, error) {
	m, err := s.c.HGetAll(ctx, key).Result()
	out := make(map[string][]byte, len(m))
	for f, v := range m {
		out[f] = []byte(v)
	}
	return out, wrap(err)
}

func (s *Store) HDel(ctx context.Context, key string, fields ...string) error {
	if len(fields) == 0 {
		return nil
	}
	return wrap(s.c.HDel(ctx, key, fields...).Err())
}

func members(bs [][]byte) []any {
	out := make([]any, len(bs))
	for i, b := range bs {
		out[i] = b
	}
	return out
}

func (s *Store) SAdd(ctx context.Context, key string, ms ...[]byte) error {
	if len(ms) == 0 {
		return nil
	}
	return wrap(s.c.SAdd(ctx, key, members(ms)...).Err())
}

func (s *Store) SRem(ctx context.Context, key string, ms ...[]byte) error {
	if len(ms) == 0 {
		return nil
	}
	return wrap(s.c.SRem(ctx, key, members(ms)...).Err())
}

func (s *Store) SMembers(ctx context.Context, key string) ([][]byte, error) {
	m, err := s.c.SMembers(ctx, key).Result()
	out := make([][]byte, len(m))
	for i, v := range m {
		out[i] = []byte(v)
	}
	slices.SortFunc(out, bytes.Compare)
	return out, wrap(err)
}

func (s *Store) SIsMember(ctx context.Context, key string, m []byte) (bool, error) {
	ok, err := s.c.SIsMember(ctx, key, m).Result()
	return ok, wrap(err)
}

func (s *Store) ZAdd(ctx context.Context, key string, ms ...kv.ZMember) error {
	if len(ms) == 0 {
		return nil
	}
	zs := make([]goredis.Z, len(ms))
	for i, m := range ms {
		zs[i] = goredis.Z{Member: m.Member, Score: m.Score}
	}
	return wrap(s.c.ZAdd(ctx, key, zs...).Err())
}

func (s *Store) ZRem(ctx context.Context, key string, ms ...[]byte) error {
	if len(ms) == 0 {
		return nil
	}
	return wrap(s.c.ZRem(ctx, key, members(ms)...).Err())
}

func zmembers(zs []goredis.Z, err error) ([]kv.ZMember, error) {
	out := make([]kv.ZMember, len(zs))
	for i, z := range zs {
		out[i] = kv.ZMember{Member: []byte(z.Member.(string)), Score: z.Score}
	}
	return out, wrap(err)
}

func (s *Store) ZRange(ctx context.Context, key string, start, stop int64, rev bool) ([]kv.ZMember, error) {
	return zmembers(s.c.ZRangeArgsWithScores(ctx, goredis.ZRangeArgs{Key: key, Start: start, Stop: stop, Rev: rev}).Result())
}

func (s *Store) ZRangeByScore(ctx context.Context, key string, min, max float64) ([]kv.ZMember, error) {
	return zmembers(s.c.ZRangeByScoreWithScores(ctx, key, &goredis.ZRangeBy{Min: score(min), Max: score(max)}).Result())
}

func score(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func (s *Store) ZScore(ctx context.Context, key string, m []byte) (float64, error) {
	f, err := s.c.ZScore(ctx, key, string(m)).Result()
	return f, wrap(err)
}

func (s *Store) LPush(ctx context.Context, key string, vs ...[]byte) error {
	if len(vs) == 0 {
		return nil
	}
	return wrap(s.c.LPush(ctx, key, members(vs)...).Err())
}

func (s *Store) RPush(ctx context.Context, key string, vs ...[]byte) error {
	if len(vs) == 0 {
		return nil
	}
	return wrap(s.c.RPush(ctx, key, members(vs)...).Err())
}

func (s *Store) LPop(ctx context.Context, key string) ([]byte, error) {
	v, err := s.c.LPop(ctx, key).Bytes()
	return v, wrap(err)
}

func (s *Store) RPop(ctx context.Context, key string) ([]byte, error) {
	v, err := s.c.RPop(ctx, key).Bytes()
	return v, wrap(err)
}

func (s *Store) LRange(ctx context.Context, key string, start, stop int64) ([][]byte, error) {
	m, err := s.c.LRange(ctx, key, start, stop).Result()
	out := make([][]byte, len(m))
	for i, v := range m {
		out[i] = []byte(v)
	}
	return out, wrap(err)
}

func (s *Store) LLen(ctx context.Context, key string) (int64, error) {
	n, err := s.c.LLen(ctx, key).Result()
	return n, wrap(err)
}

func (s *Store) Close() error {
	return s.c.Close()
}

var (
	_ kv.Store = (*Store)(nil)
	_ kv.Bus   = (*Store)(nil)
)

var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

func (s *Store) Append(ctx context.Context, key string, fields map[string][]byte) (string, error) {
	if len(fields) == 0 {
		return "", errors.New("weave: a stream entry needs at least one field")
	}
	values := make(map[string]any, len(fields))
	for f, b := range fields {
		values[f] = b
	}
	id, err := s.c.XAdd(ctx, &goredis.XAddArgs{Stream: key, ID: "*", Values: values}).Result()
	return id, wrap(err)
}

func (s *Store) Range(ctx context.Context, key, from, to string, count int64) ([]kv.Entry, error) {
	var msgs []goredis.XMessage
	var err error
	if count > 0 {
		msgs, err = s.c.XRangeN(ctx, key, from, to, count).Result()
	} else {
		msgs, err = s.c.XRange(ctx, key, from, to).Result()
	}
	return entries(msgs), wrap(err)
}

func entries(msgs []goredis.XMessage) []kv.Entry {
	out := make([]kv.Entry, 0, len(msgs))
	for _, m := range msgs {
		fields := make(map[string][]byte, len(m.Values))
		for f, v := range m.Values {
			fields[f] = []byte(fmt.Sprint(v))
		}
		out = append(out, kv.Entry{ID: m.ID, Fields: fields})
	}
	return out
}

func (s *Store) GroupCreate(ctx context.Context, key, group, startID string) error {
	return wrap(s.c.XGroupCreateMkStream(ctx, key, group, startID).Err())
}

// GroupRead never blocks: Block -1 leaves BLOCK out, and an empty answer is redis.Nil.
func (s *Store) GroupRead(ctx context.Context, key, group, consumer string, count int64) ([]kv.Entry, error) {
	res, err := s.c.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: group, Consumer: consumer, Streams: []string{key, ">"}, Count: count, Block: -1}).Result()
	if errors.Is(err, goredis.Nil) {
		return []kv.Entry{}, nil
	}
	if err != nil || len(res) == 0 {
		return []kv.Entry{}, wrap(err)
	}
	return entries(res[0].Messages), nil
}

func (s *Store) Ack(ctx context.Context, key, group string, ids ...string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	n, err := s.c.XAck(ctx, key, group, ids...).Result()
	return n, wrap(err)
}

func (s *Store) Pending(ctx context.Context, key, group string) ([]kv.PendingEntry, error) {
	ps, err := s.c.XPendingExt(ctx, &goredis.XPendingExtArgs{Stream: key, Group: group, Start: "-", End: "+", Count: math.MaxInt32}).Result()
	out := make([]kv.PendingEntry, len(ps))
	for i, p := range ps {
		out[i] = kv.PendingEntry{ID: p.ID, Consumer: p.Consumer}
	}
	return out, wrap(err)
}

func (s *Store) StreamLen(ctx context.Context, key string) (int64, error) {
	n, err := s.c.XLen(ctx, key).Result()
	return n, wrap(err)
}

// trimScript trims and deletes an empty stream without groups in one step, so an entry appended in between is never lost.
var trimScript = goredis.NewScript(`
local n = redis.call('XTRIM', KEYS[1], 'MAXLEN', ARGV[1])
if redis.call('EXISTS', KEYS[1]) == 1 and redis.call('XLEN', KEYS[1]) == 0 and #redis.call('XINFO', 'GROUPS', KEYS[1]) == 0 then redis.call('DEL', KEYS[1]) end
return n`)

func (s *Store) Trim(ctx context.Context, key string, maxLen int64) (int64, error) {
	if maxLen < 0 {
		return 0, errors.New("weave: stream length cannot be negative")
	}
	n, err := trimScript.Run(ctx, s.c, []string{key}, maxLen).Int64()
	return n, wrap(err)
}

func (s *Store) Type(ctx context.Context, key string) (string, error) {
	t, err := s.c.Type(ctx, key).Result()
	if err == nil && t == "" {
		t = "none"
	}
	return t, wrap(err)
}

// Publish returns the number of clients that received the message; on a cluster, the count is the node's view.
func (s *Store) Publish(ctx context.Context, channel string, msg []byte) (int64, error) {
	n, err := s.c.Publish(ctx, channel, msg).Result()
	return n, wrap(err)
}

// Subscribe returns once the server has confirmed every channel, so a Publish after it is delivered.
func (s *Store) Subscribe(ctx context.Context, channels ...string) (kv.Subscription, error) {
	if len(channels) == 0 {
		return nil, errors.New("weave: subscribe needs at least one channel")
	}
	return open(ctx, s.c.Subscribe(ctx, channels...), len(channels))
}

// PSubscribe takes glob patterns; Message.Channel is the channel the message was published to.
func (s *Store) PSubscribe(ctx context.Context, patterns ...string) (kv.Subscription, error) {
	if len(patterns) == 0 {
		return nil, errors.New("weave: psubscribe needs at least one pattern")
	}
	return open(ctx, s.c.PSubscribe(ctx, patterns...), len(patterns))
}

func open(ctx context.Context, ps *goredis.PubSub, n int) (kv.Subscription, error) {
	for range n {
		if _, err := ps.Receive(ctx); err != nil {
			ps.Close()
			return nil, err
		}
	}
	u := &subscription{ps: ps, out: make(chan kv.Message), done: make(chan struct{})}
	go u.forward()
	return u, nil
}

type subscription struct {
	ps   *goredis.PubSub
	out  chan kv.Message
	done chan struct{}
	once sync.Once
}

func (u *subscription) forward() {
	defer close(u.out)
	for {
		select {
		case <-u.done:
			return
		case m, ok := <-u.ps.Channel():
			if !ok {
				return
			}
			select {
			case u.out <- kv.Message{Channel: m.Channel, Payload: []byte(m.Payload)}:
			case <-u.done:
				return
			}
		}
	}
}

func (u *subscription) Messages() <-chan kv.Message {
	return u.out
}

func (u *subscription) Close() error {
	var err error
	u.once.Do(func() {
		close(u.done)
		err = u.ps.Close()
	})
	return err
}
