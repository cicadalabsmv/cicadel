package management_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type aliasPrimaryRow struct{ ID int64 }

func (aliasPrimaryRow) TableName() string { return "alias_primary_rows" }

type aliasReplicaRow struct{ ID int64 }

func (aliasReplicaRow) TableName() string { return "alias_replica_rows" }

func TestMigrationCommandsSelectDatabaseAlias(t *testing.T) {
	primary, replica := postgres.New(t), postgres.New(t)
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = primary.URL
	s.Databases = map[string]settings.DatabaseAlias{"replica": {URL: replica.URL, MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}}
	root := t.TempDir()
	first := migrations.Definition{Name: "first", Directory: filepath.Join(root, "first"), Models: []any{aliasPrimaryRow{}}}
	second := migrations.Definition{Name: "second", Alias: "replica", Directory: filepath.Join(root, "second"), Models: []any{aliasReplicaRow{}}}
	for _, d := range []migrations.Definition{first, second} {
		if _, err := migrations.Generate(d, migrations.Options{Name: "initial"}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(second.Directory, "00001_initial.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"database_alias":"replica"`) {
		t.Fatal("migration placement missing from recorded artifact")
	}
	app, err := cicadel.New(s, []cicadel.App{{Name: "first", Migrations: os.DirFS(first.Directory)}, {Name: "second", DatabaseAlias: "replica", Migrations: os.DirFS(second.Directory)}})
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := database.OpenAliases(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = aliases.Close() })
	defaultDB, _ := aliases.For("default")
	var out bytes.Buffer
	m := management.Manager{App: app, DB: defaultDB, Databases: aliases, Output: &out}
	for _, args := range [][]string{{"migrate", "--database=replica"}, {"showmigrations", "--database=replica"}, {"migrate", "plan", "--database=replica"}, {"migrate", "verify", "--database=replica"}} {
		out.Reset()
		if err := m.Run(t.Context(), args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	out.Reset()
	if err := m.Run(t.Context(), []string{"sqlmigrate", "second", "initial", "--database=replica"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "alias_replica_rows") {
		t.Fatal("SQL preview selected wrong history")
	}
	if !replica.DB.Migrator().HasTable("alias_replica_rows") || primary.DB.Migrator().HasTable("alias_replica_rows") || primary.DB.Migrator().HasTable("alias_primary_rows") {
		t.Fatal("migration touched wrong database")
	}
	if err := m.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if !primary.DB.Migrator().HasTable("alias_primary_rows") {
		t.Fatal("default migration missing")
	}
	out.Reset()
	if err := m.Run(t.Context(), []string{"inspectdb", "--database=replica", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "alias_replica_rows") || strings.Contains(out.String(), "alias_primary_rows") {
		t.Fatal("inspectdb used wrong alias")
	}
	out.Reset()
	if err := m.Run(t.Context(), []string{"dbshell", "--database=replica", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), replica.Name) {
		t.Fatal("dbshell targeted wrong alias")
	}
	if err := m.Run(t.Context(), []string{"migrate", "--database=missing"}); err == nil {
		t.Fatal("unknown alias accepted")
	}
}

func TestMakeMigrationsRecordsAlias(t *testing.T) {
	directory := t.TempDir()
	s := settings.Defaults()
	s.Debug = true
	s.Databases = map[string]settings.DatabaseAlias{"replica": {URL: "postgres://localhost/replica", MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}}
	app, err := cicadel.New(s, []cicadel.App{{Name: "second", DatabaseAlias: "replica", Models: []cicadel.Model{cicadel.ModelOf[aliasReplicaRow]("row", "alias_replica_rows")}, Migrations: os.DirFS(directory), MigrationDirectory: directory}})
	if err != nil {
		t.Fatal(err)
	}
	m := management.Manager{App: app, Output: &bytes.Buffer{}}
	if err := m.Run(t.Context(), []string{"makemigrations", "second", "--database=default"}); err == nil {
		t.Fatal("wrong alias accepted")
	}
	if err := m.Run(t.Context(), []string{"makemigrations", "second", "--database=replica", "--name", "initial"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(directory, "00001_initial.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"database_alias":"replica"`) {
		t.Fatal("missing recorded alias")
	}
	if _, err := migrations.ReadHistory(migrations.Definition{Name: "second", Alias: "another", Directory: directory}); err == nil {
		t.Fatal("recorded migration moved to another alias")
	}
}

func TestSquashRetirementUsesSelectedAlias(t *testing.T) {
	primary, archive := postgres.New(t), postgres.New(t)
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = primary.URL
	s.Databases = map[string]settings.DatabaseAlias{"archive": {URL: archive.URL, MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}}
	directory := t.TempDir()
	app, err := cicadel.New(s, []cicadel.App{{Name: "history", DatabaseAlias: "archive", MigrationDirectory: directory, Migrations: os.DirFS(directory)}})
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := database.OpenAliases(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = aliases.Close() })
	defaultDB, _ := aliases.For("default")
	m := management.Manager{App: app, DB: defaultDB, Databases: aliases, Output: &bytes.Buffer{}}
	for _, name := range []string{"first", "second"} {
		if err := m.Run(t.Context(), []string{"makemigrations", "history", "--database=archive", "--empty", "--name", name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Run(t.Context(), []string{"squashmigrations", "history", "second", "--database=archive"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(t.Context(), []string{"migrate", "--database=archive"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(t.Context(), []string{"squashmigrations", "history", "second", "--database=archive", "--retire"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Run(t.Context(), []string{"migrate", "verify", "--database=archive"}); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := primary.SQL.QueryRowContext(t.Context(), "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename LIKE 'cicadel%'").Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("default database received archive history")
	}
}
