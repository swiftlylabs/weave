package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/swiftlylabs/weave/example/postgres/db"
	"github.com/swiftlylabs/weave/pg"
)

//go:embed migrations
var files embed.FS

func main() {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("set DATABASE_URL, e.g. postgres://postgres:postgres@localhost:5432/postgres")
	}
	ctx := context.Background()
	conn, err := pgxpool.New(ctx, url)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	dir, _ := fs.Sub(files, "migrations")
	migrations, err := pg.LoadMigrations(dir)
	if err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 1 && os.Args[1] == "down" {
		if err := pg.Rollback(ctx, conn, migrations, len(migrations)); err != nil {
			log.Fatal(err)
		}
		fmt.Println("rolled back every migration")
		return
	}
	if err := pg.Migrate(ctx, conn, migrations); err != nil {
		log.Fatal(err)
	}

	a, b, s := db.Authors, db.Books, db.Shelves
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// Upserts keep the example safe to run twice.
		authors, err := pg.Insert(tx, a).
			Values(db.Author{Name: "Ursula K. Le Guin"}, db.Author{Name: "Frank Herbert"}).
			OnConflict(a.Name).DoUpdate(pg.SetExpr(a.Name, pg.Excluded(a.Name))).
			Returning(ctx)
		if err != nil {
			return err
		}
		rating := 4.5
		books, err := pg.Insert(tx, b).Values(
			db.Book{AuthorID: authors[0].ID, Title: "A Wizard of Earthsea", Year: 1968, Genre: db.Fantasy, Rating: &rating},
			db.Book{AuthorID: authors[0].ID, Title: "The Dispossessed", Year: 1974, Genre: db.ScienceFict},
			db.Book{AuthorID: authors[1].ID, Title: "Dune", Year: 1965, Genre: db.ScienceFict, Rating: &rating},
		).OnConflict(b.Title).DoUpdate(pg.SetExpr(b.Year, pg.Excluded(b.Year))).Returning(ctx)
		if err != nil {
			return err
		}
		shelf, err := pg.Insert(tx, s).Values(db.Shelf{Label: "favourites"}).
			OnConflict(s.Label).DoUpdate(pg.SetExpr(s.Label, pg.Excluded(s.Label))).ReturningOne(ctx)
		if err != nil {
			return err
		}
		_, err = pg.Insert(tx, db.ShelfBooks).
			Values(db.ShelfBook{ShelfID: shelf.ID, BookID: books[0].ID}, db.ShelfBook{ShelfID: shelf.ID, BookID: books[2].ID}).
			OnConflict().DoNothing().Exec(ctx)
		return err
	})
	if err != nil {
		log.Fatal(err)
	}

	scifi, err := pg.Select(conn, b).
		Where(pg.And(pg.Eq(b.Genre, db.ScienceFict), pg.Gte(b.Year, 1960))).
		OrderBy(b.Year).
		With(b.Author).
		All(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, book := range scifi {
		fmt.Printf("science fiction: %s (%d) by %s\n", book.Title, book.Year, book.Author.Name)
	}

	authors, err := pg.Select(conn, a).OrderBy(a.Name).
		With(a.Books.OrderBy(pg.Desc(b.Year)).Limit(2).With(b.Shelves)).
		All(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, author := range authors {
		for _, book := range author.Books {
			fmt.Printf("%s: %s, on %d shelves\n", author.Name, book.Title, len(book.Shelves))
		}
	}

	type shelfRow struct {
		Author string
		Books  int64
		Rated  *float64
	}
	rows, err := pg.SelectAs[shelfRow](conn, pg.As(a.Name, "author"), pg.As(pg.CountOf(b.ID), "books"), pg.As(pg.Avg(b.Rating), "rated")).
		From(a).
		LeftJoin(b, pg.EqCol(b.AuthorID, a.ID)).
		GroupBy(a.Name).
		OrderBy(a.Name).
		All(ctx)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range rows {
		rated := "unrated"
		if r.Rated != nil {
			rated = fmt.Sprintf("%.1f", *r.Rated)
		}
		fmt.Printf("%s: %d books, %s\n", r.Author, r.Books, rated)
	}

	n, err := pg.Update(conn, b).Set(pg.Set(b.Rating, 5.0)).Where(pg.IsNull(b.Rating)).Exec(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("rated %d more books\n", n)
}
