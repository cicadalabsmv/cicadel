package management_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func dxApp(t *testing.T, apps ...cicadel.App) *cicadel.Application {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, apps)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// CIC-006: an app command registered as "seedqueen" on app "queen" runs as
// queen:seedqueen; the bare name must point there.
func TestUnknownCommandSuggestsNamespacedAppCommand(t *testing.T) {
	ran := ""
	command := func(name string) cicadel.Command {
		return func(context.Context, []string) error { ran = name; return nil }
	}
	app := dxApp(t,
		cicadel.App{Name: "queen", Commands: map[string]cicadel.Command{"seedqueen": command("queen:seedqueen"), "sync": command("queen:sync")}},
		cicadel.App{Name: "hive", Commands: map[string]cicadel.Command{"sync": command("hive:sync")}, BuildCommands: map[string]cicadel.Command{"export": command("hive:export")}},
	)
	var out bytes.Buffer
	m := management.Manager{App: app, Output: &out, Commands: map[string]management.Command{"seed": command("seed")}}
	for _, test := range []struct{ name, input, want string }{
		{"single namespaced match", "seedqueen", `unknown management command "seedqueen" (did you mean "queen:seedqueen"?)`},
		{"build command match", "export", `unknown management command "export" (did you mean "hive:export"?)`},
		{"multiple namespaced matches", "sync", `unknown management command "sync" (did you mean one of "hive:sync", "queen:sync"?)`},
		{"typo of a builtin", "migrat", `unknown management command "migrat" (did you mean "migrate"?)`},
		{"typo of an app command", "seedquen", `unknown management command "seedquen" (did you mean "queen:seedqueen"?)`},
		{"typo of a namespaced name", "queen:seedquen", `unknown management command "queen:seedquen" (did you mean "queen:seedqueen"?)`},
		{"no match", "frobnicate", `unknown management command "frobnicate"; run "manage.go help" to list commands`},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := m.Run(t.Context(), []string{test.input})
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v; want %s", err, test.want)
			}
			if management.ExitCode(err) != 2 {
				t.Fatalf("exit code %d; want 2", management.ExitCode(err))
			}
			// help NAME gives the same hint.
			if err := m.Run(t.Context(), []string{"help", test.input}); err == nil || err.Error() != test.want {
				t.Fatalf("help error = %v; want %s", err, test.want)
			}
		})
	}
	if ran != "" {
		t.Fatalf("a suggestion ran %s", ran)
	}
	// The suggested and project names still run.
	for _, name := range []string{"queen:seedqueen", "seed"} {
		if err := m.Run(t.Context(), []string{name}); err != nil || ran != name {
			t.Fatalf("%s: ran %q, %v", name, ran, err)
		}
	}
}

func databaseApp(t *testing.T, failing bool) *cicadel.Application {
	t.Helper()
	checks := map[string]cicadel.Check{"wiring": func(context.Context) error {
		if failing {
			return errors.New("mail sender is not configured")
		}
		return nil
	}}
	return dxApp(t, cicadel.App{Name: "shop", Checks: checks, Manifest: &cicadel.Manifest{Module: "example.com/shop", Version: "v1.0.0", API: cicadel.AppAPIVersion, Providers: []string{"postgres"}}})
}

