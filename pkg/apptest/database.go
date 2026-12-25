package apptest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

// NewDatabase supplies an isolated SQLite file by default so projects that
// reopen DATABASE_URL see the same schema. Integration mode always requires
// the dedicated PostgreSQL administrator URL, never DATABASE_URL.
func NewDatabase(t testing.TB) *postgres.Database {
	t.Helper()
	if os.Getenv("CICADEL_TEST_DATABASE_URL") != "" || os.Getenv("CICADEL_TEST_REQUIRE_INTEGRATION") == "1" {
		return postgres.New(t)
	}
	s := settings.Defaults()
	path := filepath.Join(t.TempDir(), "test.sqlite")
	s.DatabaseURL = "file:" + filepath.ToSlash(path)
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(db); err != nil {
			t.Error(err)
		}
	})
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	return &postgres.Database{DB: db, SQL: pool, URL: s.DatabaseURL, Name: path}
}
