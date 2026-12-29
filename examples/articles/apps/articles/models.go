package articles

import "time"

type User struct {
	ID           int64     `gorm:"primaryKey"`
	Username     string    `gorm:"not null;uniqueIndex:article_users_username_key"`
	PasswordHash string    `gorm:"not null"`
	CreatedAt    time.Time `gorm:"not null;default:CURRENT_TIMESTAMP"`
}

func (User) TableName() string { return "article_users" }

type Article struct {
	ID        int64     `gorm:"primaryKey"`
	Title     string    `gorm:"not null"`
	Body      string    `gorm:"not null"`
	AuthorID  int64     `gorm:"not null;index:articles_author_idx"`
	Author    User      `gorm:"foreignKey:AuthorID;references:ID"`
	CreatedAt time.Time `gorm:"not null;default:CURRENT_TIMESTAMP"`
}

func (Article) TableName() string { return "articles" }

type Session struct {
	Token  string    `gorm:"primaryKey"`
	Data   []byte    `gorm:"not null"`
	Expiry time.Time `gorm:"not null;index:sessions_expiry_idx"`
}

func (Session) TableName() string { return "sessions" }
