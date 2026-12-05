package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/swiftlylabs/weave/kv"
	"github.com/swiftlylabs/weave/kv/bolt"
	"github.com/swiftlylabs/weave/kv/etcd"
	"github.com/swiftlylabs/weave/kv/memory"
	"github.com/swiftlylabs/weave/kv/redis"
)

type Session struct {
	User  string   `json:"user"`
	Roles []string `json:"roles"`
}

type Email struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
}

var (
	Sessions = kv.NewModel[Session]("session:", kv.TTL(time.Hour))
	Features = kv.NewModel[string]("feature:")
	Profiles = kv.NewHash[string]("profile:")
	Tags     = kv.NewSet[string]("post-tags:")
	Scores   = kv.NewSortedSet[string]("leaderboard:")
	Outbox   = kv.NewList[Email]("outbox:")
	Views    = kv.NewCounter("views:", kv.TTL(24*time.Hour))
)

var migrations = []kv.Migration{
	{
		Version: 1,
		Name:    "seed feature flags",
		Up: func(ctx context.Context, s kv.Store) error {
			return s.Set(ctx, "flag:new-ui", []byte("off"), 0)
		},
		Down: func(ctx context.Context, s kv.Store) error {
			return s.Delete(ctx, "flag:new-ui")
		},
	},
	{
		Version: 2,
		Name:    "rename flag keys to feature:",
		Up: func(ctx context.Context, s kv.Store) error {
			keys, err := s.Keys(ctx, "flag:")
			if err != nil {
				return err
			}
			for _, k := range keys {
				v, err := s.Get(ctx, k)
				if err != nil {
					return err
				}
				if err := Features.Set(ctx, s, strings.TrimPrefix(k, "flag:"), string(v)); err != nil {
					return err
				}
				if err := s.Delete(ctx, k); err != nil {
					return err
				}
			}
			return nil
		},
	},
}

func open() (kv.Store, error) {
	switch url := os.Getenv("STORE"); {
	case url == "" || url == "memory":
		return memory.New(), nil
	case strings.HasPrefix(url, "bolt:"):
		return bolt.Open(strings.TrimPrefix(url, "bolt:"))
	case strings.HasPrefix(url, "etcd://"), strings.HasPrefix(url, "etcds://"):
		return etcd.Open(url)
	default:
		return redis.Open(url)
	}
}

func main() {
	ctx := context.Background()
	s, err := open()
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	if err := run(ctx, s); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, s kv.Store) error {
	if err := kv.Migrate(ctx, s, migrations); err != nil {
		return err
	}
	features, err := Features.All(ctx, s)
	if err != nil {
		return err
	}
	fmt.Println("features:", features)

	if err := Sessions.Set(ctx, s, "abc", Session{User: "ada", Roles: []string{"admin"}}); err != nil {
		return err
	}
	sess, err := Sessions.Get(ctx, s, "abc")
	if err != nil {
		return err
	}
	fmt.Printf("session: %+v\n", sess)

	if err := Profiles.SetMany(ctx, s, "ada", map[string]string{"name": "Ada Lovelace", "city": "London"}); err != nil {
		return err
	}
	city, err := Profiles.Get(ctx, s, "ada", "city")
	if err != nil {
		return err
	}
	fmt.Println("city:", city)

	if err := Tags.Add(ctx, s, "post-1", "go", "databases", "go"); err != nil {
		return err
	}
	tags, err := Tags.Members(ctx, s, "post-1")
	if err != nil {
		return err
	}
	fmt.Println("tags:", tags)

	for player, score := range map[string]float64{"ada": 30, "bo": 50, "cy": 10} {
		if err := Scores.Add(ctx, s, "weekly", score, player); err != nil {
			return err
		}
	}
	top, err := Scores.Range(ctx, s, "weekly", 0, 1, true)
	if err != nil {
		return err
	}
	fmt.Printf("top two: %+v\n", top)

	if err := Outbox.Push(ctx, s, "mail", Email{To: "ada@example.com", Subject: "Welcome"}); err != nil {
		return err
	}
	next, err := Outbox.PopFront(ctx, s, "mail")
	if err != nil {
		return err
	}
	fmt.Printf("sending: %+v\n", next)

	views, err := Views.Incr(ctx, s, "post-1", 1)
	if err != nil {
		return err
	}
	fmt.Println("views:", views)

	if _, err := s.Append(ctx, "events", map[string][]byte{"type": []byte("signup"), "user": []byte("ada")}); err != nil {
		return err
	}
	events, err := s.Range(ctx, "events", "-", "+", 0)
	if err != nil {
		return err
	}
	for _, e := range events {
		fmt.Printf("event %s: %s %s\n", e.ID, e.Fields["type"], e.Fields["user"])
	}
	if _, err := s.Trim(ctx, "events", 100); err != nil {
		return err
	}
	kind, err := s.Type(ctx, "events")
	if err != nil {
		return err
	}
	fmt.Println("events is a", kind)

	bus, ok := s.(kv.Bus)
	if !ok {
		fmt.Println("pub/sub: this store has no bus")
		return nil
	}
	sub, err := bus.Subscribe(ctx, "signups")
	if err != nil {
		return err
	}
	defer sub.Close()
	if _, err := bus.Publish(ctx, "signups", []byte("ada")); err != nil {
		return err
	}
	select {
	case m := <-sub.Messages():
		fmt.Printf("received on %s: %s\n", m.Channel, m.Payload)
	case <-time.After(5 * time.Second):
		return fmt.Errorf("no message on signups within 5s")
	}
	return nil
}
