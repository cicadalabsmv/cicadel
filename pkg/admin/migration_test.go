package admin

import (
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// TestLogMigrationMatchesModel is the admin app's makemigrations --check: the
// recorded history in migrations/ must match the logRow model.
func TestLogMigrationMatchesModel(t *testing.T) {
	d := Descriptor()
	d.MigrationDirectory = "migrations"
	d.Models = []cicadel.Model{cicadel.ModelOf[logRow]("log_entry", "admin_log")}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{d})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: app}).Run(t.Context(), []string{"makemigrations", "admin", "--check"}); err != nil {
		t.Fatal(err)
	}
}
