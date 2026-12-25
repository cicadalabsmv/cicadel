package migrations

import (
	"context"
	"os"
	"strings"
	"testing"
)

type compoundParent struct {
	Tenant   int64           `gorm:"primaryKey;autoIncrement:false"`
	Code     string          `gorm:"primaryKey;size:20"`
	Balance  int64           `gorm:"check:ym_balance_positive,balance >= 0"`
	Children []compoundChild `gorm:"foreignKey:Tenant,ParentCode;references:Tenant,Code;constraint:OnDelete:CASCADE"`
}

func (compoundParent) TableName() string { return "ym_compound_parent" }

type compoundChild struct {
	ID         int64
	Tenant     int64
	ParentCode string `gorm:"size:20"`
}

func (compoundChild) TableName() string { return "ym_compound_child" }
func TestCompositeRelationships(t *testing.T) {
	state, err := Snapshot([]any{compoundChild{}, compoundParent{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := Diff(State{}, state)
	if err != nil {
		t.Fatal(err)
	}
	up, _, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`PRIMARY KEY ("code", "tenant")`, `FOREIGN KEY ("tenant", "parent_code")`, `CHECK (balance >= 0)`} {
		if !strings.Contains(up, fragment) {
			t.Fatal(fragment, up)
		}
	}
}
func TestPostgresCompositeRelationships(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_compound_child,ym_compound_parent,cicadel_compound_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='compound'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "compound", Directory: t.TempDir(), Models: []any{compoundChild{}, compoundParent{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	runner := Runner{pool, catalog}
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec("INSERT INTO ym_compound_parent(tenant,code,balance) VALUES(1,'x',10)"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_compound_child(tenant,parent_code) VALUES(1,'x')"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_compound_child(tenant,parent_code) VALUES(2,'x')"); err == nil {
		t.Fatal("missing composite FK")
	}
	if _, err := pool.Exec("UPDATE ym_compound_parent SET balance=-1"); err == nil {
		t.Fatal("missing check")
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("DELETE FROM ym_compound_parent WHERE tenant=1"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow("SELECT count(*) FROM ym_compound_child").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(d.Directory); err != nil {
		t.Fatal(err)
	}
}
