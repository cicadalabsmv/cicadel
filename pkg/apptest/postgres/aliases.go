package postgres

import (
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

// NewAliases creates a disposable PostgreSQL database for every configured
// alias and returns settings pointing to those databases. The fixtures are
// dropped by testing cleanup after callers close their application pools.
func NewAliases(t testing.TB, source settings.Settings) (settings.Settings, map[string]*Database) {
	t.Helper()
	copy := source
	copy.Databases = make(map[string]settings.DatabaseAlias, len(source.Databases))
	created := make(map[string]*Database, len(source.Databases)+1)
	admin, cfg := openAdmin(t)
	created["default"] = createDatabase(t, admin, cfg)
	copy.DatabaseURL = created["default"].URL
	for name, config := range source.Databases {
		created[name] = createDatabase(t, admin, cfg)
		config.URL = created[name].URL
		copy.Databases[name] = config
	}
	return copy, created
}
