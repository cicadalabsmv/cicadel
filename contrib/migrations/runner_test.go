package migrations

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/pressly/goose/v3/lock"
)

func TestCatalogPlanValidation(t *testing.T) {
	a, b := Ref{"a", 1}, Ref{"b", 1}
	c := &Catalog{migrations: map[Ref]Migration{a: {Ref: a, SHA256: "a"}, b: {Ref: b, SHA256: "b", Dependencies: []Ref{a}}}, order: []Ref{a, b}}
	steps, err := c.Plan(nil, nil)
	if err != nil || len(steps) != 2 || steps[0].Migration.Ref != a {
		t.Fatal(steps, err)
	}
	for _, applied := range []map[Ref]string{{a: "edited"}, {b: "b"}, {Ref{"missing", 1}: "unknown"}} {
		if _, err := c.Plan(applied, nil); err == nil {
			t.Fatal("accepted inconsistent history", applied)
		}
	}
	if _, err := c.Plan(map[Ref]string{a: "a", b: "b"}, map[string]int64{"a": 0}); err == nil {
		t.Fatal("orphaned dependent")
	}
	steps, err = c.Plan(map[Ref]string{a: "a", b: "b"}, map[string]int64{"a": 0, "b": 0})
	if err != nil || len(steps) != 2 || steps[0].Migration.Ref != b || !steps[0].Down {
		t.Fatal(steps, err)
	}
}

func TestSingleAppPlanAndNamedTarget(t *testing.T) {
	a1, a2, b1, c1 := Ref{"a", 1}, Ref{"a", 2}, Ref{"b", 1}, Ref{"c", 1}
	c := &Catalog{migrations: map[Ref]Migration{
		a1: {Ref: a1, SHA256: "a1", Path: "00001_initial.sql"},
		a2: {Ref: a2, SHA256: "a2", Path: "00002_feature.sql", Parents: []Ref{a1}, Dependencies: []Ref{a1, b1}},
		b1: {Ref: b1, SHA256: "b1", Path: "00001_initial.sql"},
		c1: {Ref: c1, SHA256: "c1", Path: "00001_initial.sql"},
	}, order: []Ref{a1, b1, a2, c1}}
	if got, err := c.ResolveTarget("a", "feature"); err != nil || got != 2 {
		t.Fatal(got, err)
	}
	if got, err := c.ResolveTarget("a", "zero"); err != nil || got != 0 {
		t.Fatal(got, err)
	}
	if _, err := c.ResolveTarget("a", "missing"); err == nil {
		t.Fatal("accepted missing name")
	}
	steps, err := c.PlanApp(map[Ref]string{c1: "c1"}, "a", 2)
	if err != nil || len(steps) != 3 || steps[0].Migration.Ref != a1 || steps[1].Migration.Ref != b1 || steps[2].Migration.Ref != a2 {
		t.Fatal(steps, err)
	}
	steps, err = c.PlanApp(map[Ref]string{a1: "a1", b1: "b1", a2: "a2", c1: "c1"}, "a", 0)
	if err != nil || len(steps) != 2 || steps[0].Migration.Ref != a2 || steps[1].Migration.Ref != a1 {
		t.Fatal(steps, err)
	}
	if _, err := c.PlanApp(map[Ref]string{a1: "a1", b1: "b1", a2: "a2", c1: "c1"}, "b", 0); err == nil {
		t.Fatal("allowed orphaned dependency")
	}
}
func TestCrossAppCatalog(t *testing.T) {
	a := Definition{Name: "a", Directory: t.TempDir(), Models: []any{changeV1{}}}
	b := Definition{Name: "b", Directory: t.TempDir(), Models: []any{author{}}}
	if _, err := Generate(a, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(b, Options{Dependencies: []Ref{{"a", 1}}}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(b, a)
	if err != nil {
		t.Fatal(err)
	}
	if c.order[0].App != "a" {
		t.Fatal(c.order)
	}
	if _, err := Load(b); err == nil {
		t.Fatal("missing dependency accepted")
	}
	// Every file is canonical on its own, but the version-level graph is cyclic.
	a.Directory = t.TempDir()
	if _, err := Generate(a, Options{Dependencies: []Ref{{"b", 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(a, b); err == nil {
		t.Fatal("cycle accepted")
	}
}
func runnerDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, err := database.Open(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	t.Cleanup(func() { pool.Close() })
	return pool
}
func TestPostgresRunnerFailureRetryIntegrityAndLock(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_change, cicadel_runner_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='runner'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "runner", Directory: t.TempDir(), Models: []any{changeV1{}}}
	first, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	// A connection holding the core Goose lock blocks the new runner too.
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lock.DefaultLockID); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	err = r.Apply(limited, ApplyOptions{})
	cancel()
	if err == nil {
		t.Fatal("ignored lock")
	}
	conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", lock.DefaultLockID)
	conn.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- r.Apply(ctx, ApplyOptions{}) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec("INSERT INTO ym_change(code) VALUES('duplicate'),('duplicate')"); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(d, Options{Changes: []Change{{Kind: "data", Up: "UPDATE ym_change SET code=(code::bigint+1)::text;", Down: "UPDATE ym_change SET code=(code::bigint-1)::text;"}}}); err != nil {
		t.Fatal(err)
	}
	c, err = Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r.Catalog = c
	if err := r.Apply(ctx, ApplyOptions{}); err == nil {
		t.Fatal("invalid data conversion succeeded")
	}
	var count int
	if err := pool.QueryRow("SELECT count(*) FROM cicadel_migration_checksums WHERE app='runner'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if _, err := pool.Exec("UPDATE ym_change SET code='41'"); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{"runner": 1}}); err == nil {
		t.Fatal("rollback lacked acknowledgement")
	}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{"runner": 1}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	// Same history is readable by the existing core runner.
	legacy, err := legacyMigrator(pool, "runner", os.DirFS(d.Directory))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Status(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("UPDATE cicadel_migration_checksums SET sha256='edited' WHERE app='runner'"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Inspect(ctx, nil); err == nil || !strings.Contains(err.Error(), "edited") {
		t.Fatal(err)
	}
	if err := os.Remove(first.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(d); err == nil {
		t.Fatal("missing applied file accepted")
	}
}

func TestPostgresVerifiedAdoptionAndDrift(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_notes,ym_authors,cicadel_modeltest_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='modeltest'")
	}
	cleanup()
	defer cleanup()
	d := definition(t)
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := legacyMigrate(ctx, pool, d.Name, os.DirFS(d.Directory)); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "adoption") {
		t.Fatal("silently adopted legacy history", err)
	}
	if _, err := pool.Exec("ALTER TABLE ym_notes ADD COLUMN unrecorded TEXT"); err != nil {
		t.Fatal(err)
	}
	if err := r.Adopt(ctx); err == nil {
		t.Fatal("adopted drift")
	}
	if _, err := pool.Exec("ALTER TABLE ym_notes DROP COLUMN unrecorded"); err != nil {
		t.Fatal(err)
	}
	if err := r.Adopt(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("ALTER TABLE ym_notes ALTER COLUMN body SET DEFAULT 'drift'"); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err == nil {
		t.Fatal("missed changed default")
	}
	if err := r.Apply(ctx, ApplyOptions{}); err == nil {
		t.Fatal("applied despite drift")
	}
}
