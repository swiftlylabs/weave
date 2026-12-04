package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/swiftlylabs/weave/pg"
	"github.com/swiftlylabs/weave/pg/codegen"
	"github.com/swiftlylabs/weave/pg/schema"
)

type kit struct {
	cfg config
	in  *bufio.Reader
	out io.Writer
}

func (k *kit) printf(format string, args ...any) {
	fmt.Fprintf(k.out, format, args...)
}

func (k *kit) unmanaged(live schema.Schema) {
	for _, u := range live.Unmanaged {
		k.printf("note: not managed by weave, left as it is: %s\n", u)
	}
}

func (k *kit) codegen(dir string) error {
	path, err := codegen.Generate(dir)
	if err == nil {
		k.printf("wrote %s\n", path)
	}
	return err
}

func (k *kit) load() (*codegen.Package, error) {
	p, err := codegen.Load(k.cfg.Schema)
	if err != nil {
		return nil, err
	}
	if src, err := p.Source(); err == nil {
		if cur, err := os.ReadFile(filepath.Join(p.Dir, codegen.GenFile)); err == nil && !bytes.Equal(cur, src) {
			k.printf("note: %s is out of date; run weave codegen\n", filepath.Join(k.cfg.Schema, codegen.GenFile))
		}
	}
	return p, nil
}

type snapshot struct {
	version int64
	path    string
	schema  schema.Schema
}

var snapshotFile = regexp.MustCompile(`^(\d+)_snapshot\.json$`)

func (k *kit) snapshots() ([]snapshot, error) {
	dir := filepath.Join(k.cfg.Out, "meta")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []snapshot
	for _, e := range entries {
		m := snapshotFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		v, _ := strconv.ParseInt(m[1], 10, 64)
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		s, err := schema.Parse(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, snapshot{version: v, path: path, schema: s})
	}
	slices.SortFunc(out, func(a, b snapshot) int { return int(a.version - b.version) })
	return out, nil
}

func (k *kit) migrations() ([]pg.Migration, error) {
	if _, err := os.Stat(k.cfg.Out); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return pg.LoadMigrations(os.DirFS(k.cfg.Out))
}

func (k *kit) generate(name string) error {
	p, err := k.load()
	if err != nil {
		return err
	}
	snaps, err := k.snapshots()
	if err != nil {
		return err
	}
	ms, err := k.migrations()
	if err != nil {
		return err
	}
	prev := schema.Schema{Version: schema.Version}
	var next int64 = 1
	if len(snaps) > 0 {
		prev = snaps[len(snaps)-1].schema
		next = snaps[len(snaps)-1].version + 1
	}
	if len(ms) > 0 {
		next = max(next, ms[len(ms)-1].Version+1)
	}
	renames := k.askRenames(prev, p.Schema)
	up := schema.Diff(prev, p.Schema, renames)
	if len(up.Statements) == 0 {
		k.printf("no schema changes\n")
		return nil
	}
	down := schema.Diff(p.Schema, prev, invert(renames))
	cur := p.Schema
	cur.ID, cur.PrevID = rand.Text(), prev.ID
	base := fmt.Sprintf("%04d_%s", next, migrationName(name))
	if err := os.MkdirAll(filepath.Join(k.cfg.Out, "meta"), 0o755); err != nil {
		return err
	}
	files := map[string][]byte{
		filepath.Join(k.cfg.Out, base+".up.sql"):                                  []byte(up.SQL()),
		filepath.Join(k.cfg.Out, base+".down.sql"):                                []byte(down.SQL()),
		filepath.Join(k.cfg.Out, "meta", fmt.Sprintf("%04d_snapshot.json", next)): cur.JSON(),
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if err := os.WriteFile(path, files[path], 0o644); err != nil {
			return err
		}
		k.printf("wrote %s\n", path)
	}
	for _, w := range up.Warnings {
		k.printf("warning: %s\n", w)
	}
	for _, w := range down.Warnings {
		k.printf("warning (down migration): %s\n", w)
	}
	return nil
}

func migrationName(s string) string {
	s = strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(s), "_"), "_")
	if s == "" {
		return "migration"
	}
	return s
}

