package etcd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"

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

const requestTimeout = 10 * time.Second

const maxTxnOps = 100

func New(c *clientv3.Client, prefix string) *Store {
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Store{emu.New(&backend{cli: c, prefix: prefix, ctx: ctx, cancel: cancel}), emu.NewHub()}
}

func Open(spec string) (*Store, error) {
	cfg, prefix, err := parseURL(spec)
	if err != nil {
		return nil, err
	}
	c, err := clientv3.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("weave: etcd: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	if _, err := c.Get(ctx, prefix, clientv3.WithPrefix(), clientv3.WithLimit(1), clientv3.WithKeysOnly()); err != nil {
		c.Close()
		return nil, fmt.Errorf("weave: etcd: %w", err)
	}
	return New(c, prefix), nil
}

func parseURL(spec string) (clientv3.Config, string, error) {
	cfg := clientv3.Config{DialTimeout: 5 * time.Second}
	rest, ok := strings.CutPrefix(spec, "etcd://")
	if !ok {
		if rest, ok = strings.CutPrefix(spec, "etcds://"); !ok {
			return cfg, "", errors.New("weave: etcd: the URL must start with etcd:// or etcds://")
		}
		cfg.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	authority, prefix, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		user, pass, _ := strings.Cut(authority[:i], ":")
		var err error
		if cfg.Username, err = url.PathUnescape(user); err != nil {
			return cfg, "", fmt.Errorf("weave: etcd: user: %w", err)
		}
		if cfg.Password, err = url.PathUnescape(pass); err != nil {
			return cfg, "", fmt.Errorf("weave: etcd: password: %w", err)
		}
		authority = authority[i+1:]
	}
	for _, h := range strings.Split(authority, ",") {
		switch {
		case h == "":
		case strings.Contains(h, ":"):
			cfg.Endpoints = append(cfg.Endpoints, h)
		default:
			cfg.Endpoints = append(cfg.Endpoints, h+":2379")
		}
	}
	if len(cfg.Endpoints) == 0 {
		return cfg, "", errors.New("weave: etcd: name at least one host")
	}
	return cfg, prefix, nil
}

func (s *Store) Close() error {
	s.Hub.CloseAll()
	return s.Engine.Close()
}

func (s *Store) Delete(ctx context.Context, keys ...string) error {
	for chunk := range slices.Chunk(keys, maxTxnOps) {
		if err := s.Engine.Delete(ctx, chunk...); err != nil {
			return err
		}
	}
	return nil
}

type backend struct {
	cli    *clientv3.Client
	prefix string
	ctx    context.Context
	cancel context.CancelFunc
}

func (b *backend) Close() error {
	b.cancel()
	return b.cli.Close()
}

func (b *backend) View(fn func(emu.Tx) error) error {
	ctx, cancel := context.WithTimeout(b.ctx, requestTimeout)
	defer cancel()
	return fn(&readTx{b: b, ctx: ctx})
}

func (b *backend) Update(fn func(emu.Tx) error) error {
	ctx, cancel := context.WithTimeout(b.ctx, requestTimeout)
	defer cancel()
	_, err := concurrency.NewSTM(b.cli, func(s concurrency.STM) error { return fn(writeTx{b, s}) }, concurrency.WithAbortContext(ctx))
	return err
}

type readTx struct {
	b   *backend
	ctx context.Context
	rev int64
}

func (t *readTx) get(key string, opts ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	if t.rev != 0 {
		opts = append(opts, clientv3.WithRev(t.rev))
	}
	resp, err := t.b.cli.Get(t.ctx, key, opts...)
	if err == nil && t.rev == 0 {
		t.rev = resp.Header.Revision
	}
	return resp, err
}

func (t *readTx) Get(key string) (*emu.Value, error) {
	resp, err := t.get(t.b.prefix + key)
	if err != nil || len(resp.Kvs) == 0 {
		return nil, err
	}
	return emu.Decode(resp.Kvs[0].Value)
}

func (t *readTx) Scan(prefix string, fn func(string, time.Time) error) error {
	resp, err := t.get(t.b.prefix+prefix, clientv3.WithPrefix())
	if err != nil {
		return err
	}
	for _, item := range resp.Kvs {
		if len(item.Value) < 9 {
			continue
		}
		if err := fn(strings.TrimPrefix(string(item.Key), t.b.prefix), emu.Expires(item.Value)); err != nil {
			return err
		}
	}
	return nil
}

var errReadOnly = errors.New("weave: etcd: a write inside a read")

func (*readTx) Put(string, *emu.Value) error { return errReadOnly }
func (*readTx) Delete(string) error          { return errReadOnly }

type writeTx struct {
	b *backend
	s concurrency.STM
}

func (t writeTx) Get(key string) (*emu.Value, error) {
	raw := t.s.Get(t.b.prefix + key)
	if raw == "" {
		return nil, nil
	}
	return emu.Decode([]byte(raw))
}

func (t writeTx) Put(key string, v *emu.Value) error {
	raw, err := emu.Encode(v)
	if err != nil {
		return err
	}
	t.s.Put(t.b.prefix+key, string(raw))
	return nil
}

func (t writeTx) Delete(key string) error {
	t.s.Del(t.b.prefix + key)
	return nil
}

func (writeTx) Scan(string, func(string, time.Time) error) error {
	return errors.New("weave: etcd: a scan inside a write")
}
