package bolt

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/swiftlylabs/weave/internal/emu"
	"github.com/swiftlylabs/weave/kv"
	"go.etcd.io/bbolt"
)

var (
	bucket     = []byte("weave")
	metaBucket = []byte("weave-meta")
	formatKey  = []byte("format")
)

const format = "2"

type Store struct {
	*emu.Engine
	*emu.Hub
}

var (
	_ kv.Store = (*Store)(nil)
	_ kv.Bus   = (*Store)(nil)
)

func Open(path string) (*Store, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	err = db.Update(checkFormat)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{emu.New(backend{db}), emu.NewHub()}, nil
}

func checkFormat(tx *bbolt.Tx) error {
	data, err := tx.CreateBucketIfNotExists(bucket)
	if err != nil {
		return err
	}
	meta, err := tx.CreateBucketIfNotExists(metaBucket)
	if err != nil {
		return err
	}
	if v := meta.Get(formatKey); v != nil {
		if string(v) != format {
			return fmt.Errorf("weave: bolt file has layout %q, this weave reads layout %s", v, format)
		}
		return nil
	}
	if k, _ := data.Cursor().First(); k != nil {
		return errors.New("weave: bolt file was written by an older weave; it cannot be read, export and re-import the keys")
	}
	return meta.Put(formatKey, []byte(format))
}

func (s *Store) Close() error {
	s.Hub.CloseAll()
	return s.Engine.Close()
}

type backend struct {
	db *bbolt.DB
}

func (b backend) View(fn func(emu.Tx) error) error {
	return b.db.View(func(tx *bbolt.Tx) error { return fn(boltTx{tx.Bucket(bucket)}) })
}

func (b backend) Update(fn func(emu.Tx) error) error {
	return b.db.Update(func(tx *bbolt.Tx) error { return fn(boltTx{tx.Bucket(bucket)}) })
}

func (b backend) Close() error {
	return b.db.Close()
}

type boltTx struct {
	b *bbolt.Bucket
}

func (t boltTx) Get(key string) (*emu.Value, error) {
	raw := t.b.Get([]byte(key))
	if raw == nil {
		return nil, nil
	}
	return emu.Decode(raw)
}

func (t boltTx) Put(key string, v *emu.Value) error {
	raw, err := emu.Encode(v)
	if err != nil {
		return err
	}
	return t.b.Put([]byte(key), raw)
}

func (t boltTx) Delete(key string) error {
	return t.b.Delete([]byte(key))
}

func (t boltTx) Scan(prefix string, fn func(string, time.Time) error) error {
	c := t.b.Cursor()
	for k, raw := c.Seek([]byte(prefix)); k != nil && bytes.HasPrefix(k, []byte(prefix)); k, raw = c.Next() {
		if len(raw) < 9 {
			continue
		}
		if err := fn(string(k), emu.Expires(raw)); err != nil {
			return err
		}
	}
	return nil
}