func invert(r schema.Renames) schema.Renames {
	out := schema.Renames{Tables: map[string]string{}, Columns: map[string]map[string]string{}}
	newKey := map[string]string{} // new table key -> old table key
	for old, nw := range r.Tables {
		sch, name := splitKey(old)
		out.Tables[schema.Key(sch, nw)] = name
		newKey[schema.Key(sch, nw)] = old
	}
	for table, cols := range r.Columns {
		key := table
		if old, ok := newKey[table]; ok {
			key = old
		}
		inv := map[string]string{}
		for o, n := range cols {
			inv[n] = o
		}
		out.Columns[key] = inv
	}
	return out
}

func (k *kit) askRenames(from, to schema.Schema) schema.Renames {
	r := schema.Renames{Tables: map[string]string{}, Columns: map[string]map[string]string{}}
	dropped, added := schema.TableCandidates(from, to)
	for _, a := range added {
		sch, name := splitKey(a)
		var options []string // a table can only be renamed within its schema
		for _, d := range dropped {
			if ds, _ := splitKey(d); ds == sch {
				options = append(options, d)
			}
		}
		if i := k.choose(fmt.Sprintf("Table %s is new. Was it renamed from one of these tables?", a), options); i >= 0 {
			r.Tables[options[i]] = name
			dropped = slices.DeleteFunc(dropped, func(d string) bool { return d == options[i] })
		}
	}
	for _, c := range schema.ColumnRenameCandidates(from, to, r.Tables) {
		dropped := c.Dropped
		for _, a := range c.Added {
			if i := k.choose(fmt.Sprintf("Column %s.%s is new. Was it renamed from one of these columns?", c.Table, a), dropped); i >= 0 {
				if r.Columns[c.Table] == nil {
					r.Columns[c.Table] = map[string]string{}
				}
				r.Columns[c.Table][dropped[i]] = a
				dropped = slices.Delete(slices.Clone(dropped), i, i+1)
			}
		}
	}
	return r
}

func splitKey(key string) (sch, name string) {
	if s, n, ok := strings.Cut(key, "."); ok {
		return s, n
	}
	return "", key
}

func (k *kit) choose(question string, options []string) int {
	if len(options) == 0 {
		return -1
	}
	k.printf("%s\n  0) no, it is new\n", question)
	for i, o := range options {
		k.printf("  %d) %s\n", i+1, o)
	}
	k.printf("> ")
	line, _ := k.in.ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(options) {
		return -1
	}
	return n - 1
}

func (k *kit) migrate(ctx context.Context) error {
	ms, err := k.migrations()
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		k.printf("no migrations in %s\n", k.cfg.Out)
		return nil
	}
	db, err := k.connect(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	before, err := pg.Applied(ctx, db)
	if err != nil {
		return err
	}
	err = pg.Migrate(ctx, db, ms)
	after, _ := pg.Applied(ctx, db)
	for _, v := range after {
		if !slices.Contains(before, v) {
			k.printf("applied %d\n", v)
		}
	}
	if err == nil && len(after) == len(before) {
		k.printf("nothing to apply\n")
	}
	return err
}

func (k *kit) push(ctx context.Context, force bool) error {
	p, err := k.load()
	if err != nil {
		return err
	}
	db, err := k.connect(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	live, err := schema.Introspect(ctx, db, schema.Schemas(p.Schema)...)
	if err != nil {
		return err
	}
	k.unmanaged(live)
	plan := schema.Diff(live, p.Schema, k.askRenames(live, p.Schema))
	if len(plan.Statements) == 0 {
		k.printf("the database is up to date\n")
		return nil
	}
	k.printf("%s", plan.SQL())
	for _, w := range plan.Warnings {
		k.printf("warning: %s\n", w)
	}
	if lost := plan.Destructive(); len(lost) > 0 && !force {
		k.printf("\nThese statements can drop data:\n  %s\nApply them? [y/N] ", strings.Join(lost, "\n  "))
		line, _ := k.in.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("weave: push cancelled")
		}
	}
	if err := schema.Apply(ctx, db, plan); err != nil {
		return err
	}
	k.printf("applied %d statements\n", len(plan.Statements))
	return nil
}

