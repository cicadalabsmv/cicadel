package migrations

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v053Pet mirrors the v0.5.3 fixture's latest model: a required owner key
// with ON DELETE SET NULL, which current generation rejects.
type v053Owner struct {
	ID   int64 `gorm:"primaryKey"`
	Name string
}

func (v053Owner) TableName() string { return "legacy053_owners" }

type v053Pet struct {
	ID      int64     `gorm:"primaryKey"`
	OwnerID int64     `gorm:"not null"`
	Owner   v053Owner `gorm:"constraint:OnDelete:SET NULL"`
	Name    string
	Nick    string
}

func (v053Pet) TableName() string { return "legacy053_pets" }

// TestV053RecordedHistoryKeepsWorking loads, plans, applies, verifies and
// reports a history recorded by the released v0.5.3 code (testdata/v053history),
// including constructs that newer generation rules reject. Recorded history
// written by any release must keep working; the stricter rules apply only when
// new migrations are generated.
func TestV053RecordedHistoryKeepsWorking(t *testing.T) {
	d := Definition{Name: "legacy053", Directory: t.TempDir()}
	entries, err := os.ReadDir(filepath.Join("testdata", "v053history", "legacy053"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join("testdata", "v053history", "legacy053", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d.Directory, entry.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatalf("v0.5.3 history no longer loads: %v", err)
	}
	if len(catalog.Ordered()) != 3 || len(catalog.Replacements()) != 1 {
		t.Fatalf("loaded %d migrations and %d replacements", len(catalog.Ordered()), len(catalog.Replacements()))
	}
	if _, err := catalog.Plan(nil, nil); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if _, err := HistoricalState(d, 2); err != nil {
		t.Fatalf("historical state: %v", err)
	}

	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS legacy053_pets, legacy053_owners, cicadel_legacy053_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='legacy053'")
		pool.Exec("DELETE FROM cicadel_migration_replacements WHERE app='legacy053'")
	}
	cleanup()
	t.Cleanup(cleanup)
	runner := Runner{DB: pool, Catalog: catalog}
	// A fresh database executes the v0.5.3 format-1 bundle, then the data step.
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatalf("verify: %v", err)
	}
	statuses, err := runner.Status(ctx)
	if err != nil || len(statuses) != 3 {
		t.Fatalf("status = %d, %v", len(statuses), err)
	}
	for _, status := range statuses {
		if !status.Applied {
			t.Fatalf("%s not applied", status.Migration.Ref)
		}
	}
	var seeded int
	if err := pool.QueryRow("SELECT count(*) FROM legacy053_owners WHERE name='seed'").Scan(&seeded); err != nil || seeded != 1 {
		t.Fatalf("data step: %d, %v", seeded, err)
	}
	// Rolling back and reapplying the originals also works.
	if err := runner.Apply(ctx, ApplyOptions{Targets: map[string]int64{"legacy053": 0}, AllowDataLoss: true}); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatalf("reapply: %v", err)
	}

	// Generating a new migration from a model with the same latent bug is
	// still refused, with a message that names the column.
	d.Models = []any{v053Owner{}, v053Pet{}}
	if _, err := Generate(d, Options{Name: "next", Check: true}); err == nil || !strings.Contains(err.Error(), "cannot SET NULL on required column owner_id") {
		t.Fatalf("generation from the buggy model = %v", err)
	}
}
