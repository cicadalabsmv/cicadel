package migrations

import (
	"context"
	"strings"
	"testing"
)

func TestPendingOperationVersionPreflight(t *testing.T) {
	renderer := PostgreSQLRenderer{}
	for _, kind := range append(renderer.Capabilities().Operations, renderer.Capabilities().NonTransactionalOperations...) {
		if OperationMinimumVersion[kind] != 14 {
			t.Fatalf("%s missing version floor", kind)
		}
	}
	step := Step{Migration: Migration{Ref: Ref{App: "versioncheck", Version: 7}, Operations: []Operation{{Kind: "create_index", Table: "records", Index: &Index{Name: "records_unique", Unique: true, NullsNotDistinct: true, Columns: []string{"value"}}}}}}
	if err := validatePendingFeatures([]Step{step}, 140000); err == nil || !strings.Contains(err.Error(), "versioncheck:7 operation create_index feature NULLS NOT DISTINCT requires PostgreSQL 15") {
		t.Fatalf("preflight: %v", err)
	}
	if err := validatePendingFeatures([]Step{step}, 150000); err != nil {
		t.Fatal(err)
	}
	step.Migration.Operations[0].Kind = "add_unique"
	if err := validatePendingFeatures([]Step{step}, 140000); err == nil || !strings.Contains(err.Error(), "add_unique") {
		t.Fatalf("constraint preflight: %v", err)
	}
	step.Migration.Operations[0] = Operation{Kind: "create_table", Table: "records", Definition: &Table{Indexes: []Index{{Name: "records_unique", Unique: true, NullsNotDistinct: true, Columns: []string{"value"}}}}}
	if err := validatePendingFeatures([]Step{step}, 140000); err == nil || !strings.Contains(err.Error(), "create_table") {
		t.Fatalf("table preflight: %v", err)
	}
	// Newer servers than the tested range run every operation.
	if err := validatePendingFeatures([]Step{step}, 190000); err != nil {
		t.Fatalf("PostgreSQL 19 refused: %v", err)
	}
	// With nothing pending, no server version is refused: v0.5.3 had no
	// version gate, so a no-op deploy-time migrate must keep working.
	for _, version := range []int{120000, 130999, 190000} {
		if err := validatePendingFeatures(nil, version); err != nil {
			t.Fatalf("no pending steps on %d: %v", version, err)
		}
	}
	pool := runnerDB(t)
	var actual int
	if err := pool.QueryRowContext(context.Background(), "SHOW server_version_num").Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if err := validatePendingFeatures([]Step{step}, actual); err != nil && actual >= 150000 {
		t.Fatal(err)
	}
}

func TestNullsNotDistinctRendering(t *testing.T) {
	idx := Index{Name: "records_unique", Unique: true, NullsNotDistinct: true, Columns: []string{"value"}}
	for _, constraint := range []bool{false, true} {
		idx.Constraint = constraint
		got, err := (PostgreSQLRenderer{}).RenderOperations(0, []Operation{{Kind: "create_index", Table: "records", Index: &idx}})
		if err != nil || !strings.Contains(got.Up, "NULLS NOT DISTINCT") {
			t.Fatalf("constraint=%t: %s %v", constraint, got.Up, err)
		}
	}
	pool := runnerDB(t)
	ctx := context.Background()
	var version int
	if err := pool.QueryRowContext(ctx, "SHOW server_version_num").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 150000 {
		t.Skip("NULLS NOT DISTINCT requires PostgreSQL 15")
	}
	_, _ = pool.ExecContext(ctx, `DROP TABLE IF EXISTS mig06_nulls_feature`)
	defer pool.ExecContext(ctx, `DROP TABLE IF EXISTS mig06_nulls_feature`)
	if _, err := pool.ExecContext(ctx, `CREATE TABLE mig06_nulls_feature (id bigint PRIMARY KEY, value text)`); err != nil {
		t.Fatal(err)
	}
	idx.Name = "mig06_nulls_feature_value"
	idx.Constraint = false
	sql, err := (PostgreSQLRenderer{}).RenderOperations(0, []Operation{{Kind: "create_index", Table: "mig06_nulls_feature", Index: &idx}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, sql.Up); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO mig06_nulls_feature VALUES (1,NULL),(2,NULL)`); err == nil {
		t.Fatal("NULLS NOT DISTINCT accepted duplicate NULL")
	}
}
