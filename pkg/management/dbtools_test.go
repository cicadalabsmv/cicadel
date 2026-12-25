package management_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/inspectdb"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type catalogBook struct {
	ID    int64  `gorm:"primaryKey"`
	Title string `gorm:"not null"`
}

func (catalogBook) TableName() string { return "catalog_books" }

func TestManagementDBToolsCommands(t *testing.T) {
	fixture := postgres.New(t)
	ctx := t.Context()

	if err := fixture.DB.WithContext(ctx).Exec(`
		CREATE TABLE catalog_books (
			id BIGSERIAL PRIMARY KEY,
			title TEXT NOT NULL,
			extra_note TEXT
		);
		CREATE TABLE legacy_invoices (
			id BIGSERIAL PRIMARY KEY,
			amount NUMERIC(10,2) NOT NULL DEFAULT 0,
			issued_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = fixture.URL
	app, err := cicadel.New(s, []cicadel.App{{
		Name:   "catalog",
		Models: []cicadel.Model{cicadel.ModelOf[catalogBook]("book", "catalog_books")},
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Verify offline/db-only command classification.
	if !management.IsOfflineCommand([]string{"dbshell", "--dry-run"}) {
		t.Fatal("dbshell should be offline")
	}
	if !management.IsOfflineCommand([]string{"models"}) {
		t.Fatal("models without --live should be offline")
	}
	if management.IsOfflineCommand([]string{"models", "--live"}) {
		t.Fatal("models --live must not be offline")
	}
	if !management.IsDatabaseOnlyCommand([]string{"inspectdb"}) || !management.IsDatabaseOnlyCommand([]string{"models", "--live"}) {
		t.Fatal("inspectdb and models --live should be database-only commands")
	}

	// 1. models (offline, no DB needed)
	var out, errOut bytes.Buffer
	offlineMgr := management.Manager{App: app, Output: &out, Stderr: &errOut}
	if err := offlineMgr.Run(ctx, []string{"models"}); err != nil {
		t.Fatalf("models offline: %v", err)
	}
	if !strings.Contains(out.String(), "catalog.book table=catalog_books") {
		t.Fatalf("unexpected models output: %s", out.String())
	}
	if err := offlineMgr.Run(ctx, []string{"models", "--schema", "public"}); management.ExitCode(err) != 2 {
		t.Fatalf("expected usage error for --schema without --live, got %v (%d)", err, management.ExitCode(err))
	}
	if err := offlineMgr.Run(ctx, []string{"models", "unknown_app"}); management.ExitCode(err) != 2 {
		t.Fatalf("expected usage error for unknown app, got %v (%d)", err, management.ExitCode(err))
	}
	if err := offlineMgr.Run(ctx, []string{"models", "--live"}); err == nil {
		t.Fatal("expected error for models --live without DB")
	}

	// 2. models --live --json against real PostgreSQL
	liveMgr := management.Manager{App: app, DB: fixture.DB, Stdin: strings.NewReader(""), Output: &out, Stderr: &errOut}
	out.Reset()
	if err := liveMgr.Run(ctx, []string{"models", "--live", "--json", "catalog"}); err != nil {
		t.Fatalf("models --live --json: %v", err)
	}
	var reports []inspectdb.ModelReport
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatalf("unmarshal models JSON: %v\n%s", err, out.String())
	}
	if len(reports) != 1 || reports[0].Live == nil || !reports[0].Live.TableExists || len(reports[0].Live.ExtraColumns) != 1 || reports[0].Live.ExtraColumns[0] != "extra_note" {
		t.Fatalf("unexpected live report: %+v", reports)
	}

	// 3. inspectdb to stdout, JSON, and atomic file output.
	out.Reset()
	errOut.Reset()
	if err := liveMgr.Run(ctx, []string{"inspectdb", "--package", "billing", "--registry", "legacy_invoices"}); err != nil {
		t.Fatalf("inspectdb: %v", err)
	}
	if !strings.Contains(out.String(), "package billing") || !strings.Contains(out.String(), "type LegacyInvoice struct") {
		t.Fatalf("unexpected inspectdb output:\n%s", out.String())
	}

	dest := filepath.Join(t.TempDir(), "out", "models.go")
	out.Reset()
	if err := liveMgr.Run(ctx, []string{"inspectdb", "--package", "billing", "--output", dest, "legacy_invoices"}); err != nil {
		t.Fatalf("inspectdb --output: %v", err)
	}
	written, err := os.ReadFile(dest)
	if err != nil || !strings.Contains(string(written), "type LegacyInvoice struct") {
		t.Fatalf("unexpected written file: %v\n%s", err, written)
	}

	out.Reset()
	if err := liveMgr.Run(ctx, []string{"inspectdb", "--json", "legacy_invoices"}); err != nil {
		t.Fatalf("inspectdb --json: %v", err)
	}
	var inspected struct {
		Schema inspectdb.Schema      `json:"schema"`
		Models []inspectdb.ModelSpec `json:"models"`
	}
	if err := json.Unmarshal(out.Bytes(), &inspected); err != nil || len(inspected.Models) != 1 {
		t.Fatalf("unexpected inspectdb json: %v\n%s", err, out.String())
	}

	if err := offlineMgr.Run(ctx, []string{"inspectdb"}); err == nil {
		t.Fatal("expected error for inspectdb without DB")
	}

	// 4. dbshell (--dry-run and real psql command)
	if _, err := exec.LookPath("psql"); err == nil {
		out.Reset()
		if err := offlineMgr.Run(ctx, []string{"dbshell", "--dry-run"}); err != nil {
			t.Fatalf("dbshell --dry-run: %v", err)
		}
		if !strings.Contains(out.String(), "database="+fixture.Name) {
			t.Fatalf("unexpected dbshell dry-run: %s", out.String())
		}

		out.Reset()
		errOut.Reset()
		if err := offlineMgr.Run(ctx, []string{"dbshell", "--read-only", "--command", "SELECT current_database();"}); err != nil {
			t.Fatalf("dbshell --command: %v\nstderr=%s", err, errOut.String())
		}
		if !strings.Contains(out.String(), fixture.Name) {
			t.Fatalf("unexpected dbshell command output: %s", out.String())
		}
	}

	if err := offlineMgr.Run(ctx, []string{"dbshell", "extra"}); management.ExitCode(err) != 2 {
		t.Fatalf("expected usage error for positional arg on dbshell, got %v (%d)", err, management.ExitCode(err))
	}

	// Missing psql diagnostic when PATH has no psql.
	t.Setenv("PATH", t.TempDir())
	if err := offlineMgr.Run(ctx, []string{"dbshell", "--dry-run"}); err == nil || !strings.Contains(err.Error(), "psql") {
		t.Fatalf("expected missing psql error, got %v", err)
	}
}
