package migrations

import (
	"context"
	"testing"
)

type externalAccount struct {
	ID   int64
	Name string
}

func (externalAccount) TableName() string { return "ym_external_accounts" }

type externalNote struct {
	ID        int64
	AccountID int64
	Account   externalAccount `gorm:"constraint:OnDelete:CASCADE"`
	Body      string
}

func (externalNote) TableName() string { return "ym_external_notes" }
func TestPostgresCrossAppHistoricalReferences(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_external_notes,ym_external_accounts,cicadel_extnotes_versions,cicadel_extaccounts_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app IN ('extnotes','extaccounts')")
	}
	cleanup()
	defer cleanup()
	accounts := Definition{Name: "extaccounts", Directory: t.TempDir(), Models: []any{externalAccount{}}}
	if _, err := Generate(accounts, Options{}); err != nil {
		t.Fatal(err)
	}
	notes := Definition{Name: "extnotes", Directory: t.TempDir(), Models: []any{externalNote{}}, References: []ReferenceSource{{App: accounts.Name, Version: 1, Directory: accounts.Directory}}}
	if _, err := Generate(notes, Options{}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(notes, accounts)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_external_accounts(name) VALUES('Ada')"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_external_notes(account_id,body) VALUES(1,'historical')"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("INSERT INTO ym_external_notes(account_id,body) VALUES(999,'invalid')"); err == nil {
		t.Fatal("missing cross-app foreign key")
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{Targets: map[string]int64{accounts.Name: 0}, AllowDataLoss: true}); err == nil {
		t.Fatal("rolled back referenced app")
	}
	// Current runtime models need not exist for the next data migration.
	notes.Models = nil
	if _, err := RecordData(notes, "UPDATE ym_external_notes SET body='upgraded'", "UPDATE ym_external_notes SET body='historical'", Options{}); err != nil {
		t.Fatal(err)
	}
	c, err = Load(notes, accounts)
	if err != nil {
		t.Fatal(err)
	}
	r.Catalog = c
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec("DELETE FROM ym_external_accounts WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow("SELECT count(*) FROM ym_external_notes").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