// CIC-003: --skip-db runs every non-database check without PostgreSQL.
func TestCheckSkipDBRunsConfigurationChecksOffline(t *testing.T) {
	for _, args := range [][]string{{"check", "--skip-db"}, {"check", "-skip-db"}, {"check", "--deploy=false", "--skip-db=true"}} {
		if !management.IsOfflineCommand(args) {
			t.Fatalf("%v must not open PostgreSQL", args)
		}
	}
	for _, args := range [][]string{{"check"}, {"check", "--deploy"}, {"check", "--skip-db=false"}, {"check", "--", "--skip-db"}} {
		if management.IsOfflineCommand(args) {
			t.Fatalf("%v needs PostgreSQL", args)
		}
	}
	if !management.IsCheckCommand([]string{"check", "--json"}) || management.IsCheckCommand([]string{"migrate"}) || management.IsCheckCommand(nil) {
		t.Fatal("IsCheckCommand")
	}

	var out bytes.Buffer
	passing := management.Manager{App: databaseApp(t, false), Output: &out}
	// Without a database the provider check fails...
	if err := passing.Run(t.Context(), []string{"check"}); err == nil || !strings.Contains(out.String(), "error database:provider") {
		t.Fatalf("check without database: %v %s", err, out.String())
	}
	// ...and --skip-db leaves it out.
	out.Reset()
	if err := passing.Run(t.Context(), []string{"check", "--skip-db"}); err != nil {
		t.Fatalf("check --skip-db: %v %s", err, out.String())
	}
	if out.String() != "System checks passed (database checks skipped).\n" {
		t.Fatalf("output %q", out.String())
	}

	// Non-database findings are still reported and still fail the command.
	out.Reset()
	failing := management.Manager{App: databaseApp(t, true), Output: &out}
	err := failing.Run(t.Context(), []string{"check", "--skip-db"})
	if err == nil || management.ExitCode(err) != 1 {
		t.Fatalf("failing check: %v", err)
	}
	if got := out.String(); got != "error shop:wiring: mail sender is not configured\n" {
		t.Fatalf("output %q", got)
	}
	out.Reset()
	if err := failing.Run(t.Context(), []string{"check", "--skip-db", "--json"}); err == nil {
		t.Fatal("failing JSON check passed")
	}
	var messages []cicadel.CheckMessage
	if err := json.Unmarshal(out.Bytes(), &messages); err != nil || len(messages) != 1 || messages[0].ID != "shop:wiring" {
		t.Fatalf("JSON %s %v", out.String(), err)
	}
	// --skip-db also ignores a recorded connection failure.
	out.Reset()
	passing.DatabaseErr = errors.New("database connection failed")
	if err := passing.Run(t.Context(), []string{"check", "--skip-db"}); err != nil || strings.Contains(out.String(), "database") && !strings.Contains(out.String(), "skipped") {
		t.Fatalf("check --skip-db with DatabaseErr: %v %s", err, out.String())
	}
}

