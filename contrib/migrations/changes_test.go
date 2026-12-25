package migrations

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type changeV1 struct {
	ID   int64
	Code *string
}

func (changeV1) TableName() string { return "ym_change" }

type changeV2 struct {
	ID   int64
	Text *string
}

func (changeV2) TableName() string { return "ym_changed" }

type changeV3 struct {
	ID   int64
	Text int64 `gorm:"not null;default:0"`
}

func (changeV3) TableName() string { return "ym_changed" }

type changeV4 struct{ ID int64 }

func (changeV4) TableName() string { return "ym_changed" }

type changeV5 struct {
	ID     int64
	Status string `gorm:"not null"`
}

func (changeV5) TableName() string { return "ym_changed" }

func TestAddColumnBackfillDeclaration(t *testing.T) {
	before, err := Snapshot([]any{changeV4{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Snapshot([]any{changeV5{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := after.Tables[0].Columns[1]
	if col.Name != "status" {
		t.Fatal(col)
	}
	for _, change := range []Change{
		{Kind: "add_column", Table: "ym_changed", Name: "status", Column: &col},
		{Kind: "add_column", Table: "ym_changed", Name: "missing", Column: &col, Backfill: "'ready'"},
		{Kind: "add_column", Table: "ym_changed", Name: "status", Column: &Column{Name: "status", Type: "int64", Primary: true, NotNull: true}, Backfill: "1"},
	} {
		if _, _, _, _, err := declared(before, []Change{change}); err == nil {
			t.Fatalf("accepted invalid declaration: %+v", change)
		}
	}
	adjusted, up, _, lossy, err := declared(before, []Change{{Kind: "add_column", Table: "ym_changed", Name: "status", Column: &col, Backfill: "'ready'"}})
	if err != nil || !lossy || !strings.Contains(up, `ADD COLUMN "status" TEXT;`) || !strings.Contains(up, `SET "status" = 'ready'`) || !strings.Contains(up, `SET NOT NULL`) {
		t.Fatal(up, lossy, err)
	}
	if ops, err := Diff(adjusted, after); err != nil || len(ops) != 0 {
		t.Fatal(ops, err)
	}
	withDefault := col
	withDefault.Default = &Literal{Kind: "string", Value: "new"}
	_, up, _, _, err = declared(before, []Change{{Kind: "add_column", Table: "ym_changed", Name: "status", Column: &withDefault, Backfill: "'ready'"}})
	if err != nil || !strings.Contains(up, `SET DEFAULT 'new'`) || strings.Index(up, "SET DEFAULT") < strings.Index(up, "UPDATE ") {
		t.Fatal(up, err)
	}
}

func TestFormatOneAppendOnlyUpgrade(t *testing.T) {
	d := definition(t)
	if err := os.MkdirAll(d.Directory, 0755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/v1/00001_models.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.Directory, "00001_models.sql")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{&author{}, &noteV2{}}
	r, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != 2 || !strings.Contains(r.SQL, `"format":3`) {
		t.Fatal(r)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(data, after) {
		t.Fatal("rewrote old history")
	}
	if _, err := Generate(d, Options{Check: true}); err != nil {
		t.Fatal(err)
	}
}
func TestDeliberateChanges(t *testing.T) {
	before, err := Snapshot([]any{changeV1{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Change{{Kind: "drop_column", Table: "ym_change", Name: "code"}, {Kind: "rename_column", Table: "ym_change", Name: "missing", To: "text"}, {Kind: "rename_table", Table: "ym_change", To: "ym_change"}, {Kind: "data", Up: "-- +goose Down\nDROP TABLE anything"}} {
		if _, _, _, _, err := declared(before, []Change{c}); err == nil {
			t.Fatal("accepted unsafe declaration", c)
		}
	}
	after, err := Snapshot([]any{changeV2{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Diff(before, after); err == nil {
		t.Fatal("guessed rename")
	}
	adjusted, up, down, lossy, err := declared(before, []Change{{Kind: "rename_table", Table: "ym_change", To: "ym_changed"}, {Kind: "rename_column", Table: "ym_changed", Name: "code", To: "text"}})
	if err != nil || lossy || !strings.Contains(up, "ALTER SEQUENCE") || !strings.Contains(down, "RENAME COLUMN") {
		t.Fatal(up, down, lossy, err)
	}
	ops, err := Diff(adjusted, after)
	if err != nil || len(ops) != 0 {
		t.Fatal(ops, err)
	}
}
func TestPostgresDeclaredLifecycle(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	ctx := context.Background()
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	cleanup := func() { db.Exec("DROP TABLE IF EXISTS ym_change, ym_changed, cicadel_changes_versions CASCADE") }
	cleanup()
	defer cleanup()
	d := Definition{Name: "changes", Directory: t.TempDir(), Models: []any{changeV1{}}}
	generate := func(changes ...Change) {
		t.Helper()
		if _, err := Generate(d, Options{Changes: changes}); err != nil {
			t.Fatal(err)
		}
	}
	apply := func() {
		t.Helper()
		if err := legacyMigrate(ctx, pool, d.Name, os.DirFS(d.Directory)); err != nil {
			t.Fatal(err)
		}
	}
	generate()
	apply()
	if err := db.Exec("INSERT INTO ym_change(code) VALUES ('42'), (NULL)").Error; err != nil {
		t.Fatal(err)
	}
	d.Models = []any{changeV2{}}
	generate(Change{Kind: "rename_table", Table: "ym_change", To: "ym_changed"}, Change{Kind: "rename_column", Table: "ym_changed", Name: "code", To: "text"})
	apply()
	var value string
	if err := db.Raw("SELECT text FROM ym_changed WHERE id=1").Scan(&value).Error; err != nil || value != "42" {
		t.Fatal(value, err)
	}
	runner, err := legacyMigrator(pool, d.Name, os.DirFS(d.Directory))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Raw("SELECT code FROM ym_change WHERE id=1").Scan(&value).Error; err != nil || value != "42" {
		t.Fatal(value, err)
	}
	apply()
	d.Models = []any{changeV3{}}
	state, err := Snapshot(d.Models, nil)
	if err != nil {
		t.Fatal(err)
	}
	var target Column
	for _, col := range state.Tables[0].Columns {
		if col.Name == "text" {
			target = col
		}
	}
	generate(Change{Kind: "alter_column", Table: "ym_changed", Name: "text", Column: &target, Using: `"text"::bigint`, Backfill: "'0'", Reason: "parse numeric text; NULL becomes zero"})
	apply()
	var total int64
	if err := db.Raw("SELECT sum(text) FROM ym_changed").Scan(&total).Error; err != nil || total != 42 {
		t.Fatal(total, err)
	}
	runner, err = legacyMigrator(pool, d.Name, os.DirFS(d.Directory))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Down(ctx); err == nil || !strings.Contains(err.Error(), "Irreversible") {
		t.Fatal("backfill reversal should refuse", err)
	}
	generate(Change{Kind: "data", Up: "UPDATE ym_changed SET text=text+1;", Down: "UPDATE ym_changed SET text=text-1;"})
	apply()
	d.Models = []any{changeV4{}}
	generate(Change{Kind: "drop_column", Table: "ym_changed", Name: "text", Reason: "retire numeric value after export"})
	apply()
	d.Models = []any{changeV5{}}
	if _, err := Generate(d, Options{DryRun: true}); err == nil || !strings.Contains(err.Error(), "new non-null column") {
		t.Fatal("undeclared required column should fail", err)
	}
	state, err = Snapshot(d.Models, nil)
	if err != nil {
		t.Fatal(err)
	}
	var status Column
	for _, col := range state.Tables[0].Columns {
		if col.Name == "status" {
			status = col
		}
	}
	change := Change{Kind: "add_column", Table: "ym_changed", Name: "status", Column: &status, Backfill: "'ready'"}
	preview, err := Generate(d, Options{DryRun: true, Changes: []Change{change}})
	if err != nil || !preview.Changed {
		t.Fatal(preview, err)
	}
	if _, err := Generate(d, Options{Check: true, Changes: []Change{change}}); err != ErrChanges {
		t.Fatal(err)
	}
	generate(change)
	apply()
	var count int64
	if err := db.Raw("SELECT count(*) FROM ym_changed WHERE status = 'ready'").Scan(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := db.Exec("INSERT INTO ym_changed(status) VALUES (NULL)").Error; err == nil {
		t.Fatal("required column accepted NULL")
	}
	if _, err := Generate(d, Options{Check: true}); err != nil {
		t.Fatal(err)
	}
}
