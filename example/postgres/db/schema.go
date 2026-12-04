package db

//go:generate go run github.com/swiftlylabs/weave/cmd/weave codegen

import "time"

//weave:enum genre
type Genre string

const (
	Fantasy     Genre = "fantasy"
	ScienceFict Genre = "science fiction"
)

//weave:table authors
type Author struct {
	ID        int64     `db:"id,pk,identity"`
	Name      string    `db:",unique"`
	CreatedAt time.Time `default:"now()"`
	Books     []Book    `rel:"author_id"`
}

//weave:table books
type Book struct {
	ID       int64  `db:"id,pk,identity"`
	AuthorID int64  `db:",index" references:"authors.id" onDelete:"cascade"`
	Title    string `db:",unique"`
	Year     int32
	Genre    Genre
	Rating   *float64
	Author   *Author `rel:"author_id"`
	Shelves  []Shelf `rel:"shelf_books(book_id,shelf_id)"`
}

//weave:table shelves
type Shelf struct {
	ID    int64  `db:"id,pk,identity"`
	Label string `db:",unique"`
	Books []Book `rel:"shelf_books(shelf_id,book_id)"`
}

//weave:table shelf_books
type ShelfBook struct {
	ShelfID int64 `db:",pk" references:"shelves.id" onDelete:"cascade"`
	BookID  int64 `db:",pk" references:"books.id" onDelete:"cascade"`
}
