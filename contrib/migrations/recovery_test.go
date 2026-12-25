package migrations

import (
	"context"
	"strings"
	"testing"
)

type concurrentModel struct {
	ID   int64
	Code *string `gorm:"uniqueIndex:ym_concurrent_code"`
}

func (concurrentModel) TableName() string { return "ym_change" }
func TestPostgresConcurrentIndexFailureAndRecovery(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_change,cicadel_concurrent_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='concurrent'")
		pool.Exec("DELETE FROM cicadel_migration_dirty WHERE app='concurrent'")
		pool.Exec("DELETE FROM cicadel_migration_recoveries WHERE app='concurrent'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "concurrent", Directory: t.TempDir(), Models: []any{changeV1{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{concurrentModel{}}
	result, err := Generate(d, Options{ConcurrentIndex: "ym_concurrent_code"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.SQL, "NO TRANSACTION") || !strings.Contains(result.SQL, "INDEX CONCURRENTLY") {
		t.Fatal(result.SQL)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_change(code) VALUES('duplicate'),('duplicate')"); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "dirty") {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatal("silently retried dirty migration", err)
	}
	if err := r.Recover(ctx, Ref{d.Name, 2}, "complete"); err == nil {
		t.Fatal("certified invalid index")
	}
	if err := r.Recover(ctx, Ref{d.Name, 2}, "retry"); err == nil {
		t.Fatal("ignored invalid residual index")
	}
	var valid bool
	if err := pool.QueryRow(`SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname='ym_concurrent_code'`).Scan(&valid); err != nil || valid {
		t.Fatalf("failed concurrent build must leave an invalid index: valid=%t err=%v", valid, err)
	}
	// Deliberate repair after inspecting the failed index and duplicate rows.
	if _, err := pool.Exec("DELETE FROM ym_change WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("DROP INDEX CONCURRENTLY ym_concurrent_code"); err != nil {
		t.Fatal(err)
	}
	if err := r.Recover(ctx, Ref{d.Name, 2}, "retry"); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 1}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	// Simulate termination after successful DDL but before completion recording.
	m := c.migrations[Ref{d.Name, 2}]
	if _, err := pool.Exec("INSERT INTO cicadel_migration_dirty(app,version,sha256,down) VALUES($1,2,$2,false)", d.Name, m.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(m.Up); err != nil {
		t.Fatal(err)
	}
	if err := r.Recover(ctx, m.Ref, "complete"); err != nil {
		t.Fatal(err)
	}
	if steps, err := r.Inspect(ctx, nil); err != nil || len(steps) != 0 {
		t.Fatal(steps, err)
	}
	// Simulate interruption after DROP INDEX CONCURRENTLY but before recording
	// the down migration. Recovery certifies the previous schema state.
	if _, err := pool.Exec("INSERT INTO cicadel_migration_dirty(app,version,sha256,down) VALUES($1,2,$2,true)", d.Name, m.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(m.Down); err != nil {
		t.Fatal(err)
	}
	if err := r.Recover(ctx, m.Ref, "complete"); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Squash([]Definition{d}, d.Name, 2, "invalid_bundle"); err == nil {
		t.Fatal("bundled nontransactional DDL into a transaction")
	}
}
