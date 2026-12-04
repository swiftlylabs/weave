package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

const usage = `weave: schema and migration toolkit for weave/pg

Usage: weave <command> [flags]

Commands:
  codegen    write weave_gen.go (typed tables, columns, relations) for the schema package
  generate   diff the schema package against the last snapshot and write the next migration
  migrate    apply pending migrations to the database
  push       make the database match the schema package directly, without migration files
  pull       read the database and write the schema package
  check      check the migrations directory: versions, snapshots and their order
  up         rewrite snapshots in the current snapshot format
  studio     browse and edit the database in a local web UI

Flags come from weave.json in the current directory when present ({"schema": "./db", "out": "./migrations",
"url": "postgres://..."}), then from the command line. The url defaults to $DATABASE_URL.
Run 'weave <command> -h' for the flags of a command.
`

type config struct {
	Schema  string   `json:"schema"`
	Out     string   `json:"out"`
	URL     string   `json:"url"`
	Schemas []string `json:"schemas"`
}

func main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Print(usage)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1], os.Args[2:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string, stdin io.Reader, stdout io.Writer) error {
	cfg := config{Schema: "./db", Out: "./migrations", URL: os.Getenv("DATABASE_URL")}
	if b, err := os.ReadFile("weave.json"); err == nil {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return fmt.Errorf("weave: weave.json: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fs := flag.NewFlagSet("weave "+cmd, flag.ContinueOnError)
	fs.StringVar(&cfg.Schema, "schema", cfg.Schema, "directory of the Go package with //weave:table structs")
	fs.StringVar(&cfg.Out, "out", cfg.Out, "migrations directory")
	fs.StringVar(&cfg.URL, "url", cfg.URL, "database URL")
	schemas := fs.String("schemas", strings.Join(cfg.Schemas, ","), "database schemas to read besides the current one, comma separated (pull, studio)")
	name := fs.String("name", "migration", "migration name (generate)")
	force := fs.Bool("force", false, "apply changes that drop data without asking (push)")
	pkg := fs.String("package", "db", "package name for a new schema file (pull)")
	addr := fs.String("addr", "127.0.0.1:4983", "listen address (studio)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *schemas != "" {
		cfg.Schemas = strings.Split(*schemas, ",")
	}
	k := &kit{cfg: cfg, in: bufio.NewReader(stdin), out: stdout}
	switch cmd {
	case "codegen":
		dir := cfg.Schema
		if os.Getenv("GOPACKAGE") != "" { // run by go generate, from inside the schema package
			dir = "."
		}
		if fs.NArg() > 0 {
			dir = fs.Arg(0)
		}
		return k.codegen(dir)
	case "generate":
		return k.generate(*name)
	case "migrate":
		return k.migrate(ctx)
	case "push":
		return k.push(ctx, *force)
	case "pull":
		return k.pull(ctx, *pkg)
	case "check":
		return k.check()
	case "up":
		return k.up()
	case "studio":
		return k.studio(ctx, *addr)
	}
	return fmt.Errorf("weave: unknown command %q\n\n%s", cmd, usage)
}

func (k *kit) connect(ctx context.Context) (*pgxpool.Pool, error) {
	if k.cfg.URL == "" {
		return nil, errors.New("weave: no database URL; set DATABASE_URL, -url or url in weave.json")
	}
	return pgxpool.New(ctx, k.cfg.URL)
}
