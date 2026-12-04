package testdb

//go:generate go run github.com/swiftlylabs/weave/cmd/weave codegen

import (
	"database/sql"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

//weave:enum role
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

type Timestamps struct {
	CreatedAt time.Time `default:"now()"`
}

//weave:table teams
type Team struct {
	ID      int64  `db:"id,pk,identity"`
	Name    string `db:",unique"`
	Members []User `rel:"team_id"`
}

//weave:table users
//weave:check users_name_not_empty length(name) > 0
//weave:index users_lower_email unique lower(email)
type User struct {
	ID       int64  `db:"id,pk,identity"`
	Email    string `db:",unique"`
	Name     string `db:",index"`
	Role     Role   `default:"'member'"`
	TeamID   *int64 `references:"teams.id" onDelete:"set null"`
	Tags     []string
	Settings map[string]any
	Roles    *[]Role
	Note     string `db:"-"`
	Timestamps
	Posts   []Post   `rel:"author_id"`
	Team    *Team    `rel:"team_id"`
	Profile *Profile `rel:"user_id"`
	Badges  []Badge  `rel:"user_id"`
}

//weave:table profiles
type Profile struct {
	UserID int64 `db:",pk" references:"users.id" onDelete:"cascade"`
	Bio    string
}

//weave:table posts
//weave:index posts_published_idx author_id where published
type Post struct {
	ID        [16]byte `db:"id,pk" default:"gen_random_uuid()"`
	AuthorID  int64    `db:",index=posts_author_published_idx" references:"users.id" onDelete:"cascade"`
	Published bool     `db:",index=posts_author_published_idx"`
	Title     string
	Score     float64 `default:"0"`
	Body      sql.NullString
	Author    *User `rel:"author_id"`
	Tags      []Tag `rel:"post_tags(post_id,tag_id)"`
}

//weave:table tags
type Tag struct {
	ID    int32  `db:"id,pk,identity"`
	Label string `db:",unique"`
	Posts []Post `rel:"post_tags(tag_id,post_id)"`
}

//weave:table post_tags
type PostTag struct {
	PostID [16]byte `db:",pk" references:"posts.id" onDelete:"cascade"`
	TagID  int32    `db:",pk" references:"tags.id" onDelete:"cascade"`
}

//weave:table reviews
//weave:fk reviews_post_tag_fkey post_id,tag_id post_tags(post_id,tag_id) onDelete=cascade
type Review struct {
	ID     int64 `db:"id,pk,identity"`
	PostID [16]byte
	TagID  int32
	Stars  int16
}

//weave:table badges
type Badge struct {
	ID     int64       `db:"id,pk,identity"`
	UserID pgtype.Int8 `references:"users.id" onDelete:"cascade"`
	Label  string
	User   *User `rel:"user_id"`
}
