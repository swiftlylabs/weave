package cmd_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "weave-cli")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "weave.exe")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/weave").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func weave(t *testing.T, dir, stdin string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mustWeave(t *testing.T, dir, stdin string, env []string, args ...string) string {
	t.Helper()
	out, err := weave(t, dir, stdin, env, args...)
	if err != nil {
		t.Fatalf("weave %v: %v\n%s", args, err, out)
	}
	return out
}

func project(t *testing.T, schemaSrc string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.26\n")
	write(t, filepath.Join(dir, "db", "schema.go"), schemaSrc)
	return dir
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const v1 = `package db

//weave:table users
type User struct {
	ID    int64  ` + "`db:\"id,pk,identity\"`" + `
	Email string ` + "`db:\",unique\"`" + `
}
`

const v2 = `package db

//weave:table users
type User struct {
	ID    int64  ` + "`db:\"id,pk,identity\"`" + `
	Mail  string ` + "`db:\",unique\"`" + `
	Admin bool   ` + "`default:\"false\"`" + `
}
`

func TestGenerateCheckUp(t *testing.T) {
	dir := project(t, v1)
	out := mustWeave(t, dir, "", nil, "generate", "-name", "Create users!")
	if !strings.Contains(out, filepath.Join("migrations", "0001_create_users.up.sql")) {
		t.Fatal(out)
	}
	up := read(t, filepath.Join(dir, "migrations", "0001_create_users.up.sql"))
	if !strings.Contains(up, `CREATE TABLE "users"`) || !strings.Contains(read(t, filepath.Join(dir, "migrations", "0001_create_users.down.sql")), `DROP TABLE "users"`) {
		t.Fatal(up)
	}
	mustWeave(t, dir, "", nil, "check")
	if out := mustWeave(t, dir, "", nil, "generate"); !strings.Contains(out, "no schema changes") {
		t.Fatal(out)
	}

	write(t, filepath.Join(dir, "db", "schema.go"), v2)
	if out, err := weave(t, dir, "", nil, "check"); err == nil || !strings.Contains(out, "changes that are in no migration") {
		t.Fatalf("check sees an ungenerated change: %v\n%s", err, out)
	}
	out = mustWeave(t, dir, "1\n", nil, "generate", "-name", "rename")
	if !strings.Contains(out, "Column users.mail is new. Was it renamed from one of these columns?") {
		t.Fatal(out)
	}
	up = read(t, filepath.Join(dir, "migrations", "0002_rename.up.sql"))
	down := read(t, filepath.Join(dir, "migrations", "0002_rename.down.sql"))
	for _, want := range []string{`RENAME COLUMN "email" TO "mail"`, `RENAME CONSTRAINT "users_email_key" TO "users_mail_key"`, `ADD COLUMN "admin" boolean DEFAULT false NOT NULL`} {
		if !strings.Contains(up, want) {
			t.Errorf("up has no %s:\n%s", want, up)
		}
	}
	if !strings.Contains(down, `RENAME COLUMN "mail" TO "email"`) || !strings.Contains(down, `DROP COLUMN "admin"`) || strings.Contains(down, `DROP COLUMN "mail"`) {
		t.Fatalf("the down migration renames back:\n%s", down)
	}
	mustWeave(t, dir, "", nil, "check")

	snap := filepath.Join(dir, "migrations", "meta", "0002_snapshot.json")
	good := read(t, snap)
	write(t, snap, regexp.MustCompile(`"prevId": "[^"]+"`).ReplaceAllString(good, `"prevId": "other-branch"`))
	if out, err := weave(t, dir, "", nil, "check"); err == nil || !strings.Contains(out, "0002_snapshot.json does not follow 0001_snapshot.json") {
		t.Fatalf("check sees two branches: %v\n%s", err, out)
	}
	write(t, snap, strings.ReplaceAll(good, "\n", "\r\n"))
	if out := mustWeave(t, dir, "", nil, "up"); !strings.Contains(out, "upgraded 1 of 2 snapshots") || read(t, snap) != good {
		t.Fatalf("up rewrites snapshots in the current format: %s", out)
	}
}

func connect(t *testing.T) (url string, conn *pgx.Conn) {
	base := os.Getenv("WEAVE_POSTGRES_URL")
	if base == "" {
		t.Skip("WEAVE_POSTGRES_URL is not set")
	}
	ctx := context.Background()
	name := fmt.Sprintf("weave_cli_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
		admin.Close(ctx)
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	url = base + sep + "search_path=" + name
	conn, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	return url, conn
}

func TestMigratePushPull(t *testing.T) {
	url, conn := connect(t)
	env := []string{"DATABASE_URL=" + url}
	ctx := context.Background()
	dir := project(t, v1)
	mustWeave(t, dir, "", nil, "generate", "-name", "init")
	write(t, filepath.Join(dir, "db", "schema.go"), v2)
	mustWeave(t, dir, "1\n", nil, "generate", "-name", "rename")
	out := mustWeave(t, dir, "", env, "migrate")
	if !strings.Contains(out, "applied 1") || !strings.Contains(out, "applied 2") {
		t.Fatal(out)
	}
	if out := mustWeave(t, dir, "", env, "migrate"); !strings.Contains(out, "nothing to apply") {
		t.Fatal(out)
	}
	if out := mustWeave(t, dir, "", env, "push"); !strings.Contains(out, "the database is up to date") {
		t.Fatalf("migrations leave nothing for push: %s", out)
	}

	write(t, filepath.Join(dir, "db", "schema.go"), strings.Replace(strings.Replace(v2, "Admin bool", "Admin int32", 1), `default:"false"`, `default:"0"`, 1))
	if out, err := weave(t, dir, "n\n", env, "push"); err == nil || !strings.Contains(out, "These statements can drop data") {
		t.Fatalf("push asks before a type change: %v\n%s", err, out)
	}
	mustWeave(t, dir, "", env, "push", "-force")
	var typ string
	conn.QueryRow(ctx, "SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND column_name = 'admin'").Scan(&typ)
	if typ != "integer" {
		t.Fatalf("push -force applies it: %s", typ)
	}

	pulled := t.TempDir()
	write(t, filepath.Join(pulled, "go.mod"), "module pulled\n\ngo 1.26\n")
	out = mustWeave(t, pulled, "", env, "pull", "-package", "models")
	if !strings.Contains(out, "with 1 tables") || !strings.Contains(out, "0000_snapshot.json as the baseline") {
		t.Fatal(out)
	}
	src := read(t, filepath.Join(pulled, "db", "schema.go"))
	if !strings.Contains(src, "package models") || !strings.Contains(src, "//weave:table users") || !strings.Contains(src, `Mail  string `+"`"+`db:"mail,unique"`+"`") {
		t.Fatal(src)
	}
	if out := mustWeave(t, pulled, "", nil, "generate"); !strings.Contains(out, "no schema changes") {
		t.Fatalf("the baseline matches the pulled schema: %s", out)
	}
	if out, err := weave(t, pulled, "", env, "pull"); err == nil || !strings.Contains(out, "exists") {
		t.Fatalf("pull never overwrites a schema file: %v %s", err, out)
	}
}
