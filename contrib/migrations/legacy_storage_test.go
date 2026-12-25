package migrations

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPostgresLegacyStorageChanges(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS legacy_storage,cicadel_legacy_storage_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='legacy_storage'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "legacy_storage", Directory: t.TempDir()}
	sql := "-- +goose Up\nCREATE TABLE legacy_storage(id BIGSERIAL PRIMARY KEY,code TEXT UNIQUE NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now());\n-- +goose Down\nDROP TABLE legacy_storage;\n"
	if err := os.WriteFile(filepath.Join(d.Directory, "001_initial.sql"), []byte(sql), 0600); err != nil {
		t.Fatal(err)
	}
	state := State{Tables: []Table{{Name: "legacy_storage", Columns: []Column{{Name: "id", Type: "int64", Serial: true, Primary: true, NotNull: true}, {Name: "code", Type: "text", NotNull: true}, {Name: "created_at", Type: "time", NotNull: true, Default: &Literal{Kind: "expression", Value: "now()"}}}, Indexes: []Index{{Name: "legacy_storage_code_key", Unique: true, Constraint: true, Columns: []string{"code"}}}}}}
	if _, err := ImportGoose(d, []LegacySnapshot{{Version: 1, Schema: state, Reason: "reviewed serial, unique constraint and timestamp default"}}); err != nil {
		t.Fatal(err)
	}
	apply := func() {
		t.Helper()
		c, err := Load(d)
		if err != nil {
			t.Fatal(err)
		}
		r := Runner{pool, c}
		if err = r.Apply(ctx, ApplyOptions{}); err != nil {
			t.Fatal(err)
		}
		if err = r.Verify(ctx); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	next := cloneState(state)
	next.Tables[0].Columns[0].Name = "key"
	if _, err := Record(d, next, Options{Name: "rename", Changes: []Change{{Kind: "rename_column", Table: "legacy_storage", Name: "id", To: "key"}}}); err != nil {
		t.Fatal(err)
	}
	apply()
	next.Tables[0].Indexes = nil
	if _, err := Record(d, next, Options{Name: "drop_unique", Changes: []Change{{Kind: "drop_index", Table: "legacy_storage", Name: "legacy_storage_code_key"}}}); err != nil {
		t.Fatal(err)
	}
	apply()
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err = r.Apply(ctx, ApplyOptions{Targets: map[string]int64{"legacy_storage": 2}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	if err = r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