// CIC-003: an unreachable database is one finding among the others, not an
// abort that hides them.
func TestCheckReportsUnreachableDatabaseBesideOtherChecks(t *testing.T) {
	connection := errors.New(`database alias "default": database connection failed`)
	var out bytes.Buffer
	m := management.Manager{App: databaseApp(t, true), Output: &out, DatabaseErr: connection}
	err := m.Run(t.Context(), []string{"check"})
	if err == nil || management.ExitCode(err) != 1 {
		t.Fatalf("check passed with an unreachable database: %v", err)
	}
	want := "error shop:wiring: mail sender is not configured\n" +
		"error database:connection: database alias \"default\": database connection failed\n" +
		"  Create the database and check DATABASE_URL, or run check --skip-db for configuration checks only.\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}

	out.Reset()
	if err := m.Run(t.Context(), []string{"check", "--json"}); err == nil {
		t.Fatal("JSON check passed with an unreachable database")
	}
	var messages []cicadel.CheckMessage
	if err := json.Unmarshal(out.Bytes(), &messages); err != nil || len(messages) != 2 || messages[0].ID != "shop:wiring" || messages[1].ID != "database:connection" || messages[1].Severity != cicadel.Error {
		t.Fatalf("JSON %s %v", out.String(), err)
	}

	// With only the database failing, the other checks are shown as clean.
	out.Reset()
	healthy := management.Manager{App: databaseApp(t, false), Output: &out, DatabaseErr: connection}
	if err := healthy.Run(t.Context(), []string{"check"}); err == nil || !strings.HasPrefix(out.String(), "error database:connection:") || strings.Contains(out.String(), "passed") {
		t.Fatalf("database-only failure: %v %s", err, out.String())
	}

	// Commands that need the database fail with the recorded error; offline
	// commands still work.
	for _, args := range [][]string{{"migrate"}, {"runserver"}, {"showmigrations"}, {"loaddata", "seed"}} {
		if err := m.Run(t.Context(), args); !errors.Is(err, connection) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	out.Reset()
	if err := m.Run(t.Context(), []string{"apps"}); err != nil || !strings.Contains(out.String(), "shop example.com/shop") {
		t.Fatalf("apps: %v %s", err, out.String())
	}
}

type dxAuthor struct {
	ID   int64  `gorm:"primaryKey"`
	Name string `gorm:"type:text;not null"`
}

func (dxAuthor) TableName() string { return "dx_authors" }

type dxAuthorV2 struct {
	ID    int64  `gorm:"primaryKey"`
	Name  string `gorm:"type:text;not null"`
	Email string `gorm:"type:varchar(255)"`
}

func (dxAuthorV2) TableName() string { return "dx_authors" }

type dxBook struct {
	ID    int64 `gorm:"primaryKey"`
	Title string
}

func (dxBook) TableName() string { return "dx_books" }

// CIC-004: migrate reports what it applied.
func TestMigratePrintsAppliedMigrationsAndSummary(t *testing.T) {
	fixture := postgres.New(t)
	root := t.TempDir()
	library := migrations.Definition{Name: "library", Directory: filepath.Join(root, "library"), Models: []any{dxAuthor{}}}
	if _, err := migrations.Generate(library, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	library.Models = []any{dxAuthorV2{}}
	if _, err := migrations.Generate(library, migrations.Options{Name: "email"}); err != nil {
		t.Fatal(err)
	}
	shelf := migrations.Definition{Name: "shelf", Directory: filepath.Join(root, "shelf"), Models: []any{dxBook{}}}
	if _, err := migrations.Generate(shelf, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = fixture.URL
	app, err := cicadel.New(s, []cicadel.App{
		{Name: "library", Migrations: os.DirFS(library.Directory)},
		{Name: "shelf", Migrations: os.DirFS(shelf.Directory)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := management.Manager{App: app, DB: fixture.DB, Output: &out}
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := m.Run(t.Context(), args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}

	// One app first, quietly: nothing is printed but the work is done.
	if got := run("migrate", "shelf", "--quiet"); got != "" {
		t.Fatalf("--quiet printed %q", got)
	}
	if !fixture.DB.Migrator().HasTable("dx_books") {
		t.Fatal("--quiet did not migrate")
	}
	if fixture.DB.Migrator().HasTable("dx_authors") {
		t.Fatal("app-scoped migrate applied another app")
	}
	// The remaining migrations are listed one per line with app and file.
	want := "Applied library 00001_initial.sql\nApplied library 00002_email.sql\nApplied 2 migrations.\n"
	if got := run("migrate"); got != want {
		t.Fatalf("migrate output:\n%s\nwant:\n%s", got, want)
	}
	if !fixture.DB.Migrator().HasColumn(&dxAuthorV2{}, "email") {
		t.Fatal("migrations were not applied")
	}
	// An up-to-date database says so.
	for _, args := range [][]string{{"migrate"}, {"migrate", "apply"}, {"migrate", "library"}} {
		if got := run(args...); got != "No migrations to apply.\n" {
			t.Fatalf("%v on a current database printed %q", args, got)
		}
	}
	if got := run("migrate", "-q"); got != "" {
		t.Fatalf("-q printed %q", got)
	}
	// Reversing reports the direction; singular count.
	if got := run("migrate", "library", "1", "--allow-data-loss"); got != "Rolled back library 00002_email.sql\nRolled back 1 migration.\n" {
		t.Fatalf("rollback output %q", got)
	}
	if got := run("migrate", "library"); got != "Applied library 00002_email.sql\nApplied 1 migration.\n" {
		t.Fatalf("reapply output %q", got)
	}
	// Other actions keep their output and reject --quiet.
	if got := run("migrate", "plan"); got != "" {
		t.Fatalf("plan on a current database printed %q", got)
	}
	if got := run("showmigrations", "shelf"); got != "shelf 00001_initial.sql applied\n" {
		t.Fatalf("showmigrations printed %q", got)
	}
	for _, args := range [][]string{{"migrate", "plan", "--quiet"}, {"migrate", "verify", "-q"}, {"showmigrations", "--quiet"}} {
		if err := m.Run(t.Context(), args); management.ExitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

// CIC-007: loaddata --if-empty is idempotent seeding.
func TestLoadDataIfEmptySeedsOnce(t *testing.T) {
	seed := `[{"model": "library.author", "pk": 1, "fields": {"name": "Ada", "created_at": "2026-01-01T00:00:00Z"}},
	          {"model": "library.author", "pk": 2, "fields": {"name": "Grace", "created_at": "2026-01-01T00:00:00Z"}}]`
	more := `[{"model": "library.author", "pk": 3, "fields": {"name": "Edsger", "created_at": "2026-01-01T00:00:00Z"}}]`
	books := `[{"model": "shelf.book", "pk": 1, "fields": {"author_id": 1, "title": "Engines"}}]`
	mixed := `[{"model": "shelf.book", "pk": 2, "fields": {"author_id": 2, "title": "Compilers"}},
	           {"model": "library.author", "pk": 9, "fields": {"name": "Nobody", "created_at": "2026-01-01T00:00:00Z"}}]`
	m, db, out := fixtureManager(t, fstest.MapFS{
		"seed.json": {Data: []byte(seed)}, "more.json": {Data: []byte(more)},
		"books.json": {Data: []byte(books)}, "mixed.json": {Data: []byte(mixed)},
	})
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := m.Run(t.Context(), append([]string{"loaddata"}, args...)); err != nil {
			t.Fatalf("loaddata %v: %v", args, err)
		}
		return out.String()
	}

	// Two fixtures for the same empty table load together.
	if got := run("--if-empty", "seed", "more"); got != "Installed 3 object(s) from 2 fixture(s)\n" {
		t.Fatalf("first seed printed %q", got)
	}
	if count(t, db, "authors") != 3 {
		t.Fatal("seed rows missing")
	}
	// The application edits a seeded row and deletes another.
	if err := db.Exec("UPDATE authors SET name = 'Ada Lovelace' WHERE id = 1").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM authors WHERE id = 3").Error; err != nil {
		t.Fatal(err)
	}
	// Seeding again changes nothing: no overwrite, no resurrection.
	want := "Skipped library/seed.json: authors already has rows\nSkipped library/more.json: authors already has rows\nInstalled 0 object(s) from 0 fixture(s)\n"
	for range 2 {
		if got := run("seed", "more", "--if-empty"); got != want {
			t.Fatalf("repeat seed printed:\n%s\nwant:\n%s", got, want)
		}
	}
	var name string
	if err := db.Raw("SELECT name FROM authors WHERE id = 1").Scan(&name).Error; err != nil || name != "Ada Lovelace" {
		t.Fatalf("seed overwrote an edited row: %q %v", name, err)
	}
	if count(t, db, "authors") != 2 {
		t.Fatal("seed restored a deleted row")
	}
	// Each fixture is decided on its own tables: books is still empty.
	if got := run("--if-empty", "seed", "books"); got != "Skipped library/seed.json: authors already has rows\nInstalled 1 object(s) from 1 fixture(s)\n" {
		t.Fatalf("partial seed printed %q", got)
	}
	// A fixture is skipped as a whole when any of its tables has rows.
	if got := run("--if-empty", "mixed"); got != "Skipped library/mixed.json: books already has rows\nInstalled 0 object(s) from 0 fixture(s)\n" {
		t.Fatalf("mixed seed printed %q", got)
	}
	if count(t, db, "books") != 1 || count(t, db, "authors") != 2 {
		t.Fatal("a skipped fixture wrote rows")
	}
	// Without the flag loaddata keeps upserting by primary key.
	if got := run("seed"); got != "Installed 2 object(s) from 1 fixture(s)\n" {
		t.Fatalf("plain loaddata printed %q", got)
	}
	if err := db.Raw("SELECT name FROM authors WHERE id = 1").Scan(&name).Error; err != nil || name != "Ada" {
		t.Fatalf("plain loaddata did not upsert: %q %v", name, err)
	}
	// Usage errors.
	for _, args := range [][]string{{"loaddata"}, {"loaddata", "--if-empty"}, {"loaddata", "--unknown", "seed"}} {
		if err := m.Run(t.Context(), args); management.ExitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
