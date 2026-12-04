package codegen

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/swiftlylabs/weave/pg/schema"
	"golang.org/x/tools/go/packages"
)

const GenFile = "weave_gen.go"

type Package struct {
	Dir    string
	Name   string
	Path   string
	Tables []Table
	Schema schema.Schema
	scope  *types.Scope
}

type Table struct {
	Type      string // Go struct name
	Var       string // generated variable name
	Name      string // "users" or "app.users"
	Columns   []Column
	Relations []Relation
}

type Column struct {
	Field  string
	Column string
	GoType types.Type
}

type Relation struct {
	Field  string
	Target string
}

// Load reads the Go package in dir and turns every //weave:table struct and //weave:enum type into a schema.
// The generated file is left out while loading, so a stale one never gets in the way.
func Load(dir string) (*Package, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	overlay := map[string][]byte{}
	gen := filepath.Join(abs, GenFile)
	if f, err := parser.ParseFile(token.NewFileSet(), gen, nil, parser.PackageClauseOnly); err == nil {
		overlay[gen] = []byte("package " + f.Name.Name + "\n")
	}
	cfg := &packages.Config{
		Mode:    packages.NeedName | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedFiles | packages.NeedImports | packages.NeedDeps,
		Dir:     abs,
		Overlay: overlay,
		Tests:   false,
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 {
		return nil, fmt.Errorf("weave: expected one package in %s, found %d", dir, len(pkgs))
	}
	pkg := pkgs[0]
	// Type errors are expected while the generated file is blanked (code using Users.ID); list and syntax errors are not.
	for _, e := range pkg.Errors {
		if e.Kind != packages.TypeError {
			return nil, fmt.Errorf("weave: loading %s: %s", dir, e.Msg)
		}
	}
	if pkg.Types == nil {
		return nil, fmt.Errorf("weave: no Go package in %s", dir)
	}
	p := &Package{Dir: abs, Name: pkg.Name, Path: pkg.PkgPath, scope: pkg.Types.Scope(), Schema: schema.Schema{Version: schema.Version, Enums: []schema.Enum{}, Tables: []schema.Table{}}}

	tables := map[string]*types.TypeName{}
	tableDirs := map[string][]directive{}
	tableNames := map[string]string{}
	enums := map[*types.TypeName]string{}
	for _, f := range pkg.Syntax {
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts := spec.(*ast.TypeSpec)
				doc := ts.Doc
				if doc == nil && len(gd.Specs) == 1 {
					doc = gd.Doc
				}
				dirs := directives(doc)
				kind, arg := primary(dirs)
				if kind == "" {
					for _, d := range dirs {
						if d.kind == "check" || d.kind == "index" || d.kind == "fk" {
							return nil, fmt.Errorf("weave: //weave:%s on %s needs //weave:table", d.kind, ts.Name.Name)
						}
					}
					continue
				}
				if kind == "table" {
					tableDirs[ts.Name.Name] = dirs
				}
				obj, _ := p.scope.Lookup(ts.Name.Name).(*types.TypeName)
				if obj == nil {
					continue
				}
				switch kind {
				case "table":
					if arg == "" {
						return nil, fmt.Errorf("weave: //weave:table on %s needs a table name, e.g. //weave:table users", ts.Name.Name)
					}
					if _, ok := obj.Type().Underlying().(*types.Struct); !ok {
						return nil, fmt.Errorf("weave: //weave:table %s is on %s, which is not a struct", arg, ts.Name.Name)
					}
					tables[ts.Name.Name] = obj
					tableNames[ts.Name.Name] = arg
				case "enum":
					if b, ok := obj.Type().Underlying().(*types.Basic); !ok || b.Kind() != types.String {
						return nil, fmt.Errorf("weave: //weave:enum %s is on %s, which is not a string type", arg, ts.Name.Name)
					}
					if arg == "" {
						arg = schema.Snake(ts.Name.Name)
					}
					enums[obj] = arg
				}
			}
		}
	}
	for obj, name := range enums {
		p.Schema.Enums = append(p.Schema.Enums, schema.Enum{Name: name, Values: enumValues(p.scope, obj)})
	}

	vars := map[string]string{}
	for _, goName := range slices.Sorted(maps.Keys(tables)) {
		t, st, err := p.table(goName, tableNames[goName], tables[goName], tables, enums, tableDirs[goName])
		if err != nil {
			return nil, err
		}
		if other, dup := vars[t.Var]; dup {
			return nil, fmt.Errorf("weave: tables %s and %s would both generate %s; rename one table", other, goName, t.Var)
		}
		for _, name := range []string{t.Var, t.Var + "Table"} {
			if p.scope.Lookup(name) != nil {
				return nil, fmt.Errorf("weave: %s already exists in package %s; the table %s generates it", name, p.Name, t.Name)
			}
		}
		vars[t.Var] = goName
		p.Tables = append(p.Tables, t)
		p.Schema.Tables = append(p.Schema.Tables, st)
	}
	if err := checkForeignKeys(p.Schema); err != nil {
		return nil, err
	}
	p.Schema.Sort()
	return p, nil
}