func (k *kit) pull(ctx context.Context, pkg string) error {
	file := filepath.Join(k.cfg.Schema, "schema.go")
	if _, err := os.Stat(file); err == nil {
		return fmt.Errorf("weave: %s exists; pull only writes a new file, so move it away first", file)
	}
	db, err := k.connect(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	live, err := schema.Introspect(ctx, db, append([]string{""}, k.cfg.Schemas...)...)
	if err != nil {
		return err
	}
	k.unmanaged(live)
	src, err := codegen.Pull(live, pkg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(k.cfg.Schema, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(file, src, 0o644); err != nil {
		return err
	}
	k.printf("wrote %s with %d tables and %d enums\n", file, len(live.Tables), len(live.Enums))
	if len(live.Tables) == 0 {
		return nil
	}
	if err := k.codegen(k.cfg.Schema); err != nil {
		return err
	}
	snaps, err := k.snapshots()
	if err != nil || len(snaps) > 0 {
		return err
	}
	// A baseline snapshot makes the next generate diff against what the database already has.
	p, err := codegen.Load(k.cfg.Schema)
	if err != nil {
		return err
	}
	base := p.Schema
	base.ID = rand.Text()
	path := filepath.Join(k.cfg.Out, "meta", "0000_snapshot.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	k.printf("wrote %s as the baseline for weave generate\n", path)
	return os.WriteFile(path, base.JSON(), 0o644)
}

func (k *kit) check() error {
	snaps, err := k.snapshots()
	if err != nil {
		return err
	}
	ms, err := k.migrations()
	if err != nil {
		return err
	}
	var problems []string
	for i, s := range snaps {
		name := filepath.Base(s.path)
		switch {
		case i == 0 && s.schema.PrevID != "":
			problems = append(problems, name+" follows a snapshot that is not there")
		case i > 0 && s.version == snaps[i-1].version:
			problems = append(problems, fmt.Sprintf("two snapshots have version %d", s.version))
		case i > 0 && s.schema.PrevID != snaps[i-1].schema.ID:
			problems = append(problems, fmt.Sprintf("%s does not follow %s: migrations were generated on two branches; "+
				"delete the newer one and its migration, then run weave generate again", name, filepath.Base(snaps[i-1].path)))
		}
		if s.version > 0 && !slices.ContainsFunc(ms, func(m pg.Migration) bool { return m.Version == s.version }) {
			problems = append(problems, fmt.Sprintf("%s has no migration %04d_*.up.sql", name, s.version))
		}
	}
	for _, m := range ms {
		if !slices.ContainsFunc(snaps, func(s snapshot) bool { return s.version == m.Version }) && len(snaps) > 0 {
			problems = append(problems, fmt.Sprintf("migration %04d_%s has no snapshot", m.Version, m.Name))
		}
	}
	if _, err := os.Stat(k.cfg.Schema); err == nil && len(snaps) > 0 {
		p, err := codegen.Load(k.cfg.Schema)
		if err != nil {
			return err
		}
		if plan := schema.Diff(snaps[len(snaps)-1].schema, p.Schema, schema.Renames{}); len(plan.Statements) > 0 {
			problems = append(problems, "the schema package has changes that are in no migration; run weave generate")
		}
	}
	if len(problems) > 0 {
		return errors.New("weave: check failed:\n  " + strings.Join(problems, "\n  "))
	}
	k.printf("ok: %d migrations, %d snapshots\n", len(ms), len(snaps))
	return nil
}

func (k *kit) up() error {
	snaps, err := k.snapshots()
	if err != nil {
		return err
	}
	n := 0
	for _, s := range snaps {
		b := s.schema.JSON()
		if cur, _ := os.ReadFile(s.path); bytes.Equal(cur, b) {
			continue
		}
		if err := os.WriteFile(s.path, b, 0o644); err != nil {
			return err
		}
		n++
	}
	k.printf("upgraded %d of %d snapshots to version %d\n", n, len(snaps), schema.Version)
	return nil
}
