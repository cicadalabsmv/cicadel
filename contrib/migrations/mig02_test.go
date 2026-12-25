package migrations

import (
	"context"
	"strings"
	"testing"
)

func TestMIG02RunnerExecutesGeneratedBackfillAndKeyChange(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	pool.Exec(`DROP TABLE IF EXISTS ym_changed, mig_gen CASCADE`)
	pool.Exec(`DROP TABLE IF EXISTS cicadel_mig02backfill_versions, cicadel_mig02key_versions CASCADE`)
	pool.Exec(`DELETE FROM cicadel_migration_checksums WHERE app IN ('mig02backfill','mig02key')`)
	t.Cleanup(func() {
		pool.Exec(`DROP TABLE IF EXISTS ym_changed, mig_gen CASCADE`)
		pool.Exec(`DROP TABLE IF EXISTS cicadel_mig02backfill_versions, cicadel_mig02key_versions CASCADE`)
		pool.Exec(`DELETE FROM cicadel_migration_checksums WHERE app IN ('mig02backfill','mig02key')`)
	})
	backfill := Definition{Name: "mig02backfill", Directory: t.TempDir(), Models: []any{changeV4{}}}
	if _, err := Generate(backfill, Options{}); err != nil {
		t.Fatal(err)
	}
	catalog, err := Load(backfill)
	if err != nil {
		t.Fatal(err)
	}
	runner := Runner{DB: pool, Catalog: catalog}
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO ym_changed DEFAULT VALUES`); err != nil {
		t.Fatal(err)
	}
	backfill.Models = []any{changeV5{}}
	state, err := Snapshot(backfill.Models, nil)
	if err != nil {
		t.Fatal(err)
	}
	var status Column
	for _, column := range state.Tables[0].Columns {
		if column.Name == "status" {
			status = column
		}
	}
	generated, err := Generate(backfill, Options{Changes: []Change{{Kind: "add_column", Table: "ym_changed", Name: "status", Column: &status, Backfill: "'ready'"}}})
	if err != nil || !strings.Contains(generated.SQL, "ready") {
		t.Fatal(generated, err)
	}
	catalog, err = Load(backfill)
	if err != nil {
		t.Fatal(err)
	}
	runner.Catalog = catalog
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := pool.QueryRow(`SELECT status FROM ym_changed`).Scan(&value); err != nil || value != "ready" {
		t.Fatal(value, err)
	}
	if err := runner.Apply(ctx, ApplyOptions{App: "mig02backfill", Targets: map[string]int64{"mig02backfill": 1}, AllowDataLoss: true}); err == nil || !strings.Contains(err.Error(), "irreversible") {
		t.Fatalf("backfilled data cannot be reconstructed: %v", err)
	}

	key := Definition{Name: "mig02key", Directory: t.TempDir(), Models: []any{migPKBefore{}}}
	if _, err := Generate(key, Options{}); err != nil {
		t.Fatal(err)
	}
	catalog, err = Load(backfill, key)
	if err != nil {
		t.Fatal(err)
	}
	runner.Catalog = catalog
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO mig_gen(code) VALUES ('one')`); err != nil {
		t.Fatal(err)
	}
	key.Models = []any{migPKAfter{}}
	state, err = Snapshot(key.Models, nil)
	if err != nil {
		t.Fatal(err)
	}
	var newKey Column
	for _, column := range state.Tables[0].Columns {
		if column.Name == "key" {
			newKey = column
		}
	}
	if _, err := Generate(key, Options{Changes: []Change{{Kind: "change_primary_key", Table: "mig_gen", PrimaryKey: []string{"key"}, Column: &newKey}}}); err != nil {
		t.Fatal(err)
	}
	catalog, err = Load(backfill, key)
	if err != nil {
		t.Fatal(err)
	}
	runner.Catalog = catalog
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runner.Apply(ctx, ApplyOptions{App: "mig02key", Targets: map[string]int64{"mig02key": 1}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMIG02RunnerExecutesGeneratedAdvancedIndexes(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	pool.Exec(`DROP TABLE IF EXISTS mig_index_model CASCADE`)
	pool.Exec(`DROP TABLE IF EXISTS cicadel_mig02index_versions CASCADE`)
	pool.Exec(`DELETE FROM cicadel_migration_checksums WHERE app='mig02index'`)
	t.Cleanup(func() {
		pool.Exec(`DROP TABLE IF EXISTS mig_index_model CASCADE`)
		pool.Exec(`DROP TABLE IF EXISTS cicadel_mig02index_versions CASCADE`)
		pool.Exec(`DELETE FROM cicadel_migration_checksums WHERE app='mig02index'`)
	})
	d := Definition{Name: "mig02index", Directory: t.TempDir(), Models: []any{migIndexModel{}}, IndexIncludes: map[string][]string{"mig_name": {"payload"}}, Exclusions: map[string][]ExclusionConstraint{"mig_index_model": {{Name: "mig_exclude", Expressions: []string{"rank"}, Operators: []string{"="}, Method: "btree"}}}}
	result, err := Generate(d, Options{})
	if err != nil || !strings.Contains(result.SQL, "INCLUDE") || !strings.Contains(result.SQL, "EXCLUDE") {
		t.Fatal(result, err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	runner := Runner{DB: pool, Catalog: catalog}
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runner.Apply(ctx, ApplyOptions{App: "mig02index", Targets: map[string]int64{"mig02index": 0}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
