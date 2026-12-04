package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const Version = 1

// Schema is a database schema as weave sees it: the snapshot format, the result of loading Go structs and of
// introspecting a live database. A table or enum with an empty Schema lives in the connection's current schema.
type Schema struct {
	Version int     `json:"version"`
	ID      string  `json:"id,omitempty"`
	PrevID  string  `json:"prevId,omitempty"`
	Enums   []Enum  `json:"enums"`
	Tables  []Table `json:"tables"`
	// Unmanaged lists objects introspection saw that push leaves alone: views, triggers, policies. Never snapshotted.
	Unmanaged []string `json:"-"`
}

type Enum struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

type Table struct {
	Schema      string       `json:"schema,omitempty"`
	Name        string       `json:"name"`
	Columns     []Column     `json:"columns"`
	PrimaryKey  []string     `json:"primaryKey,omitempty"`
	PKName      string       `json:"primaryKeyName,omitempty"` // empty means <table>_pkey
	Uniques     []Constraint `json:"uniques,omitempty"`
	Indexes     []Index      `json:"indexes,omitempty"`
	ForeignKeys []ForeignKey `json:"foreignKeys,omitempty"`
	Checks      []Check      `json:"checks,omitempty"`
}

type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	NotNull  bool   `json:"notNull,omitempty"`
	Default  string `json:"default,omitempty"`
	Identity bool   `json:"identity,omitempty"`
}

type Constraint struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
}

type Check struct {
	Name string `json:"name"`
	Expr string `json:"expr"`
}

type Index struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique,omitempty"`
	Where   string   `json:"where,omitempty"`
}

type ForeignKey struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"refSchema,omitempty"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	OnDelete   string   `json:"onDelete,omitempty"`
	OnUpdate   string   `json:"onUpdate,omitempty"`
}

func Parse(data []byte) (Schema, error) {
	var s Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("weave: reading schema: %w", err)
	}
	if s.Version < 1 || s.Version > Version {
		return s, fmt.Errorf("weave: schema version %d is not supported by this weave (it reads up to %d)", s.Version, Version)
	}
	return s, nil
}

func MustParse(data string) Schema {
	s, err := Parse([]byte(data))
	if err != nil {
		panic(err)
	}
	return s
}

func (s Schema) JSON() []byte {
	s.Version = Version
	b, _ := json.MarshalIndent(s, "", "  ")
	return append(b, '\n')
}

func (s Schema) Table(schema, name string) *Table {
	for i := range s.Tables {
		if s.Tables[i].Schema == schema && s.Tables[i].Name == name {
			return &s.Tables[i]
		}
	}
	return nil
}

func (t Table) Column(name string) *Column {
	for i := range t.Columns {
		if t.Columns[i].Name == name {
			return &t.Columns[i]
		}
	}
	return nil
}

func (t Table) QName() string {
	return QName(t.Schema, t.Name)
}

func QName(schema, name string) string {
	if schema == "" {
		return Quote(name)
	}
	return Quote(schema) + "." + Quote(name)
}

func Quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

type Field struct {
	Column     string
	Skip       bool
	PK         bool
	Identity   bool
	Unique     []string // constraint group names; "" is a constraint of its own
	Index      []string // index group names; "" is an index of its own
	UIndex     []string // unique index group names, for unique indexes that are not constraints
	Type       string
	Default    string
	References string // "table.column" or "schema.table.column"
	OnDelete   string
	OnUpdate   string
	Rel        string
}

func ParseField(goName string, tag reflect.StructTag) (Field, error) {
	f := Field{Type: tag.Get("dbtype"), Default: tag.Get("default"), References: tag.Get("references"), Rel: tag.Get("rel")}
	db, _ := tag.Lookup("db")
	if db == "-" {
		f.Skip = true
		return f, nil
	}
	name, opts, _ := strings.Cut(db, ",")
	f.Column = name
	if name == "" {
		f.Column = Snake(goName)
	}
	for o := range strings.SplitSeq(opts, ",") {
		key, val, _ := strings.Cut(o, "=")
		switch key {
		case "":
		case "pk":
			f.PK = true
		case "identity":
			f.Identity = true
		case "unique":
			f.Unique = append(f.Unique, val)
		case "index":
			f.Index = append(f.Index, val)
		case "uindex":
			f.UIndex = append(f.UIndex, val)
		default:
			return f, fmt.Errorf("weave: unknown db tag option %q on field %s", o, goName)
		}
	}
	var err error
	if f.OnDelete, err = RefAction(tag.Get("onDelete")); err == nil {
		f.OnUpdate, err = RefAction(tag.Get("onUpdate"))
	}
	if err != nil {
		return f, fmt.Errorf("weave: field %s: %w", goName, err)
	}
	if f.Type != "" {
		f.Type = NormalizeType(f.Type)
	}
	f.Default = NormalizeDefault(f.Default)
	return f, nil
}

