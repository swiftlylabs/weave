// Command kvstudio serves a local browser UI over one key-value store.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/bolt"
	"github.com/swiftlylabs/weave/kv/redis"
	"github.com/swiftlylabs/weave/kv/studio"
)

const usage = `kvstudio: browse and edit a key-value store in the browser

  kvstudio -store bolt:app.db
  kvstudio -store redis://:pass@localhost:6379/0
  kvstudio -store cluster:redis://localhost:7000?addr=localhost:7001&addr=localhost:7002

-store is required. memory is not accepted: a separate process cannot see an in-process store.
`

func main() {
	store := flag.String("store", "", "store: bolt:<path>, redis://..., or cluster:<redis cluster URL>")
	addr := flag.String("addr", "127.0.0.1:4984", "listen address")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage); flag.PrintDefaults() }
	flag.Parse()
	if *store == "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *store, *addr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func open(spec string) (kv.Store, error) {
	switch {
	case spec == "memory":
		return nil, errors.New("weave: memory is in-process: kvstudio cannot see it")
	case strings.HasPrefix(spec, "bolt:"):
		return bolt.Open(strings.TrimPrefix(spec, "bolt:"))
	case strings.HasPrefix(spec, "cluster:"):
		return redis.OpenCluster(strings.TrimPrefix(spec, "cluster:"))
	case strings.HasPrefix(spec, "redis://"), strings.HasPrefix(spec, "rediss://"):
		return redis.Open(spec)
	}
	return nil, fmt.Errorf("weave: unknown store %q (use bolt:<path>, redis://... or cluster:<url>)", spec)
}

func run(ctx context.Context, spec, addr string) error {
	s, err := open(spec)
	if err != nil {
		return err
	}
	defer s.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	token := rand.Text()
	srv := &http.Server{Handler: studio.Handler(s, token), ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("weave kv studio: http://%s/?token=%s\n", ln.Addr(), token)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
