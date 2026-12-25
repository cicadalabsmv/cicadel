package migrations

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestRecordOperationsPackageHistory(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	if _, err := pool.ExecContext(ctx, "DROP TABLE IF EXISTS mig06_package_ops, cicadel_mig06ops_versions CASCADE"); err != nil {
		t.Fatal(err)
	}
	defer pool.ExecContext(ctx, "DROP TABLE IF EXISTS mig06_package_ops, cicadel_mig06ops_versions CASCADE")
	table := Table{Name: "mig06_package_ops", Columns: []Column{{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true}}}
	d := Definition{Name: "mig06ops", Directory: t.TempDir()}
	result, err := RecordOperations(d, State{Tables: []Table{table}}, []Operation{{Kind: "create_table", Table: table.Name, Definition: &table}}, Options{Name: "initial"})
	if err != nil || !result.Changed {
		t.Fatalf("record: %+v %v", result, err)
	}
	if !strings.Contains(result.SQL, `"operations"`) {
		t.Fatal("typed operations missing from history")
	}
	history, err := ReadHistory(d)
	if err != nil || len(history) != 1 || len(history[0].Operations) != 1 {
		t.Fatalf("history: %+v %v", history, err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if plan, err := catalog.PlanApp(map[Ref]string{}, "mig06ops", 1); err != nil || len(plan) != 1 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	runner := Runner{pool, catalog}
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runner.Apply(ctx, ApplyOptions{Targets: map[string]int64{"mig06ops": 0}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
