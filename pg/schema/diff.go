package schema

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

type Statement struct {
	SQL         string
	Destructive bool
}

type Plan struct {
	Statements []Statement
	Warnings   []string
}

func (p Plan) SQL() string {
	var b strings.Builder
	for _, s := range p.Statements {
		b.WriteString(s.SQL)
		if !strings.HasPrefix(s.SQL, "--") {
			b.WriteByte(';')
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (p Plan) Destructive() []string {
	var out []string
	for _, s := range p.Statements {
		if s.Destructive {
			out = append(out, s.SQL)
		}
	}
	return out
}

// Renames tells Diff which dropped-and-added pairs are really renames. Table keys are "name" for the current schema
// and "schema.name" otherwise; Tables maps an old key to the new name, Columns maps a new table key to old -> new.
type Renames struct {
	Tables  map[string]string
	Columns map[string]map[string]string
}

func Key(schema, name string) string {
	if schema == "" {
		return name
	}
	return schema + "." + name
}

func (t Table) Key() string {
	return Key(t.Schema, t.Name)
}

func TableCandidates(from, to Schema) (dropped, added []string) {
	return missing(from.Tables, to.Tables), missing(to.Tables, from.Tables)
}

type ColumnCandidates struct {
	Table          string
	Dropped, Added []string
}

func ColumnRenameCandidates(from, to Schema, tableRenames map[string]string) []ColumnCandidates {
	from = renameTables(from, tableRenames, nil)
	var out []ColumnCandidates
	for _, t := range to.Tables {
		old := from.Table(t.Schema, t.Name)
		if old == nil {
			continue
		}
		var c ColumnCandidates
		for _, col := range old.Columns {
			if t.Column(col.Name) == nil {
				c.Dropped = append(c.Dropped, col.Name)
			}
		}
		for _, col := range t.Columns {
			if old.Column(col.Name) == nil {
				c.Added = append(c.Added, col.Name)
			}
		}
		if len(c.Dropped) > 0 && len(c.Added) > 0 {
			c.Table = t.Key()
			out = append(out, c)
		}
	}
	return out
}

func missing(a, b []Table) []string {
	var out []string
	for _, t := range a {
		if !slices.ContainsFunc(b, func(o Table) bool { return o.Key() == t.Key() }) {
			out = append(out, t.Key())
		}
	}
	return out
}

// Diff returns the statements that turn from into to. Drops run first, then column changes, then adds.
func Diff(from, to Schema, r Renames) Plan {
	p := &planner{}
	from = renameTables(from, r.Tables, p)
	from = renameColumns(from, r.Columns, p)
	from.Sort()
	to.Sort()

	for _, e := range to.Enums {
		i := slices.IndexFunc(from.Enums, func(o Enum) bool { return o.Name == e.Name })
		if i < 0 {
			p.add(fmt.Sprintf("CREATE TYPE %s AS ENUM (%s)", Quote(e.Name), literals(e.Values)), false)
			continue
		}
		p.alterEnum(from.Enums[i], e)
	}

	fromT, toT := tableMap(from), tableMap(to)
	for _, k := range sortedKeys(toT) {
		if f := fromT[k]; f != nil {
			p.renameConstraints(f, toT[k])
		}
	}

	// Foreign keys go first, then indexes, constraints and checks: any of them may depend on a column that changes.
	for _, k := range sortedKeys(fromT) {
		f, t := fromT[k], toT[k]
		for _, fk := range f.ForeignKeys {
			if t == nil || !slices.ContainsFunc(t.ForeignKeys, func(o ForeignKey) bool { return equalFK(o, fk) }) {
				p.add("ALTER TABLE "+f.QName()+" DROP CONSTRAINT "+Quote(fk.Name), false)
			}
		}
	}
	for _, k := range sortedKeys(fromT) {
		f, t := fromT[k], toT[k]
		if t == nil {
			continue
		}
		for _, ix := range f.Indexes {
			if !slices.ContainsFunc(t.Indexes, func(o Index) bool { return equalIndex(o, ix) }) {
				p.add("DROP INDEX "+QName(f.Schema, ix.Name), false)
			}
		}
		for _, u := range f.Uniques {
			if !slices.ContainsFunc(t.Uniques, func(o Constraint) bool { return equalConstraint(o, u) }) {
				p.add("ALTER TABLE "+f.QName()+" DROP CONSTRAINT "+Quote(u.Name), false)
			}
		}
		for _, c := range f.Checks {
			if !slices.ContainsFunc(t.Checks, func(o Check) bool { return equalCheck(o, c) }) {
				p.add("ALTER TABLE "+f.QName()+" DROP CONSTRAINT "+Quote(c.Name), false)
			}
		}
		if len(f.PrimaryKey) > 0 && !slices.Equal(f.PrimaryKey, t.PrimaryKey) {
			p.add("ALTER TABLE "+f.QName()+" DROP CONSTRAINT "+Quote(pkName(f)), false)
		}
	}
	for _, k := range sortedKeys(fromT) {
		if toT[k] == nil {
			p.add("DROP TABLE "+fromT[k].QName(), true)
		}
	}

	for _, k := range sortedKeys(toT) {
		t, f := toT[k], fromT[k]
		if f == nil {
			p.createTable(t)
			continue
		}
		for _, c := range f.Columns {
			if t.Column(c.Name) == nil {
				p.add("ALTER TABLE "+t.QName()+" DROP COLUMN "+Quote(c.Name), true)
			}
		}
		for _, c := range t.Columns {
			old := f.Column(c.Name)
			if old == nil {
				if c.NotNull && c.Default == "" && !c.Identity {
					p.warn(fmt.Sprintf("adding NOT NULL column %s.%s without a default fails if the table has rows", t.Key(), c.Name))
				}
				p.add("ALTER TABLE "+t.QName()+" ADD COLUMN "+columnDef(c), false)
				continue
			}
			p.alterColumn(t, *old, c)
		}
		if len(t.PrimaryKey) > 0 && !slices.Equal(f.PrimaryKey, t.PrimaryKey) {
			p.add("ALTER TABLE "+t.QName()+" ADD CONSTRAINT "+Quote(pkName(t))+" PRIMARY KEY ("+quoteAll(t.PrimaryKey)+")", false)
		}
		for _, u := range t.Uniques {
			if !slices.ContainsFunc(f.Uniques, func(o Constraint) bool { return equalConstraint(o, u) }) {
				p.add("ALTER TABLE "+t.QName()+" ADD CONSTRAINT "+Quote(u.Name)+" UNIQUE ("+quoteAll(u.Columns)+")", false)
			}
		}
		for _, c := range t.Checks {
			if !slices.ContainsFunc(f.Checks, func(o Check) bool { return equalCheck(o, c) }) {
				p.warn(fmt.Sprintf("adding check %s on %s fails if existing rows violate it", c.Name, t.Key()))
				p.add("ALTER TABLE "+t.QName()+" ADD CONSTRAINT "+Quote(c.Name)+" CHECK ("+c.Expr+")", false)
			}
		}
	}

	for _, k := range sortedKeys(toT) {
		t, f := toT[k], fromT[k]
		for _, ix := range t.Indexes {
			if f == nil || !slices.ContainsFunc(f.Indexes, func(o Index) bool { return equalIndex(o, ix) }) {
				p.add(createIndex(t, ix), false)
			}
		}
	}
	for _, k := range sortedKeys(toT) {
		t, f := toT[k], fromT[k]
		for _, fk := range t.ForeignKeys {
			if f == nil || !slices.ContainsFunc(f.ForeignKeys, func(o ForeignKey) bool { return equalFK(o, fk) }) {
				p.add(addFK(t, fk), false)
			}
		}
	}
	for _, e := range from.Enums {
		if !slices.ContainsFunc(to.Enums, func(o Enum) bool { return o.Name == e.Name }) {
			p.add("DROP TYPE "+Quote(e.Name), true)
		}
	}
	return p.plan
}

type planner struct {
	plan Plan
}

func (p *planner) add(sql string, destructive bool) {
	p.plan.Statements = append(p.plan.Statements, Statement{SQL: sql, Destructive: destructive})
}

func (p *planner) warn(w string) {
	p.plan.Warnings = append(p.plan.Warnings, w)
}

func (p *planner) alterEnum(from, to Enum) {
	for i, v := range from.Values {
		if !slices.Contains(to.Values, v) {
			msg := fmt.Sprintf("PostgreSQL cannot remove value %q from enum %s; recreate the type by hand", v, to.Name)
			p.warn(msg)
			p.add("-- weave: "+msg, true)
			return
		}
		if i > 0 && slices.Index(to.Values, v) < slices.Index(to.Values, from.Values[i-1]) {
			msg := fmt.Sprintf("PostgreSQL cannot reorder the values of enum %s; recreate the type by hand", to.Name)
			p.warn(msg)
			p.add("-- weave: "+msg, true)
			return
		}
	}
	for i, v := range to.Values {
		if slices.Contains(from.Values, v) {
			continue
		}
		pos := ""
		if i > 0 {
			pos = " AFTER " + literal(to.Values[i-1])
		} else if len(to.Values) > 1 {
			pos = " BEFORE " + literal(to.Values[1])
		}
		p.add("ALTER TYPE "+Quote(to.Name)+" ADD VALUE "+literal(v)+pos, false)
	}
}

func (p *planner) createTable(t *Table) {
	defs := make([]string, 0, len(t.Columns)+len(t.Uniques)+len(t.Checks)+1)
	for _, c := range t.Columns {
		defs = append(defs, columnDef(c))
	}
	if len(t.PrimaryKey) > 0 {
		defs = append(defs, "CONSTRAINT "+Quote(pkName(t))+" PRIMARY KEY ("+quoteAll(t.PrimaryKey)+")")
	}
	for _, u := range t.Uniques {
		defs = append(defs, "CONSTRAINT "+Quote(u.Name)+" UNIQUE ("+quoteAll(u.Columns)+")")
	}
	for _, c := range t.Checks {
		defs = append(defs, "CONSTRAINT "+Quote(c.Name)+" CHECK ("+c.Expr+")")
	}
	p.add("CREATE TABLE "+t.QName()+" (\n\t"+strings.Join(defs, ",\n\t")+"\n)", false)
}

func (p *planner) alterColumn(t *Table, from, to Column) {
	alter := "ALTER TABLE " + t.QName() + " ALTER COLUMN " + Quote(to.Name)
	if from.Identity && !to.Identity {
		p.add(alter+" DROP IDENTITY", false)
	}
	// An old default may not cast to the new type, so it goes first and the new one is set after.
	if from.Type != to.Type && from.Default != "" {
		p.add(alter+" DROP DEFAULT", false)
		from.Default = ""
	}
	if from.Type != to.Type {
		p.add(alter+" SET DATA TYPE "+to.Type+" USING "+Quote(to.Name)+"::"+to.Type, true)
	}
	if from.Default != to.Default {
		if to.Default == "" {
			p.add(alter+" DROP DEFAULT", false)
		} else {
			p.add(alter+" SET DEFAULT "+to.Default, false)
		}
	}
	if from.NotNull != to.NotNull {
		if to.NotNull {
			p.warn(fmt.Sprintf("setting %s.%s NOT NULL fails if it holds NULLs", t.Key(), to.Name))
			p.add(alter+" SET NOT NULL", false)
		} else {
			p.add(alter+" DROP NOT NULL", false)
		}
	}
	if !from.Identity && to.Identity {
		p.add(alter+" ADD GENERATED BY DEFAULT AS IDENTITY", false)
	}
}

// renameConstraints turns a dropped and an added constraint with the same definition into a rename, which keeps
// a primary key that foreign keys depend on.
func (p *planner) renameConstraints(from, to *Table) {
	if len(from.PrimaryKey) > 0 && slices.Equal(from.PrimaryKey, to.PrimaryKey) && pkName(from) != pkName(to) {
		p.add("ALTER TABLE "+to.QName()+" RENAME CONSTRAINT "+Quote(pkName(from))+" TO "+Quote(pkName(to)), false)
		from.PKName = pkName(to)
	}
	for i, u := range from.Uniques {
		if j := renamedTo(to.Uniques, from.Uniques, u, func(c Constraint) string { return c.Name },
			func(a, b Constraint) bool { return slices.Equal(a.Columns, b.Columns) }); j >= 0 {
			p.add("ALTER TABLE "+to.QName()+" RENAME CONSTRAINT "+Quote(u.Name)+" TO "+Quote(to.Uniques[j].Name), false)
			from.Uniques[i].Name = to.Uniques[j].Name
		}
	}
	for i, ix := range from.Indexes {
		if j := renamedTo(to.Indexes, from.Indexes, ix, func(x Index) string { return x.Name }, sameIndexDef); j >= 0 {
			p.add("ALTER INDEX "+QName(to.Schema, ix.Name)+" RENAME TO "+Quote(to.Indexes[j].Name), false)
			from.Indexes[i].Name = to.Indexes[j].Name
		}
	}
	for i, fk := range from.ForeignKeys {
		if j := renamedTo(to.ForeignKeys, from.ForeignKeys, fk, func(x ForeignKey) string { return x.Name },
			func(a, b ForeignKey) bool { b.Name = a.Name; return equalFK(a, b) }); j >= 0 {
			p.add("ALTER TABLE "+to.QName()+" RENAME CONSTRAINT "+Quote(fk.Name)+" TO "+Quote(to.ForeignKeys[j].Name), false)
			from.ForeignKeys[i].Name = to.ForeignKeys[j].Name
		}
	}
}

func renamedTo[T any](to, from []T, x T, name func(T) string, same func(a, b T) bool) int {
	if slices.ContainsFunc(to, func(o T) bool { return name(o) == name(x) }) {
		return -1
	}
	return slices.IndexFunc(to, func(o T) bool {
		return same(x, o) && !slices.ContainsFunc(from, func(f T) bool { return name(f) == name(o) })
	})
}

func pkName(t *Table) string {
	if t.PKName != "" {
		return t.PKName
	}
	return t.Name + "_pkey"
}

func columnDef(c Column) string {
	def := Quote(c.Name) + " " + c.Type
	if c.Identity {
		def += " GENERATED BY DEFAULT AS IDENTITY"
	}
	if c.Default != "" {
		def += " DEFAULT " + c.Default
	}
	if c.NotNull {
		def += " NOT NULL"
	}
	return def
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func indexColumn(c string) string {
	if identifier.MatchString(c) {
		return Quote(c)
	}
	return c
}

func createIndex(t *Table, ix Index) string {
	unique := ""
	if ix.Unique {
		unique = "UNIQUE "
	}
	cols := make([]string, len(ix.Columns))
	for i, c := range ix.Columns {
		cols[i] = indexColumn(c)
	}
	sql := "CREATE " + unique + "INDEX " + Quote(ix.Name) + " ON " + t.QName() + " (" + strings.Join(cols, ", ") + ")"
	if ix.Where != "" {
		sql += " WHERE " + ExprText(ix.Where)
	}
	return sql
}

func addFK(t *Table, fk ForeignKey) string {
	sql := "ALTER TABLE " + t.QName() + " ADD CONSTRAINT " + Quote(fk.Name) + " FOREIGN KEY (" + quoteAll(fk.Columns) +
		") REFERENCES " + QName(fk.RefSchema, fk.RefTable) + " (" + quoteAll(fk.RefColumns) + ")"
	if fk.OnDelete != "" {
		sql += " ON DELETE " + fk.OnDelete
	}
	if fk.OnUpdate != "" {
		sql += " ON UPDATE " + fk.OnUpdate
	}
	return sql
}

func equalConstraint(a, b Constraint) bool {
	return a.Name == b.Name && slices.Equal(a.Columns, b.Columns)
}

func equalCheck(a, b Check) bool {
	return a.Name == b.Name && exprKey(a.Expr) == exprKey(b.Expr)
}

func equalIndex(a, b Index) bool {
	return a.Name == b.Name && sameIndexDef(a, b)
}

func sameIndexDef(a, b Index) bool {
	if a.Unique != b.Unique || exprKey(a.Where) != exprKey(b.Where) || len(a.Columns) != len(b.Columns) {
		return false
	}
	for i := range a.Columns {
		if exprKey(a.Columns[i]) != exprKey(b.Columns[i]) {
			return false
		}
	}
	return true
}

func equalFK(a, b ForeignKey) bool {
	return a.Name == b.Name && slices.Equal(a.Columns, b.Columns) && a.RefSchema == b.RefSchema && a.RefTable == b.RefTable &&
		slices.Equal(a.RefColumns, b.RefColumns) && a.OnDelete == b.OnDelete && a.OnUpdate == b.OnUpdate
}

func renameIdent(s, old, nw string) string {
	return regexp.MustCompile(`\b`+regexp.QuoteMeta(old)+`\b`).ReplaceAllString(s, nw)
}

func renameTables(s Schema, renames map[string]string, p *planner) Schema {
	s = clone(s)
	for _, old := range slices.Sorted(maps.Keys(renames)) {
		nw := renames[old]
		for i := range s.Tables {
			t := &s.Tables[i]
			if t.Key() != old {
				continue
			}
			if p != nil {
				p.add("ALTER TABLE "+t.QName()+" RENAME TO "+Quote(nw), false)
			}
			for j := range s.Tables {
				for k := range s.Tables[j].ForeignKeys {
					if fk := &s.Tables[j].ForeignKeys[k]; fk.RefSchema == t.Schema && fk.RefTable == t.Name {
						fk.RefTable = nw
					}
				}
			}
			t.PKName = pkName(t) // the constraint keeps its old name until renameConstraints renames it
			t.Name = nw
		}
	}
	return s
}

func renameColumns(s Schema, renames map[string]map[string]string, p *planner) Schema {
	for _, key := range slices.Sorted(maps.Keys(renames)) {
		for i := range s.Tables {
			t := &s.Tables[i]
			if t.Key() != key {
				continue
			}
			cols := renames[key]
			for _, old := range slices.Sorted(maps.Keys(cols)) {
				nw := cols[old]
				c := t.Column(old)
				if c == nil {
					continue
				}
				p.add("ALTER TABLE "+t.QName()+" RENAME COLUMN "+Quote(old)+" TO "+Quote(nw), false)
				c.Name = nw
				rename := func(names []string) {
					for k, n := range names {
						names[k] = renameIdent(n, old, nw)
					}
				}
				rename(t.PrimaryKey)
				for j := range t.Uniques {
					rename(t.Uniques[j].Columns)
				}
				for j := range t.Indexes {
					rename(t.Indexes[j].Columns)
					t.Indexes[j].Where = renameIdent(t.Indexes[j].Where, old, nw)
				}
				for j := range t.Checks {
					t.Checks[j].Expr = renameIdent(t.Checks[j].Expr, old, nw)
				}
				for j := range t.ForeignKeys {
					rename(t.ForeignKeys[j].Columns)
				}
				for j := range s.Tables {
					for k := range s.Tables[j].ForeignKeys {
						if fk := &s.Tables[j].ForeignKeys[k]; fk.RefSchema == t.Schema && fk.RefTable == t.Name {
							rename(fk.RefColumns)
						}
					}
				}
			}
		}
	}
	return s
}

func clone(s Schema) Schema {
	b, _ := json.Marshal(s)
	var out Schema
	json.Unmarshal(b, &out)
	return out
}

func tableMap(s Schema) map[string]*Table {
	m := map[string]*Table{}
	for i := range s.Tables {
		m[s.Tables[i].Key()] = &s.Tables[i]
	}
	return m
}

func sortedKeys(m map[string]*Table) []string {
	return slices.Sorted(maps.Keys(m))
}

func quoteAll(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = Quote(n)
	}
	return strings.Join(q, ", ")
}

func literal(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func literals(vs []string) string {
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = literal(v)
	}
	return strings.Join(q, ", ")
}
