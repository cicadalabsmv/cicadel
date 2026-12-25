package apptest_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type storeNote struct {
	ID    int64  `gorm:"primaryKey"`
	Title string `gorm:"type:varchar(120);not null"`
	Body  string `gorm:"type:text;not null;default:''"`
}

func (storeNote) TableName() string { return "store_notes" }

type storeTag struct {
	ID     int64 `gorm:"primaryKey"`
	NoteID int64
	Note   storeNote `gorm:"constraint:OnDelete:CASCADE"`
	Label  string
}

func (storeTag) TableName() string { return "store_tags" }

// noteStore is the kind of repository MigratedDB exists for.
type noteStore struct{ db *gorm.DB }

func (s noteStore) Create(ctx context.Context, title string) (storeNote, error) {
	note := storeNote{Title: title}
	return note, s.db.WithContext(ctx).Create(&note).Error
}

func (s noteStore) Titles(ctx context.Context) ([]string, error) {
	var titles []string
	return titles, s.db.WithContext(ctx).Model(&storeNote{}).Order("id").Pluck("title", &titles).Error
}

// recordedApps generates real recorded migrations for two apps, the second
// depending on the first through a foreign key.
func recordedApps(t *testing.T) (notes, tags cicadel.App) {
	t.Helper()
	root := t.TempDir()
	notesDir, tagsDir := filepath.Join(root, "notes"), filepath.Join(root, "tags")
	if _, err := migrations.Generate(migrations.Definition{Name: "notes", Directory: notesDir, Models: []any{storeNote{}}}, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	tagsDefinition := migrations.Definition{Name: "tags", Directory: tagsDir, Models: []any{storeTag{}}, References: []migrations.ReferenceSource{{App: "notes", Version: 1, Directory: notesDir}}}
	if _, err := migrations.Generate(tagsDefinition, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	notes = cicadel.App{Name: "notes", Migrations: os.DirFS(notesDir), Models: []cicadel.Model{cicadel.ModelOf[storeNote]("note", "store_notes")}}
	tags = cicadel.App{Name: "tags", DependsOn: []string{"notes"}, Migrations: os.DirFS(tagsDir), Models: []cicadel.Model{cicadel.ModelOf[storeTag]("tag", "store_tags")}}
	return notes, tags
}

func TestMigratedDBGivesStoreTestsTheRecordedSchema(t *testing.T) {
	t.Parallel()
	notes, tags := recordedApps(t)
	// Order does not matter, and apps without migrations are ignored.
	db := apptest.MigratedDB(t, tags, cicadel.App{Name: "plain"}, notes)

	store := noteStore{db}
	if _, err := store.Create(t.Context(), "first"); err != nil {
		t.Fatalf("store write on the migrated schema: %v", err)
	}
	note, err := store.Create(t.Context(), "second")
	if err != nil {
		t.Fatal(err)
	}
	titles, err := store.Titles(t.Context())
	if err != nil || strings.Join(titles, ",") != "first,second" {
		t.Fatalf("titles %v %v", titles, err)
	}
	// The dependent app's schema and its foreign key are there too.
	if err := db.Create(&storeTag{NoteID: note.ID, Label: "go"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&storeTag{NoteID: 9999, Label: "orphan"}).Error; err == nil {
		t.Fatal("foreign key from recorded migrations is missing")
	}
	// The schema came from recorded history, so migrate has nothing left to do.
	var applied int
	if err := db.Raw("SELECT count(*) FROM cicadel_migration_checksums").Scan(&applied).Error; err != nil || applied != 2 {
		t.Fatalf("recorded history rows = %d, %v", applied, err)
	}

	// Every call is its own database.
	other := apptest.MigratedDB(t, notes)
	titles, err = noteStore{other}.Titles(t.Context())
	if err != nil || len(titles) != 0 {
		t.Fatalf("second database shares rows: %v %v", titles, err)
	}
	if other.Migrator().HasTable("store_tags") {
		t.Fatal("second database has an app that was not requested")
	}
}

func TestMigrateAppliesToAnExistingFixtureAndMatchesManageMigrate(t *testing.T) {
	t.Parallel()
	notes, tags := recordedApps(t)
	fixture := apptest.NewDatabase(t)
	apptest.Migrate(t, fixture.DB, notes, tags)
	// Applying again is harmless: recorded history is already current.
	apptest.Migrate(t, fixture.DB, notes, tags)

	// manage.go migrate sees the same history as fully applied.
	s := apptest.Settings()
	s.DatabaseURL = fixture.URL
	app := apptest.New(t, s, []cicadel.App{notes, tags})
	var out strings.Builder
	manager := management.Manager{App: app, DB: fixture.DB, Output: &out}
	if err := manager.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "No migrations to apply.\n" {
		t.Fatalf("manage.go migrate after apptest.Migrate printed %q", out.String())
	}
	out.Reset()
	if err := manager.Run(t.Context(), []string{"showmigrations"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "notes 00001_initial.sql applied\ntags 00001_initial.sql applied\n" {
		t.Fatalf("showmigrations printed %q", out.String())
	}
}

// failureSpy records the first Fatal call so failure paths can be asserted.
type failureSpy struct {
	testing.TB
	message string
}

func (s *failureSpy) Helper() {}
func (s *failureSpy) Fatal(args ...any) {
	s.message = fmt.Sprint(args...)
	panic(s)
}
func (s *failureSpy) Fatalf(format string, args ...any) {
	s.message = fmt.Sprintf(format, args...)
	panic(s)
}

func expectFatal(t *testing.T, want string, fn func(tb testing.TB)) {
	t.Helper()
	spy := &failureSpy{TB: t}
	func() {
		defer func() {
			if recovered := recover(); recovered != nil && recovered != any(spy) {
				panic(recovered)
			}
		}()
		fn(spy)
	}()
	if !strings.Contains(spy.message, want) {
		t.Fatalf("fatal message %q does not contain %q", spy.message, want)
	}
}

func TestMigrateRejectsUnusableInput(t *testing.T) {
	t.Parallel()
	notes, tags := recordedApps(t)
	fixture := apptest.NewDatabase(t)
	expectFatal(t, "no app with recorded Migrations", func(tb testing.TB) { apptest.Migrate(tb, fixture.DB, cicadel.App{Name: "plain"}) })
	expectFatal(t, "requires a database", func(tb testing.TB) { apptest.Migrate(tb, nil, notes) })
	// A missing dependency is reported instead of leaving a partial schema.
	expectFatal(t, "pass every app the migrations depend on", func(tb testing.TB) { apptest.Migrate(tb, fixture.DB, tags) })
	if fixture.DB.Migrator().HasTable("store_tags") {
		t.Fatal("a failed Migrate changed the schema")
	}
}

func TestFromManagerStartsTheBuiltApplication(t *testing.T) {
	var events []string
	routes := []urls.Route{urls.Path("GET", "/", "home", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("home")) })}
	build := func() (management.Manager, func(), error) {
		// A Start hook makes the application refuse requests until Start.
		app, err := cicadel.New(apptest.Settings(), []cicadel.App{{Name: "project", Routes: routes, Start: func(context.Context) (cicadel.Cleanup, error) {
			events = append(events, "start")
			return func(context.Context) error { events = append(events, "stop"); return nil }, nil
		}}})
		return management.Manager{App: app}, func() { events = append(events, "close-project") }, err
	}

	t.Run("serves only after Start", func(t *testing.T) {
		manager, closeProject, err := build()
		if err != nil {
			t.Fatal(err)
		}
		// Before Start every route answers 503.
		apptest.NewClient(manager.App).Get(t, "/").Status(t, http.StatusServiceUnavailable).Contains(t, "Application is not running")
		app := apptest.FromManager(t, manager, closeProject)
		if app != manager.App {
			t.Fatal("FromManager returned a different application")
		}
		apptest.NewClient(app).Get(t, "/").Status(t, 200).Contains(t, "home")
	})
	// The subtest's cleanup closed the application, then the project.
	if got := strings.Join(events, ","); got != "start,stop,close-project" {
		t.Fatalf("lifecycle %q", got)
	}

	t.Run("closed application stops serving", func(t *testing.T) {
		events = nil
		manager, _, err := build()
		if err != nil {
			t.Fatal(err)
		}
		var app *cicadel.Application
		t.Run("scope", func(t *testing.T) { app = apptest.FromManager(t, manager) })
		apptest.NewClient(app).Get(t, "/").Status(t, http.StatusServiceUnavailable)
		if got := strings.Join(events, ","); got != "start,stop" {
			t.Fatalf("lifecycle %q", got)
		}
	})

	t.Run("failures are reported", func(t *testing.T) {
		expectFatal(t, "manager has no application", func(tb testing.TB) { apptest.FromManager(tb, management.Manager{}) })
	})
}
