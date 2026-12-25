package management

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type bookmarkModel struct {
	ID    uint   `gorm:"primaryKey"`
	Title string `gorm:"not null"`
}

func (bookmarkModel) TableName() string { return "bookmarks_bookmark" }

func TestMakeMigrationsFlexibleArgs(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "positional only", args: []string{"makemigrations", "bookmarks", "--dry-run"}},
		{name: "positional then name", args: []string{"makemigrations", "bookmarks", "--name", "initial", "--dry-run"}},
		{name: "name before positional", args: []string{"makemigrations", "--name", "initial", "bookmarks", "--dry-run"}},
		{name: "app flag space", args: []string{"makemigrations", "--app", "bookmarks", "--name", "initial", "--dry-run"}},
		{name: "app flag equals", args: []string{"makemigrations", "--app=bookmarks", "--name=initial", "--dry-run"}},
		{name: "dry-run before app", args: []string{"makemigrations", "--dry-run", "--name=initial", "bookmarks"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := settings.Defaults()
			s.Debug = true
			app, err := cicadel.New(s, []cicadel.App{{
				Name:               "bookmarks",
				MigrationDirectory: filepath.Join(t.TempDir(), "migrations"),
				Models:             []cicadel.Model{cicadel.ModelOf[bookmarkModel]("bookmark", "bookmarks_bookmark")},
			}})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			m := Manager{App: app, Output: &out}
			if err := m.Run(t.Context(), tc.args); err != nil {
				t.Fatalf("args %v failed: %v", tc.args, err)
			}
			if !strings.Contains(out.String(), "bookmarks_bookmark") {
				t.Fatalf("expected dry-run SQL for bookmarks_bookmark, got: %s", out.String())
			}
		})
	}

	t.Run("empty flag before app", func(t *testing.T) {
		s := settings.Defaults()
		s.Debug = true
		app, err := cicadel.New(s, []cicadel.App{{
			Name:               "bookmarks",
			MigrationDirectory: filepath.Join(t.TempDir(), "migrations"),
		}})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		m := Manager{App: app, Output: &out}
		if err := m.Run(t.Context(), []string{"makemigrations", "--empty", "--app", "bookmarks", "--name", "start", "--dry-run"}); err != nil {
			t.Fatalf("expected --empty --app to succeed: %v", err)
		}
	})

	t.Run("invalid usage and unknown app include hint", func(t *testing.T) {
		s := settings.Defaults()
		s.Debug = true
		app, err := cicadel.New(s, []cicadel.App{{
			Name:               "bookmarks",
			MigrationDirectory: filepath.Join(t.TempDir(), "migrations"),
			Models:             []cicadel.Model{cicadel.ModelOf[bookmarkModel]("bookmark", "bookmarks_bookmark")},
		}})
		if err != nil {
			t.Fatal(err)
		}
		m := Manager{App: app}

		if err := m.Run(t.Context(), []string{"makemigrations", "--app", "bookmarks", "bookmarks"}); err == nil || !strings.Contains(err.Error(), "usage: manage.go makemigrations") {
			t.Fatalf("expected usage hint for conflicting app args, got: %v", err)
		}
		if err := m.Run(t.Context(), []string{"makemigrations", "--app", "unknown"}); err == nil || !strings.Contains(err.Error(), "unregistered model app") || !strings.Contains(err.Error(), "usage: manage.go makemigrations") {
			t.Fatalf("expected unknown app error with usage hint, got: %v", err)
		}
	})
}

func TestRunserverAddrAndHelp(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("help documents addr and local dev env vars", func(t *testing.T) {
		var out bytes.Buffer
		m := Manager{App: app, Output: &out}
		if err := m.Run(t.Context(), []string{"runserver", "--help"}); err != nil {
			t.Fatal(err)
		}
		helpText := out.String()
		for _, want := range []string{"--addr", "HOST:PORT", "CICADEL_ADDR", "CICADEL_DEBUG=true", "DATABASE_URL"} {
			if !strings.Contains(helpText, want) {
				t.Fatalf("runserver --help missing %q:\n%s", want, helpText)
			}
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		m := Manager{App: app}
		for _, args := range [][]string{
			{"runserver", "not-a-host-port"},
			{"runserver", "--addr", "not-a-host-port"},
			{"runserver", "--addr", "127.0.0.1:8101", "127.0.0.1:8102"},
			{"runserver", "127.0.0.1:8101", "extra"},
		} {
			err := m.Run(t.Context(), args)
			if err == nil {
				t.Fatalf("expected error for %v", args)
			}
			var ue UsageError
			if !errors.As(err, &ue) {
				t.Fatalf("expected UsageError for %v, got %T: %v", args, err, err)
			}
		}
	})

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "flag space", args: []string{"runserver", "--addr", "127.0.0.1:0"}},
		{name: "flag equals", args: []string{"runserver", "--addr=127.0.0.1:0"}},
		{name: "positional", args: []string{"runserver", "127.0.0.1:0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, err := cicadel.New(s, nil)
			if err != nil {
				t.Fatal(err)
			}
			origAddr := app.Settings.Address
			m := Manager{App: app}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if err := m.Run(ctx, tc.args); err != nil {
				t.Fatalf("runserver %v failed: %v", tc.args, err)
			}
			if app.Settings.Address != origAddr {
				t.Fatalf("runserver mutated Settings.Address from %q to %q", origAddr, app.Settings.Address)
			}
		})
	}
}
