package articles

import (
	"embed"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"gorm.io/gorm"
	"io/fs"
)

//go:embed all:migrations
var assets embed.FS

type Views struct {
	DB       *gorm.DB
	Sessions *security.Sessions
}

func New(db *gorm.DB, sessions *security.Sessions) (cicadel.App, error) {
	v := &Views{db, sessions}
	migrationFS, e := fs.Sub(assets, "migrations")
	if e != nil {
		return cicadel.App{}, e
	}
	return cicadel.App{Name: "articles", Routes: v.URLs(), Migrations: migrationFS}, nil
}
