package emu

import (
	"bytes"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"time"
)

func Encode(v *Value) ([]byte, error) {
	var exp int64
	if !v.Expires.IsZero() {
		exp = v.Expires.UnixNano()
	}
	buf := bytes.NewBuffer(binary.BigEndian.AppendUint64(nil, uint64(exp)))
	buf.WriteByte(byte(v.Kind))
	if v.Kind == String {
		buf.Write(v.Str)
		return buf.Bytes(), nil
	}
	err := gob.NewEncoder(buf).Encode(collection(v))
	return buf.Bytes(), err
}

func Decode(raw []byte) (*Value, error) {
	if len(raw) < 9 {
		return nil, errors.New("weave: corrupt stored value")
	}
	v := &Value{Expires: Expires(raw), Kind: Kind(raw[8])}
	if v.Kind == String {
		v.Str = bytes.Clone(raw[9:])
		return v, nil
	}
	var c Value
	if err := gob.NewDecoder(bytes.NewReader(raw[9:])).Decode(&c); err != nil {
		return nil, err
	}
	v.Hash, v.Set, v.ZSet, v.List, v.Stream, v.LastMS, v.LastSeq, v.Groups = c.Hash, c.Set, c.ZSet, c.List, c.Stream, c.LastMS, c.LastSeq, c.Groups
	return v, nil
}

func Expires(raw []byte) time.Time {
	if exp := int64(binary.BigEndian.Uint64(raw)); exp != 0 {
		return time.Unix(0, exp)
	}
	return time.Time{}
}

func collection(v *Value) Value {
	return Value{Hash: v.Hash, Set: v.Set, ZSet: v.ZSet, List: v.List, Stream: v.Stream, LastMS: v.LastMS, LastSeq: v.LastSeq, Groups: v.Groups}
}
