// Package gormquery prepares isolated, single-use GORM query chains.
package gormquery

import (
	"context"

	"gorm.io/gorm"
)

// New preserves db's scopes and connection. Initialized clones the statement
// now, so setting its context is private and the next chain method doesn't
// clone it again as it would after WithContext. Do not share the result.
func New(ctx context.Context, db *gorm.DB) *gorm.DB {
	q := db.Session(&gorm.Session{Initialized: true})
	q.Statement.Context = ctx
	return q
}
