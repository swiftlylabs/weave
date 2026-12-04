package pg

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
)

// Enum arrays: a Go slice of a named string type (such as []Role for a role[] column) has no pgx codec, because the
// enum's array type is unknown to the connection. Such values travel as PostgreSQL's text form, {"a","b"}, which
// PostgreSQL reads as the array type the column or operator expects, and come back the same way.

func isEnumSlice(t reflect.Type) bool {
	return t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.String && t.Elem().Name() != "" && t.Elem() != reflect.TypeFor[string]()
}

func enumParam(v any) (any, bool) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v, false
	}
	if rv.Kind() == reflect.Pointer && isEnumSlice(rv.Type().Elem()) {
		if rv.IsNil() {
			return nil, true
		}
		rv = rv.Elem()
	}
	if !isEnumSlice(rv.Type()) {
		return v, false
	}
	if rv.IsNil() {
		return nil, true
	}
	var b strings.Builder
	b.WriteByte('{')
	for i := range rv.Len() {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for _, c := range []byte(rv.Index(i).String()) {
			if c == '"' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), true
}

type enumArray struct {
	v reflect.Value
}

func (a *enumArray) Scan(src any) error {
	if src == nil {
		a.v.SetZero()
		return nil
	}
	var elems []string
	var err error
	switch s := src.(type) {
	case string:
		elems, err = parseArray(s)
	case []byte:
		if len(s) > 0 && s[0] == 0 {
			elems, err = parseBinaryArray(s)
		} else {
			elems, err = parseArray(string(s))
		}
	default:
		return fmt.Errorf("weave: cannot scan %T into %s", src, a.v.Type())
	}
	if err != nil {
		return err
	}
	t := a.v.Type()
	target := a.v
	if t.Kind() == reflect.Pointer {
		p := reflect.New(t.Elem())
		a.v.Set(p)
		target, t = p.Elem(), t.Elem()
	}
	out := reflect.MakeSlice(t, len(elems), len(elems))
	for i, e := range elems {
		out.Index(i).SetString(e)
	}
	target.Set(out)
	return nil
}

func scanDest(v reflect.Value) any {
	t := v.Type()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if isEnumSlice(t) {
		return &enumArray{v: v}
	}
	return v.Addr().Interface()
}

// parseBinaryArray reads PostgreSQL's binary array format, which pgx uses for known array types such as text[]:
// ndim, a has-null flag, the element OID, then per dimension its length and lower bound, then length-prefixed elements.
func parseBinaryArray(b []byte) ([]string, error) {
	be := binary.BigEndian
	if len(b) < 12 {
		return nil, fmt.Errorf("weave: short binary array")
	}
	switch ndim := int32(be.Uint32(b[0:4])); ndim {
	case 0:
		return []string{}, nil
	case 1:
	default:
		return nil, fmt.Errorf("weave: only one-dimensional arrays can be scanned into an enum slice, got %d dimensions", ndim)
	}
	if len(b) < 20 {
		return nil, fmt.Errorf("weave: short binary array")
	}
	n := int(int32(be.Uint32(b[12:16])))
	out := make([]string, 0, n)
	off := 20
	for range n {
		if off+4 > len(b) {
			return nil, fmt.Errorf("weave: truncated binary array")
		}
		l := int(int32(be.Uint32(b[off:])))
		off += 4
		if l < 0 {
			return nil, fmt.Errorf("weave: NULL element in an enum slice")
		}
		if off+l > len(b) {
			return nil, fmt.Errorf("weave: truncated binary array")
		}
		out = append(out, string(b[off:off+l]))
		off += l
	}
	return out, nil
}

func parseArray(s string) ([]string, error) {
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, fmt.Errorf("weave: not a PostgreSQL array: %q", s)
	}
	body := s[1 : len(s)-1]
	out := []string{}
	if body == "" {
		return out, nil
	}
	var cur strings.Builder
	quoted := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '\\' && i+1 < len(body):
			i++
			cur.WriteByte(body[i])
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(out, cur.String()), nil
}
