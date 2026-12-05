package pg_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swiftlylabs/weave/pg/codegen"
	"github.com/swiftlylabs/weave/pg/schema"
	"github.com/swiftlylabs/weave/tests/pg/testdb"
)

func writePkg(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module tmp\n\ngo 1.26\n"
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestGeneratedFileIsCurrent(t *testing.T) {
	p, err := codegen.Load("testdb")
	if err != nil {
		t.Fatal(err)
	}
	src, err := p.Source()
	if err != nil {
		t.Fatal(err)
	}
	committed, _ := os.ReadFile(filepath.Join("testdb", codegen.GenFile))
	if string(src) != strings.ReplaceAll(string(committed), "\r\n", "\n") {
		t.Fatal("tests/pg/testdb/weave_gen.go is stale; run go generate ./tests/pg/testdb")
	}
}

func sameSchema(t *testing.T, got, want schema.Schema) {
	t.Helper()
	got.ID, got.PrevID, want.ID, want.PrevID = "", "", "", ""
	if string(got.JSON()) == string(want.JSON()) {
		return
	}
	compact := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if compact(got.Enums) != compact(want.Enums) {
		t.Errorf("enums\ngot  %s\nwant %s", compact(got.Enums), compact(want.Enums))
	}
	for i := range max(len(got.Tables), len(want.Tables)) {
		var g, w any
		if i < len(got.Tables) {
			g = got.Tables[i]
		}
		if i < len(want.Tables) {
			w = want.Tables[i]
		}
		if compact(g) != compact(w) {
			t.Errorf("table %d\ngot  %s\nwant %s", i, compact(g), compact(w))
		}
	}
	t.FailNow()
}

func TestPullRoundTrip(t *testing.T) {
	extra := schema.Schema{Version: 1, Enums: []schema.Enum{{Name: "mood", Values: []string{"ok", "not ok"}}}, Tables: []schema.Table{{
		Schema: "app", Name: "events",
		Columns: []schema.Column{
			{Name: "id", Type: "bigint", NotNull: true, Default: "nextval('app.events_id_seq'::regclass)"},
			{Name: "code", Type: "character varying(32)", NotNull: true},
			{Name: "price", Type: "numeric(10,2)"},
			{Name: "day", Type: "date", NotNull: true},
			{Name: "at", Type: "timestamp without time zone"},
			{Name: "payload", Type: "json"},
			{Name: "blob", Type: "bytea"},
			{Name: "counts", Type: "integer[]", NotNull: true},
			{Name: "moods", Type: "mood[]"},
			{Name: "mood", Type: "mood", NotNull: true, Default: "'ok'"},
			{Name: "addr", Type: "inet"},
			{Name: "user_id", Type: "bigint"},
			{Name: "doubled", Type: "bigint", NotNull: true, Generated: "id * 2"},
		},
		PrimaryKey:  []string{"id"},
		Uniques:     []schema.Constraint{{Name: "events_code_day_key", Columns: []string{"code", "day"}}},
		Checks:      []schema.Check{{Name: "events_code_not_empty", Expr: "char_length(code) > 0"}},
		Indexes:     []schema.Index{{Name: "events_at_idx", Columns: []string{"at"}}, {Name: "events_user_uidx", Columns: []string{"user_id"}, Unique: true}, {Name: "events_day_partial", Columns: []string{"day"}, Where: "at is not null"}, {Name: "events_lower_code", Columns: []string{"lower(code)"}, Unique: true}},
		ForeignKeys: []schema.ForeignKey{{Name: "events_user_id_fkey", Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}, OnDelete: "CASCADE"}, {Name: "events_code_fkey", Columns: []string{"user_id", "code"}, RefTable: "post_tags", RefColumns: []string{"post_id", "tag_id"}, OnUpdate: "SET NULL"}},
	}}}
	both := testdb.Schema
	both.Enums = append(append([]schema.Enum{}, both.Enums...), extra.Enums...)
	both.Tables = append(append([]schema.Table{}, both.Tables...), extra.Tables...)
	both.Sort()

	src, err := codegen.Pull(both, "pulled")
	if err != nil {
		t.Fatal(err)
	}
	dir := writePkg(t, map[string]string{"schema.go": string(src)})
	p, err := codegen.Load(dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	sameSchema(t, p.Schema, both)
	for _, want := range []string{"type User struct", "type Event struct", "type PostTag struct", "MoodNotOk Mood = \"not ok\"", `dbtype:"numeric(10,2)"`} {
		if !strings.Contains(string(src), want) {
			t.Errorf("pulled source has no %q:\n%s", want, src)
		}
	}
	if _, err := p.Source(); err != nil {
		t.Fatal("pulled structs generate code:", err)
	}
}

func TestLoadErrors(t *testing.T) {
	for want, src := range map[string]string{
		"needs a table name":                  "//weave:table\ntype A struct{ ID int }",
		"not a //weave:table struct":          "//weave:table a\ntype A struct{ ID int; B []B `rel:\"a_id\"` }\ntype B struct{ AID int }",
		"no column type for chan int":         "//weave:table a\ntype A struct{ C chan int }",
		"identity needs an integer column":    "//weave:table a\ntype A struct{ ID string `db:\",identity\"` }",
		`unknown db tag option "nope"`:        "//weave:table a\ntype A struct{ ID int `db:\",nope\"` }",
		"would both generate Users":           "//weave:table users\ntype A struct{ ID int }\n//weave:table app.users\ntype B struct{ ID int }",
		"already exists in package":           "//weave:table users\ntype A struct{ ID int }\nvar Users = 1",
		"which has no such column":            "//weave:table alphas\ntype A struct{ ID int; BID int `references:\"betas.nope\"` }\n//weave:table betas\ntype B struct{ ID int }",
		"unknown referential action":          "//weave:table a\ntype A struct{ ID int `references:\"b.id\" onDelete:\"explode\"` }",
		"is on E, which is not a string type": "//weave:enum e\ntype E int",
		"needs a name and an expression":      "//weave:table things\n//weave:check nope\ntype Thing struct{ ID int }",
		"referenced columns":                  "//weave:table things\n//weave:fk f a,b b(c)\ntype Thing struct{ ID int }",
		"needs its columns in parentheses":    "//weave:table things\n//weave:fk f a b\ntype Thing struct{ ID int }",
		"unknown option":                      "//weave:table things\n//weave:fk f a b(c) nope=1\ntype Thing struct{ ID int }",
		"needs a name and columns":            "//weave:table things\n//weave:index\ntype Thing struct{ ID int }",
		"A already exists in package s":       "//weave:table a\ntype A struct{ ID int }",
		"a generated column cannot have":      "//weave:table things\ntype Thing struct{ ID int; N int `generated:\"id\" default:\"1\"` }",
	} {
		_, err := codegen.Load(writePkg(t, map[string]string{"s.go": "package s\n\n" + src + "\n"}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

func TestLoadIgnoresStaleGeneratedCode(t *testing.T) {
	dir := writePkg(t, map[string]string{
		"s.go":          "package s\n\n//weave:table things\ntype Thing struct{ ID int64 `db:\"id,pk\"` }\n\nfunc use() { _ = Things.ID }\n",
		codegen.GenFile: "package s\n\nvar Things = struct{ Gone int }{}\n",
	})
	p, err := codegen.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p.Schema.Tables)
	if !strings.Contains(string(b), `"name":"things"`) {
		t.Fatal(string(b))
	}
}
