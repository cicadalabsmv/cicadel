package articles

import "time"

type User struct {
	ID           int64
	Username     string
	PasswordHash string
	CreatedAt    time.Time
}

func (User) TableName() string { return "article_users" }

type Article struct {
	ID          int64
	Title, Body string
	AuthorID    int64
	Author      User
	CreatedAt   time.Time
}

func (Article) TableName() string { return "articles" }
