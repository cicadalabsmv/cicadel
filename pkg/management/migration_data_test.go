package management_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestMIG04ProjectDataCommand(t *testing.T) {
	dir := t.TempDir()
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{{Name: "dataapp", MigrationDirectory: dir, Migrations: os.DirFS(dir)}})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	m := management.Manager{App: app, Output: &output}
	ctx := context.Background()
	if err := m.Run(ctx, []string{"makemigrations", "dataapp", "--empty", "--name", "start"}); err != nil {
		t.Fatal(err)
	}
	up := filepath.Join(t.TempDir(), "up.sql")
	down := filepath.Join(t.TempDir(), "down.sql")
	if err := os.WriteFile(up, []byte("SELECT 2;"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(down, []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(ctx, []string{"makemigrations", "dataapp", "--name", "data", "--data-up-file", up, "--data-down-file", down, "--nontransactional-data"}); err != nil {
		t.Fatal(err)
	}
	history, err := migrations.ReadHistory(migrations.Definition{Name: "dataapp", Directory: dir})
	if err != nil || len(history) != 2 || !history[1].NonTransactional {
		t.Fatal(history, err)
	}
	if err := m.Run(ctx, []string{"makemigrations", "dataapp", "--data-up-file", up}); err == nil || !strings.Contains(err.Error(), "requires --data-down-file or --irreversible") {
		t.Fatal(err)
	}
	if err := m.Run(ctx, []string{"makemigrations", "dataapp", "--name", "oneway", "--data-up-file", up, "--irreversible"}); err != nil {
		t.Fatal(err)
	}
	history, err = migrations.ReadHistory(migrations.Definition{Name: "dataapp", Directory: dir})
	if err != nil || !history[2].Irreversible {
		t.Fatal(history, err)
	}
}
