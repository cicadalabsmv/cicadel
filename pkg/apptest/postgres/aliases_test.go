package postgres_test

import (
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestNewAliases(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	s.Databases = map[string]settings.DatabaseAlias{"archive": {URL: "postgres://unused/unused", MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}}
	configured, fixtures := postgres.NewAliases(t, s)
	if fixtures["default"].Name == fixtures["archive"].Name {
		t.Fatal("aliases share a test database")
	}
	a, err := database.OpenAliases(t.Context(), configured)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := a.For("archive"); err != nil {
		t.Fatal(err)
	}
}
