package apptest

import (
	"context"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"gorm.io/gorm"
)

// MigratedDB returns a fresh, isolated database with the recorded
// migrations of apps applied. It is the small fixture for store and
// repository tests: no application is built, no HTTP stack starts and no
// manage.go migrate has to run beforehand.
//
//	func TestNoteStore(t *testing.T) {
//		db := apptest.MigratedDB(t, notes.New())
//		store := notes.NewStore(db)
//		...
//	}
//
// NewDatabase selects SQLite by default or a disposable PostgreSQL database
// when integration testing is configured.
//
// Pass every app whose recorded history the schema needs, including the apps
// your migrations depend on, such as accounts.Descriptor() for a foreign key
// to users. Apps without Migrations are ignored. Use Migrate instead when
// the test needs the postgres.Database itself, for its URL or query budgets.
func MigratedDB(t testing.TB, apps ...cicadel.App) *gorm.DB {
	t.Helper()
	fixture := NewDatabase(t)
	Migrate(t, fixture.DB, apps...)
	return fixture.DB
}

// Migrate applies the recorded migrations of apps to db, exactly as
// manage.go migrate does: the same catalog, order, checksums and history
// tables. River's queue schema is applied too when an app declares Jobs. It
// fails the test on any error and when no app carries Migrations.
//
//	fixture := apptest.NewDatabase(t)
//	apptest.Migrate(t, fixture.DB, accounts.Descriptor(), notes.New())
//
// db is normally the DB of a postgres.Database. Database aliases are not
// consulted: every given app migrates into db.
func Migrate(t testing.TB, db *gorm.DB, apps ...cicadel.App) {
	t.Helper()
	if db == nil {
		t.Fatal("apptest: Migrate requires a database")
	}
	if db.Dialector.Name() != "postgres" && db.Dialector.Name() != "sqlite" {
		t.Fatal("apptest: migrations require PostgreSQL or SQLite")
	}
	var definitions []migrations.Definition
	usesJobs := false
	for _, app := range apps {
		usesJobs = usesJobs || app.Jobs != nil
		if app.Migrations != nil {
			definitions = append(definitions, migrations.Definition{Name: app.Name, Alias: app.DatabaseAlias, Source: app.Migrations})
		}
	}
	if len(definitions) == 0 {
		t.Fatal("apptest: no app with recorded Migrations was given")
	}
	catalog, err := migrations.Load(definitions...)
	if err != nil {
		t.Fatalf("apptest: load recorded migrations (pass every app the migrations depend on): %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("apptest: migration database: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if usesJobs {
		if err := jobs.Migrate(ctx, pool); err != nil {
			t.Fatalf("apptest: apply job queue schema: %v", err)
		}
	}
	if err := (migrations.Runner{DB: pool, Catalog: catalog}).Apply(ctx, migrations.ApplyOptions{}); err != nil {
		t.Fatalf("apptest: apply recorded migrations: %v", err)
	}
}
