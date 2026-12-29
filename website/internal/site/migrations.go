package site

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"gorm.io/gorm"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// MigrationsFS returns the sub-filesystem containing recorded SQL migrations.
func MigrationsFS() (fs.FS, error) {
	return fs.Sub(embeddedMigrations, "migrations")
}

// ApplyMigrations applies the recorded contrib/migrations schema to db.
func ApplyMigrations(ctx context.Context, db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("site: unwrap sql.DB: %w", err)
	}
	migFS, err := MigrationsFS()
	if err != nil {
		return fmt.Errorf("site: embedded migrations: %w", err)
	}
	def := migrations.Definition{
		Name:     "site",
		Source:   migFS,
		Provider: "sqlite",
	}
	catalog, err := migrations.Load(def)
	if err != nil {
		return fmt.Errorf("site: load recorded migrations: %w", err)
	}
	runner := migrations.Runner{
		DB:      sqlDB,
		Catalog: catalog,
	}
	if err := runner.Apply(ctx, migrations.ApplyOptions{}); err != nil {
		return fmt.Errorf("site: apply recorded migrations: %w", err)
	}
	return nil
}
