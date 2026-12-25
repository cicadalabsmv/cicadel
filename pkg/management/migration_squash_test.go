package management_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestProjectSquashCommand(t *testing.T) {
	if !management.IsOfflineCommand([]string{"squashmigrations", "squashtest", "2"}) {
		t.Fatal("squashmigrations must dispatch before database connection")
	}
	if management.IsOfflineCommand([]string{"squashmigrations", "squashtest", "2", "--retire"}) {
		t.Fatal("retirement needs database")
	}
	dir := t.TempDir()
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{{Name: "squashtest", MigrationDirectory: dir, Migrations: os.DirFS(dir)}})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	m := management.Manager{App: app, Output: &output}
	ctx := context.Background()
	for _, name := range []string{"initial", "second"} {
		if err := m.Run(ctx, []string{"makemigrations", "squashtest", "--empty", "--name", name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Run(ctx, []string{"squashmigrations", "squashtest", "second", "--name", "combined"}); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := m.Run(ctx, []string{"sqlmigrate", "squashtest", "second", "--replacement"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "-- replacement squashtest:2 members=2") {
		t.Fatal(output.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "00002_combined.squash.json")); err != nil {
		t.Fatal(err)
	}
	c, err := migrations.Load(migrations.Definition{Name: "squashtest", Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 1 || steps[0].Replacement == nil {
		t.Fatal(steps, err)
	}
	m.DB = postgres.New(t).DB
	output.Reset()
	if err := m.Run(ctx, []string{"migrate", "plan"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "replacement=") || !strings.Contains(output.String(), "members=2") {
		t.Fatal(output.String())
	}
	output.Reset()
	if err := m.Run(ctx, []string{"showmigrations"}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(output.String(), "replacement=squashtest:2") != 2 {
		t.Fatal(output.String())
	}
	if err := m.Run(ctx, []string{"squashmigrations", "squashtest", "second"}); err == nil || !strings.Contains(err.Error(), "replacement already exists") {
		t.Fatal(err)
	}
	if err := m.Run(ctx, []string{"squashmigrations", "squashtest", "2", "--retire"}); err == nil || !strings.Contains(err.Error(), "has not crossed") {
		t.Fatal(err)
	}
	if err := m.Run(ctx, []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(ctx, []string{"squashmigrations", "squashtest", "2", "--retire"}); err != nil {
		t.Fatal(err)
	}
	if _, err := migrations.Load(migrations.Definition{Name: "squashtest", Directory: dir}); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(ctx, []string{"migrate", "verify"}); err != nil {
		t.Fatal(err)
	}
}
