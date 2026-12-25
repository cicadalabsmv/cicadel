package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"io/fs"
	"regexp"
)

var legacyAppName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Legacy test fixture: reproduce pre-checksum databases for compatibility tests.
// Migrator owns an app's migration history. All apps share a PostgreSQL advisory
// lock, so independently constructed providers serialize database changes.
func legacyMigrator(db *sql.DB, app string, source fs.FS) (*goose.Provider, error) {
	if !legacyAppName.MatchString(app) {
		return nil, fmt.Errorf("invalid migration app name")
	}
	locker, e := lock.NewPostgresSessionLocker()
	if e != nil {
		return nil, e
	}
	return goose.NewProvider(goose.DialectPostgres, db, source, goose.WithTableName("cicadel_"+app+"_versions"), goose.WithSessionLocker(locker), goose.WithDisableGlobalRegistry(true))
}
func legacyMigrate(ctx context.Context, db *sql.DB, app string, source fs.FS) error {
	p, e := legacyMigrator(db, app, source)
	if e != nil {
		return e
	}
	_, e = p.Up(ctx)
	return e
}
