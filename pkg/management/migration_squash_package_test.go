package management_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func TestSquashedAccountsPackageFreshAndUpgrade(t *testing.T) {
	original := accounts.Descriptor()
	dir := t.TempDir()
	entries, err := fs.ReadDir(original.Migrations, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := fs.ReadFile(original.Migrations, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := migrations.Squash([]migrations.Definition{{Name: "accounts", Directory: dir}}, "accounts", 4, "package_history"); err != nil {
		t.Fatal(err)
	}
	squashed := original
	squashed.Migrations = os.DirFS(dir)
	for _, prefix := range []int64{0, 2, 4} {
		db := postgres.New(t).DB
		oldApp, err := cicadel.New(apptest.Settings(), []cicadel.App{original})
		if err != nil {
			t.Fatal(err)
		}
		if prefix > 0 {
			old := management.Manager{App: oldApp, DB: db}
			if err := old.Run(t.Context(), []string{"migrate", "accounts", fmt.Sprint(prefix)}); err != nil {
				t.Fatal(prefix, err)
			}
		}
		newApp, err := cicadel.New(apptest.Settings(), []cicadel.App{squashed})
		if err != nil {
			t.Fatal(err)
		}
		newManager := management.Manager{App: newApp, DB: db}
		if err := newManager.Run(t.Context(), []string{"migrate"}); err != nil {
			t.Fatal(prefix, err)
		}
		if err := newManager.Run(t.Context(), []string{"migrate", "verify"}); err != nil {
			t.Fatal(prefix, err)
		}
	}
}
