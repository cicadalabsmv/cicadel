package migrations

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type mig04Record struct {
	ID    int64
	Value string
}

func (mig04Record) TableName() string { return "mig04_records" }

func TestMIG04HistoricalDataReplay(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS mig04_records,cicadel_mig04_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='mig04'")
		pool.Exec("DELETE FROM cicadel_migration_dirty WHERE app='mig04'")
	}
	cleanup()
	defer cleanup()
	state, err := Snapshot([]any{mig04Record{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := Definition{Name: "mig04", Directory: t.TempDir()}
	if _, err := Record(d, state, Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "INSERT INTO mig04_records(id,value) VALUES(1,'first')", "DELETE FROM mig04_records WHERE id=1", Options{Name: "seed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "UPDATE mig04_records SET value='second' WHERE id=1", "UPDATE mig04_records SET value='first' WHERE id=1", Options{Name: "batch", NonTransactionalData: true}); err != nil {
		t.Fatal(err)
	}
	historical, err := HistoricalState(d, 2)
	if err != nil || !reflect.DeepEqual(historical, state) {
		t.Fatal(historical, err)
	}
	if _, err := HistoricalState(d, 99); err == nil || !strings.Contains(err.Error(), "missing historical snapshot") {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Ordered()[2].NonTransactional {
		t.Fatal("nontransactional marker lost")
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := pool.QueryRow("SELECT value FROM mig04_records WHERE id=1").Scan(&value); err != nil || value != "second" {
		t.Fatal(value, err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{"mig04": 1}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow("SELECT count(*) FROM mig04_records").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow("SELECT value FROM mig04_records WHERE id=1").Scan(&value); err != nil || value != "second" {
		t.Fatal(value, err)
	}
	// Replay the entire history on a clean database and compare its final state.
	cleanup()
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.Directory, "00002_seed.sql")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := HistoricalState(d, 2); err == nil || !strings.Contains(err.Error(), "edited") {
		t.Fatal(err)
	}
}

func TestMIG04DataDeclarations(t *testing.T) {
	d := Definition{Name: "mig04", Directory: t.TempDir()}
	if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: "empty"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "UPDATE t SET x=1", "", Options{Name: "bad", NonTransactionalData: true}); err == nil {
		t.Fatal("accepted irreversible nontransactional step")
	}
	if _, err := RecordData(d, "COMMIT;", "", Options{Name: "bad"}); err == nil {
		t.Fatal("accepted transaction control")
	}
	other := Definition{Name: "other04", Directory: t.TempDir()}
	if _, err := RecordData(other, "SELECT 1;", "SELECT 1;", Options{Name: "first"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "SELECT 1;", "SELECT 1;", Options{Name: "after_other", Dependencies: []Ref{{App: "other04", Version: 1}}}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d, other)
	if err != nil {
		t.Fatal(err)
	}
	ordered := c.Ordered()
	if len(ordered) != 3 || ordered[0].Ref.App != "mig04" || ordered[1].Ref.App != "other04" || ordered[2].Ref.Version != 2 {
		t.Fatal(ordered)
	}
}

func TestHistoricalSQLAndPostExecutionVerification(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_change,cicadel_historical_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='historical'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "historical", Directory: t.TempDir()}
	initial, err := Snapshot([]any{changeV1{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Record(d, initial, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "INSERT INTO ym_change(code) VALUES('historical')", "DELETE FROM ym_change WHERE code='historical'", Options{}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	// The declaration claims a new column, but SQL does not create it. Schema
	// validation occurs inside the same transaction as the migration and history.
	next := initial
	next.Tables = append([]Table(nil), initial.Tables...)
	next.Tables[0].Columns = append(append([]Column(nil), initial.Tables[0].Columns...), Column{Name: "extra", Type: "text"})
	if _, err := Record(d, next, Options{Changes: []Change{{Kind: "schema", After: &next, Reason: "manual schema transition", Up: "SELECT 1;", Down: "SELECT 1;"}}}); err != nil {
		t.Fatal(err)
	}
	c, err = Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r.Catalog = c
	if err := r.Apply(ctx, ApplyOptions{}); err == nil {
		t.Fatal("committed false schema declaration")
	}
	var n int
	if err := pool.QueryRow("SELECT count(*) FROM cicadel_migration_checksums WHERE app='historical'").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
}