func enumValues(scope *types.Scope, obj *types.TypeName) []string {
	var consts []*types.Const
	for _, name := range scope.Names() {
		if c, ok := scope.Lookup(name).(*types.Const); ok && types.Identical(c.Type(), obj.Type()) {
			consts = append(consts, c)
		}
	}
	slices.SortFunc(consts, func(a, b *types.Const) int { return int(a.Pos() - b.Pos()) })
	values := make([]string, 0, len(consts))
	for _, c := range consts {
		if v := constant.StringVal(c.Val()); !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	return values
}

func (p *Package) table(goName, name string, obj *types.TypeName, tables map[string]*types.TypeName, enums map[*types.TypeName]string, dirs []directive) (Table, schema.Table, error) {
	sch, short, ok := strings.Cut(name, ".")
	if !ok {
		sch, short = "", name
	}
	t := Table{Type: goName, Var: pascal(short), Name: name}
	st := schema.Table{Schema: sch, Name: short, Columns: []schema.Column{}}
	uniques, indexes, uindexes := groups{}, groups{}, groups{}
	var walk func(s *types.Struct) error
	walk = func(s *types.Struct) error {
		for i := range s.NumFields() {
			f := s.Field(i)
			tag := reflect.StructTag(s.Tag(i))
			if _, tagged := tag.Lookup("db"); f.Anonymous() && !tagged {
				if inner, ok := f.Type().Underlying().(*types.Struct); ok {
					if err := walk(inner); err != nil {
						return err
					}
					continue
				}
			}
			if !f.Exported() {
				continue
			}
			ft, err := schema.ParseField(f.Name(), tag)
			if err != nil {
				return fmt.Errorf("%w in %s", err, goName)
			}
			if ft.Skip {
				continue
			}
			if ft.Rel != "" {
				target := relTarget(f.Type())
				if target == nil || tables[target.Obj().Name()] != target.Obj() {
					return fmt.Errorf("weave: %s.%s has a rel tag but %s is not a //weave:table struct of this package", goName, f.Name(), f.Type())
				}
				t.Relations = append(t.Relations, Relation{Field: f.Name(), Target: target.Obj().Name()})
				continue
			}
			typ, nullable, goType, err := sqlType(f.Type(), enums)
			if err != nil {
				return fmt.Errorf("weave: %s.%s: %w", goName, f.Name(), err)
			}
			if ft.Type != "" {
				typ = ft.Type
			}
			if typ == "" {
				return fmt.Errorf(`weave: %s.%s: no column type for %s; add a dbtype tag such as dbtype:"jsonb"`, goName, f.Name(), f.Type())
			}
			if st.Column(ft.Column) != nil {
				return fmt.Errorf("weave: column %q appears twice in %s", ft.Column, goName)
			}
			if ft.Identity && !slices.Contains([]string{"smallint", "integer", "bigint"}, typ) {
				return fmt.Errorf("weave: %s.%s: identity needs an integer column, not %s", goName, f.Name(), typ)
			}
			st.Columns = append(st.Columns, schema.Column{Name: ft.Column, Type: typ, NotNull: !nullable || ft.PK, Default: ft.Default, Identity: ft.Identity})
			t.Columns = append(t.Columns, Column{Field: f.Name(), Column: ft.Column, GoType: goType})
			if ft.PK {
				st.PrimaryKey = append(st.PrimaryKey, ft.Column)
			}
			uniques.add(ft.Unique, ft.Column, short+"_"+ft.Column+"_key")
			indexes.add(ft.Index, ft.Column, short+"_"+ft.Column+"_idx")
			uindexes.add(ft.UIndex, ft.Column, short+"_"+ft.Column+"_idx")
			if ft.References != "" {
				fk, err := foreignKey(short, ft)
				if err != nil {
					return fmt.Errorf("weave: %s.%s: %w", goName, f.Name(), err)
				}
				st.ForeignKeys = append(st.ForeignKeys, fk)
			}
		}
		return nil
	}
	if err := walk(obj.Type().Underlying().(*types.Struct)); err != nil {
		return t, st, err
	}
	if len(st.Columns) == 0 {
		return t, st, fmt.Errorf("weave: %s has no columns", goName)
	}
	for _, g := range uniques {
		st.Uniques = append(st.Uniques, schema.Constraint{Name: g.name, Columns: g.cols})
	}
	for _, g := range indexes {
		st.Indexes = append(st.Indexes, schema.Index{Name: g.name, Columns: g.cols})
	}
	for _, g := range uindexes {
		st.Indexes = append(st.Indexes, schema.Index{Name: g.name, Columns: g.cols, Unique: true})
	}
	for _, d := range dirs {
		if err := applyDirective(&st, d, goName); err != nil {
			return t, st, err
		}
	}
	return t, st, nil
}

type group struct {
	name string
	cols []string
}

type groups []group

func (g *groups) add(names []string, col, single string) {
	for _, n := range names {
		if n == "" {
			n = single
		}
		i := slices.IndexFunc(*g, func(x group) bool { return x.name == n })
		if i < 0 {
			*g = append(*g, group{name: n})
			i = len(*g) - 1
		}
		(*g)[i].cols = append((*g)[i].cols, col)
	}
}

func foreignKey(table string, f schema.Field) (schema.ForeignKey, error) {
	parts := strings.Split(f.References, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return schema.ForeignKey{}, fmt.Errorf(`references needs "table.column" or "schema.table.column", got %q`, f.References)
	}
	fk := schema.ForeignKey{Name: table + "_" + f.Column + "_fkey", Columns: []string{f.Column}, RefTable: parts[len(parts)-2],
		RefColumns: []string{parts[len(parts)-1]}, OnDelete: f.OnDelete, OnUpdate: f.OnUpdate}
	if len(parts) == 3 {
		fk.RefSchema = parts[0]
	}
	return fk, nil
}

func checkForeignKeys(s schema.Schema) error {
	for _, t := range s.Tables {
		for _, fk := range t.ForeignKeys {
			ref := s.Table(fk.RefSchema, fk.RefTable)
			if ref == nil {
				continue // a table weave does not manage
			}
			if slices.ContainsFunc(fk.RefColumns, func(c string) bool { return ref.Column(c) == nil }) {
				return fmt.Errorf("weave: %s.%s references %s.%s, which has no such column", t.Key(), fk.Columns[0], ref.Key(), fk.RefColumns[0])
			}
		}
	}
	return nil
}

func relTarget(t types.Type) *types.Named {
	switch u := t.(type) {
	case *types.Slice:
		t = u.Elem()
	case *types.Pointer:
		t = u.Elem()
	}
	n, _ := t.(*types.Named)
	return n
}

var namedTypes = map[string]struct {
	sql      string
	nullable bool
}{
	"time.Time":                                  {"timestamp with time zone", false},
	"time.Duration":                              {"interval", false},
	"encoding/json.RawMessage":                   {"jsonb", false},
	"github.com/jackc/pgx/v5/pgtype.Numeric":     {"numeric", true},
	"github.com/jackc/pgx/v5/pgtype.Date":        {"date", true},
	"github.com/jackc/pgx/v5/pgtype.Timestamp":   {"timestamp without time zone", true},
	"github.com/jackc/pgx/v5/pgtype.Timestamptz": {"timestamp with time zone", true},
	"github.com/jackc/pgx/v5/pgtype.Interval":    {"interval", true},
}

func sqlType(t types.Type, enums map[*types.TypeName]string) (string, bool, types.Type, error) {
	if p, ok := t.(*types.Pointer); ok {
		typ, _, goType, err := sqlType(p.Elem(), enums)
		return typ, true, goType, err
	}
	// An alias is looked up by its own name first: json.RawMessage is an alias in newer Go releases.
	for _, obj := range []*types.TypeName{aliasObj(t), namedObj(types.Unalias(t))} {
		if obj == nil {
			continue
		}
		if e, ok := enums[obj]; ok {
			return quoteIfNeeded(e), false, t, nil
		}
		if obj.Pkg() != nil {
			if m, ok := namedTypes[obj.Pkg().Path()+"."+obj.Name()]; ok {
				return m.sql, m.nullable, t, nil
			}
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool:
			return "boolean", false, t, nil
		case types.Int8, types.Int16, types.Uint8:
			return "smallint", false, t, nil
		case types.Int32, types.Uint16:
			return "integer", false, t, nil
		case types.Int, types.Int64, types.Uint32, types.Uint, types.Uint64:
			return "bigint", false, t, nil
		case types.Float32:
			return "real", false, t, nil
		case types.Float64:
			return "double precision", false, t, nil
		case types.String:
			return "text", false, t, nil
		}
	case *types.Array:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && u.Len() == 16 && b.Kind() == types.Uint8 {
			return "uuid", false, t, nil
		}
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Uint8 {
			return "bytea", false, t, nil
		}
		if elem, nullable, _, err := sqlType(u.Elem(), enums); err == nil && elem != "" && !nullable && elem != "jsonb" && elem != "bytea" && !strings.HasSuffix(elem, "[]") {
			return elem + "[]", false, t, nil
		}
		return "jsonb", false, t, nil
	case *types.Map, *types.Interface:
		return "jsonb", false, t, nil
	case *types.Struct:
		if u.NumFields() == 2 {
			for i := range 2 {
				if v := u.Field(i); v.Name() == "Valid" && types.Identical(v.Type(), types.Typ[types.Bool]) {
					typ, _, goType, err := sqlType(u.Field(1-i).Type(), enums)
					return typ, true, goType, err
				}
			}
		}
		return "jsonb", false, t, nil
	}
	return "", false, t, nil
}

func aliasObj(t types.Type) *types.TypeName {
	if a, ok := t.(*types.Alias); ok {
		return a.Obj()
	}
	return nil
}

func namedObj(t types.Type) *types.TypeName {
	if n, ok := t.(*types.Named); ok {
		return n.Obj()
	}
	return nil
}

func quoteIfNeeded(name string) string {
	for i, r := range name {
		if !(r >= 'a' && r <= 'z' || r == '_' || i > 0 && r >= '0' && r <= '9') {
			return schema.Quote(name)
		}
	}
	return name
}

var initialisms = map[string]string{"id": "ID", "url": "URL", "uri": "URI", "http": "HTTP", "https": "HTTPS", "uuid": "UUID", "api": "API",
	"json": "JSON", "ip": "IP", "sql": "SQL", "html": "HTML", "xml": "XML", "ttl": "TTL", "ui": "UI", "db": "DB"}

func pascal(s string) string {
	var b strings.Builder
	for part := range strings.FieldsFuncSeq(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if up, ok := initialisms[strings.ToLower(part)]; ok {
			b.WriteString(up)
			continue
		}
		r := []rune(part)
		b.WriteString(strings.ToUpper(string(r[0])) + string(r[1:]))
	}
	out := b.String()
	if out == "" || unicode.IsDigit([]rune(out)[0]) {
		out = "T" + out
	}
	return out
}

type directive struct{ kind, arg string }

func directives(doc *ast.CommentGroup) []directive {
	if doc == nil {
		return nil
	}
	var out []directive
	for _, c := range doc.List {
		rest, ok := strings.CutPrefix(c.Text, "//weave:")
		if !ok {
			continue
		}
		kind, arg, _ := strings.Cut(strings.TrimSpace(rest), " ")
		out = append(out, directive{kind, strings.TrimSpace(arg)})
	}
	return out
}

func primary(dirs []directive) (string, string) {
	for _, d := range dirs {
		if d.kind == "table" || d.kind == "enum" {
			return d.kind, d.arg
		}
	}
	return "", ""
}

func applyDirective(st *schema.Table, d directive, goName string) error {
	switch d.kind {
	case "table", "enum":
		return nil
	case "check":
		name, expr, ok := strings.Cut(d.arg, " ")
		if !ok || strings.TrimSpace(expr) == "" {
			return fmt.Errorf("weave: //weave:check on %s needs a name and an expression, e.g. //weave:check price_positive price > 0", goName)
		}
		st.Checks = append(st.Checks, schema.Check{Name: name, Expr: schema.ExprText(expr)})
	case "index":
		ix, err := parseIndex(d.arg)
		if err != nil {
			return fmt.Errorf("weave: //weave:index on %s: %w", goName, err)
		}
		st.Indexes = append(st.Indexes, ix)
	case "fk":
		fk, err := parseFK(d.arg)
		if err != nil {
			return fmt.Errorf("weave: //weave:fk on %s: %w", goName, err)
		}
		st.ForeignKeys = append(st.ForeignKeys, fk)
	default:
		return fmt.Errorf("weave: unknown directive //weave:%s on %s", d.kind, goName)
	}
	return nil
}

func parseIndex(arg string) (schema.Index, error) {
	name, rest, ok := strings.Cut(strings.TrimSpace(arg), " ")
	if !ok {
		return schema.Index{}, fmt.Errorf("needs a name and columns")
	}
	ix := schema.Index{Name: name}
	rest = strings.TrimSpace(rest)
	if r, found := strings.CutPrefix(rest, "unique "); found {
		ix.Unique = true
		rest = strings.TrimSpace(r)
	}
	if i := strings.Index(rest, " where "); i >= 0 {
		ix.Where = schema.ExprText(rest[i+len(" where "):])
		rest = rest[:i]
	}
	ix.Columns = splitTop(rest)
	if len(ix.Columns) == 0 || slices.Contains(ix.Columns, "") {
		return schema.Index{}, fmt.Errorf("%s has no columns", name)
	}
	return ix, nil
}

func parseFK(arg string) (schema.ForeignKey, error) {
	f := strings.Fields(arg)
	if len(f) < 3 {
		return schema.ForeignKey{}, fmt.Errorf("needs a name, columns and a target, e.g. fk_name a,b other(x,y)")
	}
	fk := schema.ForeignKey{Name: f[0], Columns: splitTop(f[1])}
	target := f[2]
	open := strings.Index(target, "(")
	if open < 0 || !strings.HasSuffix(target, ")") {
		return fk, fmt.Errorf("target %q needs its columns in parentheses", target)
	}
	table, refs := target[:open], strings.Split(target[open+1:len(target)-1], ",")
	if sch, name, ok := strings.Cut(table, "."); ok {
		fk.RefSchema, fk.RefTable = sch, name
	} else {
		fk.RefTable = table
	}
	fk.RefColumns = refs
	if len(fk.Columns) != len(fk.RefColumns) {
		return fk, fmt.Errorf("%s has %d columns but %d referenced columns", f[0], len(fk.Columns), len(fk.RefColumns))
	}
	var err error
	for _, o := range f[3:] {
		k, v, _ := strings.Cut(o, "=")
		switch k {
		case "onDelete":
			fk.OnDelete, err = schema.RefAction(strings.ReplaceAll(v, "_", " "))
		case "onUpdate":
			fk.OnUpdate, err = schema.RefAction(strings.ReplaceAll(v, "_", " "))
		default:
			return fk, fmt.Errorf("unknown option %q", o)
		}
		if err != nil {
			return fk, err
		}
	}
	return fk, nil
}

func splitTop(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}
