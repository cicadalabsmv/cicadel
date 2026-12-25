package management_test

import (
	recorded "github.com/cicadalabsmv/cicadel/contrib/migrations"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/pressly/goose/v3"
)

func TestRecordedAccountsAdoption(t *testing.T) {
	fixture := postgres.New(t)
	pool, err := fixture.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	descriptor := accounts.Descriptor()
	// Reproduce the old executor only as a compatibility fixture. The application
	// must adopt its original SQL and rows without executing that SQL again.
	old, err := goose.NewProvider(goose.DialectPostgres, pool, descriptor.Migrations, goose.WithTableName("cicadel_accounts_versions"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec("INSERT INTO accounts_users(username,password_hash) VALUES('preserved','existing hash')"); err != nil {
		t.Fatal(err)
	}
	pending := recorded.Definition{Name: "new_core_app", Directory: t.TempDir()}
	pendingState := recorded.State{Tables: []recorded.Table{{Name: "new_core_table", Columns: []recorded.Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}}}}}
	if _, err := recorded.Record(pending, pendingState, recorded.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{descriptor, {Name: pending.Name, Migrations: os.DirFS(pending.Directory)}})
	if err != nil {
		t.Fatal(err)
	}
	manager := management.Manager{App: app, DB: fixture.DB}
	if err = manager.Run(t.Context(), []string{"migrate"}); err == nil || !strings.Contains(err.Error(), "adoption") {
		t.Fatalf("old history applied without adoption: %v", err)
	}
	for _, args := range [][]string{{"migrate", "adopt"}, {"migrate"}, {"migrate", "verify"}} {
		if err = manager.Run(t.Context(), args); err != nil {
			t.Fatal(args, err)
		}
	}
	var present bool
	if err = pool.QueryRow("SELECT to_regclass('new_core_table') IS NOT NULL").Scan(&present); err != nil || !present {
		t.Fatal(present, err)
	}
	var count int
	if err = pool.QueryRow("SELECT count(*) FROM accounts_users WHERE username='preserved' AND password_hash='existing hash'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	// Every recorded accounts migration, including the authorization catalog
	// and API tokens, is adopted or applied and verified without replacing
	// preserved rows.
	recordedSQL, err := fs.Glob(descriptor.Migrations, "*.sql")
	if err != nil || len(recordedSQL) < 8 {
		t.Fatal(recordedSQL, err)
	}
	if err = pool.QueryRow("SELECT count(*) FROM cicadel_migration_checksums WHERE app='accounts'").Scan(&count); err != nil || count != len(recordedSQL) {
		t.Fatal(count, len(recordedSQL), err)
	}
	if _, err = pool.Exec("ALTER TABLE accounts_users DROP CONSTRAINT accounts_users_username_key"); err != nil {
		t.Fatal(err)
	}
	if err = manager.Run(t.Context(), []string{"migrate", "verify"}); err == nil || !strings.Contains(err.Error(), "schema drift") {
		t.Fatalf("unique constraint drift was not rejected: %v", err)
	}
}
