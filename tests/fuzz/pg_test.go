package fuzz_test

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/pg/schema"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

// FuzzSqlPlaceholders builds raw SQL conditions from arbitrary text. Only the documented placeholder panic may
// occur, and when no panic happens every argument must reach the statement as a parameter.
func FuzzSqlPlaceholders(f *testing.F) {
	f.Add("name = ?", uint8(1))
	f.Add("a = ? AND b = ?", uint8(2))
	f.Add("note = '?' OR x = ??", uint8(0))
	f.Add("\"odd?\" = ?", uint8(1))
	f.Fuzz(func(t *testing.T, text string, n uint8) {
		args := make([]any, int(n%4))
		for i := range args {
			args[i] = i
		}
		var cond pg.Cond
		func() {
			defer func() {
				if r := recover(); r != nil {
					if !strings.Contains(fmt.Sprint(r), "placeholders") {
						panic(r)
					}
					cond = nil
				}
			}()
			cond = pg.Sql[bool](text, args...)
		}()
		if cond == nil {
			return
		}
		_, got := pg.Select(nil, testdb.Users).Where(cond).SQL()
		if len(got) != len(args) {
			t.Fatalf("%q with %d args produced %d parameters", text, len(args), len(got))
		}
	})
}

// FuzzParseField reads arbitrary struct tags. A field that is not skipped always has a column name.
func FuzzParseField(f *testing.F) {
	f.Add("Email", `db:"email,unique,index=users_lookup"`)
	f.Add("TeamID", `db:",pk" references:"teams.id" onDelete:"set null"`)
	f.Add("Note", `db:"-"`)
	f.Add("Price", `dbtype:"numeric(10,2)" default:"0"`)
	f.Fuzz(func(t *testing.T, goName, tag string) {
		if !isIdentifier(goName) {
			t.Skip("Go field names are identifiers")
		}
		field, err := schema.ParseField(goName, reflect.StructTag(tag))
		if err != nil || field.Skip {
			return
		}
		if goName != "" && field.Column == "" {
			t.Fatalf("field %q with tag %q has no column", goName, tag)
		}
		if strings.Contains(field.Column, ",") {
			t.Fatalf("column %q keeps the option separator", field.Column)
		}
	})
}

// FuzzNormalizeType checks that normalising a column type is idempotent, so a type from a tag and the same type read
// back from the database compare equal however often they are normalised.
func FuzzNormalizeType(f *testing.F) {
	f.Add("timestamptz")
	f.Add("timestamp(3) with time zone")
	f.Add("character varying(255)[]")
	f.Add("NUMERIC(10, 2)")
	f.Add(`"Mood"[]`)
	f.Fuzz(func(t *testing.T, typ string) {
		once := schema.NormalizeType(typ)
		if twice := schema.NormalizeType(once); twice != once {
			t.Fatalf("NormalizeType(%q) = %q, then %q", typ, once, twice)
		}
	})
}

// FuzzNormalizeDefault checks that normalising a default expression is idempotent.
func FuzzNormalizeDefault(f *testing.F) {
	f.Add("'white'::text")
	f.Add("(now())")
	f.Add("'-1'::integer")
	f.Add("nextval('users_id_seq'::regclass)")
	f.Add("( 000)")
	f.Fuzz(func(t *testing.T, def string) {
		once := schema.NormalizeDefault(def)
		if twice := schema.NormalizeDefault(once); twice != once {
			t.Fatalf("NormalizeDefault(%q) = %q, then %q", def, once, twice)
		}
	})
}

// FuzzSchemaJSON reads arbitrary bytes as a schema snapshot. Anything accepted must survive a write and a read.
func FuzzSchemaJSON(f *testing.F) {
	f.Add(testdb.Schema.JSON())
	f.Add([]byte(`{"version":1,"enums":[],"tables":[]}`))
	f.Add([]byte(`{"version":1,"tables":[{"name":"t","columns":[{"name":"c","type":"text"}],"primaryKey":["c"]}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := schema.Parse(data)
		if err != nil {
			return
		}
		again, err := schema.Parse(s.JSON())
		if err != nil {
			t.Fatalf("a written schema does not read back: %v", err)
		}
		if !bytes.Equal(s.JSON(), again.JSON()) {
			t.Fatalf("schema changed in a round trip:\n%s\n%s", s.JSON(), again.JSON())
		}
	})
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', unicode.IsLetter(r):
		case unicode.IsDigit(r) && i > 0:
		default:
			return false
		}
	}
	return true
}
