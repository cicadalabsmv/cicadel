package redirects

import (
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// TestRedirectMigrationMatchesModel is the redirects app's makemigrations --check:
// the recorded history in migrations/ must match the Redirect model.
func TestRedirectMigrationMatchesModel(t *testing.T) {
	d := Descriptor()
	d.MigrationDirectory = "migrations"
	d.Models = []cicadel.Model{cicadel.ModelOf[Redirect]("redirect", "redirects_redirects")}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{d})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: app}).Run(t.Context(), []string{"makemigrations", "redirects", "--check"}); err != nil {
		t.Fatal(err)
	}
}
