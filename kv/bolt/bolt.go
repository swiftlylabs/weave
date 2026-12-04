package bolt

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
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

// format is the value layout version: 2 is the kind-tagged layout. Files without it are not read.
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

// checkFormat stamps a new file and refuses a file that has data but no stamp: those came from an older weave.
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
	return decode(raw)
}

func (t boltTx) Put(key string, v *emu.Value) error {
	raw, err := encode(v)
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
		if err := fn(string(k), expires(raw)); err != nil {
			return err
		}
	}
	return nil
}

// A value is an 8-byte big-endian expiry in unix nanoseconds (0 for none), a kind byte, then the string bytes or a
// gob of the collection.
// shortcut: expired keys stay on disk until overwritten or deleted, add a sweep if a store churns through many TTL keys.
func encode(v *emu.Value) ([]byte, error) {
	var exp int64
	if !v.Expires.IsZero() {
		exp = v.Expires.UnixNano()
	}
	buf := bytes.NewBuffer(binary.BigEndian.AppendUint64(nil, uint64(exp)))
	buf.WriteByte(byte(v.Kind))
	if v.Kind == emu.String {
		buf.Write(v.Str)
		return buf.Bytes(), nil
	}
	err := gob.NewEncoder(buf).Encode(collection(v))
	return buf.Bytes(), err
}

// decode copies everything out of raw, which bbolt only lends for the transaction.
func decode(raw []byte) (*emu.Value, error) {
	if len(raw) < 9 {
		return nil, errors.New("weave: corrupt bolt value")
	}
	v := &emu.Value{Expires: expires(raw), Kind: emu.Kind(raw[8])}
	if v.Kind == emu.String {
		v.Str = bytes.Clone(raw[9:])
		return v, nil
	}
	var c emu.Value
	if err := gob.NewDecoder(bytes.NewReader(raw[9:])).Decode(&c); err != nil {
		return nil, err
	}
	v.Hash, v.Set, v.ZSet, v.List, v.Stream, v.LastMS, v.LastSeq, v.Groups = c.Hash, c.Set, c.ZSet, c.List, c.Stream, c.LastMS, c.LastSeq, c.Groups
	return v, nil
}

func collection(v *emu.Value) emu.Value {
	return emu.Value{Hash: v.Hash, Set: v.Set, ZSet: v.ZSet, List: v.List, Stream: v.Stream, LastMS: v.LastMS, LastSeq: v.LastSeq, Groups: v.Groups}
}

func expires(raw []byte) time.Time {
	if exp := int64(binary.BigEndian.Uint64(raw)); exp != 0 {
		return time.Unix(0, exp)
	}
	return time.Time{}
}