func RefAction(s string) (string, error) {
	s = strings.ToUpper(strings.Join(strings.Fields(s), " "))
	switch s {
	case "", "NO ACTION":
		return "", nil
	case "CASCADE", "RESTRICT", "SET NULL", "SET DEFAULT":
		return s, nil
	}
	return "", fmt.Errorf("unknown referential action %q (use cascade, restrict, set null, set default or no action)", s)
}

func Snake(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		if unicode.IsUpper(c) && i > 0 {
			prevLower := unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1])
			nextLower := i+1 < len(r) && unicode.IsLower(r[i+1])
			if prevLower || nextLower && unicode.IsUpper(r[i-1]) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return b.String()
}

var typeAliases = map[string]string{
	"int": "integer", "int4": "integer", "int8": "bigint", "int2": "smallint",
	"float8": "double precision", "float4": "real", "bool": "boolean",
	"varchar": "character varying", "char": "character", "decimal": "numeric",
}

// NormalizeType spells a column type the way PostgreSQL's format_type does, so a type from a tag compares equal to
// the same type read back from the database: int4 is integer, timestamptz is timestamp with time zone.
func NormalizeType(t string) string {
	if strings.Contains(t, `"`) {
		return strings.TrimSpace(t)
	}
	t = strings.ToLower(strings.Join(strings.Fields(t), " "))
	arr := ""
	for strings.HasSuffix(t, "[]") {
		arr += "[]"
		t = strings.TrimSpace(t[:len(t)-2])
	}
	zone := ""
	for _, z := range []string{" with time zone", " without time zone"} {
		if rest, ok := strings.CutSuffix(t, z); ok {
			t, zone = rest, z
		}
	}
	mod := ""
	if i := strings.Index(t, "("); i >= 0 && strings.HasSuffix(t, ")") {
		t, mod = strings.TrimSpace(t[:i]), strings.ReplaceAll(t[i:], " ", "")
	}
	switch t {
	case "timestamptz", "timetz":
		t, zone = strings.TrimSuffix(t, "tz"), " with time zone"
	case "timestamp", "time":
		if zone == "" {
			zone = " without time zone"
		}
	default:
		if a, ok := typeAliases[t]; ok {
			t = a
		}
	}
	if t == "character" && mod == "" {
		mod = "(1)"
	}
	return t + mod + zone + arr
}

var trailingCast = regexp.MustCompile(`::[a-z_ ]+(\([0-9, ]*\))?(\[\])*$`)

// NormalizeDefault drops the casts PostgreSQL adds when it stores a default ('x'::text is 'x'), so defaults from
// tags and from the database compare equal.
func NormalizeDefault(d string) string {
	for {
		next := normalizeDefaultOnce(d)
		if next == d {
			return d
		}
		d = next
	}
}

func normalizeDefaultOnce(d string) string {
	d = strings.TrimSpace(d)
	for {
		loc := trailingCast.FindStringIndex(d)
		if loc == nil {
			break
		}
		head := d[:loc[0]]
		if !(strings.HasSuffix(head, "'") || strings.HasSuffix(head, ")")) {
			break
		}
		d = head
	}
	if len(d) > 1 && d[0] == '(' && d[len(d)-1] == ')' && strings.Count(d, "(") == 1 {
		d = strings.TrimSpace(d[1 : len(d)-1])
	}
	if len(d) > 2 && d[0] == '\'' && d[len(d)-1] == '\'' && isNumber(d[1:len(d)-1]) {
		d = d[1 : len(d)-1]
	}
	return d
}

func isNumber(s string) bool {
	s = strings.TrimPrefix(s, "-")
	return s != "" && strings.Trim(s, "0123456789.") == ""
}

func (s *Schema) Sort() {
	slices.SortFunc(s.Enums, func(a, b Enum) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(s.Tables, func(a, b Table) int { return strings.Compare(a.Schema+"."+a.Name, b.Schema+"."+b.Name) })
	for i := range s.Tables {
		t := &s.Tables[i]
		slices.SortFunc(t.Uniques, func(a, b Constraint) int { return strings.Compare(a.Name, b.Name) })
		slices.SortFunc(t.Indexes, func(a, b Index) int { return strings.Compare(a.Name, b.Name) })
		slices.SortFunc(t.ForeignKeys, func(a, b ForeignKey) int { return strings.Compare(a.Name, b.Name) })
		slices.SortFunc(t.Checks, func(a, b Check) int { return strings.Compare(a.Name, b.Name) })
	}
}

var castRe = regexp.MustCompile(`::[A-Za-z_][A-Za-z0-9_]*(\([0-9, ]*\))?(\[\])*`)

func ExprText(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > 1 && s[0] == '(' && s[len(s)-1] == ')' && wrapped(s) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func wrapped(s string) bool {
	depth := 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 && i != len(s)-1 {
				return false
			}
		}
	}
	return true
}

// exprKey compares expressions: casts and layout are ignored, since PostgreSQL adds casts and reformats what it stores.
func exprKey(s string) string {
	return strings.Join(strings.Fields(castRe.ReplaceAllString(ExprText(s), "")), " ")
}
