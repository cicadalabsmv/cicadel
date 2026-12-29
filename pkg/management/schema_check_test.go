package management_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

type schemaCheckItem struct {
	ID     int64  `gorm:"primaryKey;autoIncrement"`
	Name   string `gorm:"not null"`
	Status string `gorm:"not null;default:open"`
}

func (schemaCheckItem) TableName() string { return "schema_check_items" }

type schemaCheckItemDrifted struct {
	ID     int64  `gorm:"primaryKey;autoIncrement"`
	Name   string `gorm:"column:wrong_name;not null"`
	Status string `gorm:"not null;default:closed"`
}

func (schemaCheckItemDrifted) TableName() string { return "schema_check_items" }

func runManageCheckSchemaParity(t *testing.T, usePostgres bool) {
	t.Helper()
	ctx := t.Context()

	var db *gorm.DB
	if usePostgres {
		db = postgres.New(t).DB
	} else {
		s := settings.Defaults()
		s.DatabaseURL = ":memory:"
		var err error
		db, err = database.Open(ctx, s)
		if err != nil {
			t.Fatalf("open sqlite: %v", err)
		}
		t.Cleanup(func() { database.Close(db) })
	}

	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{{
		Name:   "catalog",
		Models: []cicadel.Model{cicadel.ModelOf[schemaCheckItem]("item", "schema_check_items")},
	}})
	if err != nil {
		t.Fatalf("cicadel.New: %v", err)
	}

	// 1. Before migrations: check --schema reports missing_table; --skip-db skips it cleanly.
	var out bytes.Buffer
	m := management.Manager{App: app, DB: db, Output: &out}
	if err := m.Run(ctx, []string{"check", "--schema", "--json"}); err == nil {
		t.Fatalf("expected check --schema to fail before migrate; out=%s", out.String())
	}
	var msgs []cicadel.CheckMessage
	if err := json.Unmarshal(out.Bytes(), &msgs); err != nil {
		t.Fatalf("decode check --schema --json: %v\n%s", err, out.String())
	}
	var foundMissingTable bool
	for _, msg := range msgs {
		if msg.ID == "database:schema:missing_table" && msg.Severity == cicadel.Error && msg.Hint != "" {
			foundMissingTable = true
		}
	}
	if !foundMissingTable {
		t.Fatalf("expected database:schema:missing_table message, got %+v", msgs)
	}

	out.Reset()
	if err := m.Run(ctx, []string{"check", "--schema", "--skip-db"}); err != nil {
		t.Fatalf("expected check --schema --skip-db to succeed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "database checks skipped") {
		t.Fatalf("unexpected --skip-db output: %s", out.String())
	}

	// 2. Apply recorded migration: check --schema passes cleanly.
	d := migrations.Definition{
		Name:      "catalog",
		Directory: t.TempDir(),
		Models:    []any{schemaCheckItem{}},
	}
	if !usePostgres {
		d.Provider = "sqlite"
	}
	if _, err := migrations.Generate(d, migrations.Options{Name: "initial"}); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	catalog, err := migrations.Load(d)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB(): %v", err)
	}
	if err := (migrations.Runner{DB: pool, Catalog: catalog}).Apply(ctx, migrations.ApplyOptions{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	out.Reset()
	if err := m.Run(ctx, []string{"check", "--schema"}); err != nil {
		t.Fatalf("expected check --schema to pass after migrate: %v\n%s", err, out.String())
	}
	if out.String() != "System checks passed.\n" {
		t.Fatalf("unexpected clean output: %q", out.String())
	}

	// 3. Drifted struct catches missing_column and default_mismatch.
	driftedApp, err := cicadel.New(s, []cicadel.App{{
		Name:   "catalog",
		Models: []cicadel.Model{cicadel.ModelOf[schemaCheckItemDrifted]("item", "schema_check_items")},
	}})
	if err != nil {
		t.Fatalf("cicadel.New drifted: %v", err)
	}
	out.Reset()
	dm := management.Manager{App: driftedApp, DB: db, Output: &out}
	if err := dm.Run(ctx, []string{"check", "--schema", "--json"}); err == nil {
		t.Fatalf("expected check --schema to fail on drifted struct; out=%s", out.String())
	}
	var driftMsgs []cicadel.CheckMessage
	if err := json.Unmarshal(out.Bytes(), &driftMsgs); err != nil {
		t.Fatalf("decode drifted JSON: %v\n%s", err, out.String())
	}
	seenIDs := map[string]bool{}
	for _, msg := range driftMsgs {
		seenIDs[msg.ID] = true
	}
	if !seenIDs["database:schema:missing_column"] || !seenIDs["database:schema:default_mismatch"] {
		t.Fatalf("expected missing_column and default_mismatch, got %+v", driftMsgs)
	}
}

func TestManageCheckSchemaParitySQLite(t *testing.T) {
	runManageCheckSchemaParity(t, false)
}

func TestManageCheckSchemaParityPostgres(t *testing.T) {
	if os.Getenv("CICADEL_TEST_DATABASE_URL") == "" {
		t.Skip("set CICADEL_TEST_DATABASE_URL to run PostgreSQL check --schema tests")
	}
	runManageCheckSchemaParity(t, true)
}
