package migrations

import (
	"context"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type customRecord struct {
	ID      string         `gorm:"type:uuid;primaryKey"`
	Payload map[string]any `gorm:"serializer:json;type:jsonb"`
	Amount  string         `gorm:"type:numeric"`
}

func (customRecord) TableName() string { return "ym_custom" }
func TestPostgresExplicitCustomFieldMetadata(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_custom,cicadel_customfields_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='customfields'")
	}
	cleanup()
	defer cleanup()
	types := map[string]CustomType{"uuid": {Version: 1, SQL: "uuid"}, "jsonb": {Version: 1, SQL: "jsonb"}, "numeric": {Name: "money", Version: 1, SQL: "numeric(12,2)"}}
	d := Definition{Name: "customfields", Directory: t.TempDir(), Models: []any{customRecord{}}, CustomTypes: types}
	if _, err := Generate(d, Options{}); err != nil {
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
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	row := customRecord{ID: "00000000-0000-0000-0000-000000000001", Payload: map[string]any{"label": "stored"}, Amount: "12.50"}
	if err := db.WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	var got customRecord
	if err := db.WithContext(ctx).First(&got, "id = ?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Payload["label"] != "stored" || got.Amount != "12.50" {
		t.Fatal(got)
	}
	types["numeric"] = CustomType{Name: "money", Version: 2, SQL: "numeric(14,2)"}
	if _, err := Generate(d, Options{}); err == nil {
		t.Fatal("guessed custom type conversion")
	}
	state, err := SnapshotWithOptions(d.Models, SnapshotOptions{CustomTypes: types})
	if err != nil {
		t.Fatal(err)
	}
	var target Column
	for _, col := range state.Tables[0].Columns {
		if col.Name == "amount" {
			target = col
		}
	}
	if _, err := Generate(d, Options{Changes: []Change{{Kind: "alter_column", Table: "ym_custom", Name: "amount", Column: &target, Using: `"amount"::numeric(14,2)`, ReverseUsing: `"amount"::numeric(12,2)`, Reason: "increase money precision"}}}); err != nil {
		t.Fatal(err)
	}
	d.Models = nil
	d.CustomTypes = nil // old files run without today's field implementation.
	c, err = Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r.Catalog = c
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestCustomTypeSQLValidation(t *testing.T) {
	for _, sql := range []string{"uuid; DROP TABLE users", "numeric(1001,2)", "numeric(10,11)", "public.unregistered_type"} {
		if err := (CustomType{Name: "custom", Version: 1, SQL: sql}).validate(); err == nil {
			t.Fatal("accepted unsupported custom storage", sql)
		}
	}
}

type customDefaults struct {
	ID      int64          `gorm:"primaryKey"`
	Balance int64          `gorm:"type:money;default:0;not null"`
	Price   string         `gorm:"type:money;default:'12.50'"`
	Extra   map[string]any `gorm:"serializer:json;type:jsonb;default:'{}';not null"`
	Ref     string         `gorm:"type:uuid;default:00000000-0000-0000-0000-00000000000a"`
}

func (customDefaults) TableName() string { return "ym_custom_defaults" }

func TestCustomTypeDefaults(t *testing.T) {
	types := map[string]CustomType{"money": {Name: "money", Version: 1, SQL: "numeric(10,2)"}, "jsonb": {Version: 1, SQL: "jsonb"}, "uuid": {Version: 1, SQL: "uuid"}}
	for _, c := range []struct {
		typ, raw string
		want     *Literal
	}{
		{"numeric(10,2)", "0", &Literal{"numeric", "0"}},
		{"numeric(10,2)", "'-12345678.99'", &Literal{"numeric", "-12345678.99"}},
		{"numeric(10,2)", "123456789", nil},
		{"numeric(10,2)", "1.234", nil},
		{"numeric", "1e5", nil},
		{"integer", "2147483648", nil},
		{"smallint", "7", &Literal{"integer", "7"}},
		{"boolean", "true", &Literal{"bool", "true"}},
		{"double precision", "NaN", nil},
		{"jsonb", `'{"a":1}'`, &Literal{"string", `{"a":1}`}},
		{"jsonb", "'{'", nil},
		{"uuid", "nope", nil},
		{"text", "now()", nil},
		{"text", "NULL", nil},
		{"bytea", "'x'", nil},
		{"date", "'2026-01-01'", &Literal{"string", "2026-01-01"}},
	} {
		got, err := customDefault(CustomType{Name: "t", Version: 1, SQL: c.typ}, c.raw)
		if c.want == nil {
			if err == nil {
				t.Errorf("%s default %s accepted as %+v", c.typ, c.raw, got)
			}
			continue
		}
		if err != nil || *got != *c.want {
			t.Errorf("%s default %s = %+v, %v; want %+v", c.typ, c.raw, got, err, c.want)
		}
	}

	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_custom_defaults,cicadel_customdefaults_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='customdefaults'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "customdefaults", Directory: t.TempDir(), Models: []any{customDefaults{}}, CustomTypes: types}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Runner{pool, c}).Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	var balance, price, extra, ref string
	if err := pool.QueryRowContext(ctx, `INSERT INTO ym_custom_defaults DEFAULT VALUES RETURNING balance::text, price::text, extra::text, ref::text`).Scan(&balance, &price, &extra, &ref); err != nil {
		t.Fatal(err)
	}
	if balance != "0.00" || price != "12.50" || extra != "{}" || ref != "00000000-0000-0000-0000-00000000000a" {
		t.Fatalf("defaults = %s %s %s %s", balance, price, extra, ref)
	}
	// The generated history matches the models: nothing more to generate.
	if changed, err := Generate(d, Options{}); err != nil || changed.Changed {
		t.Fatalf("regenerate = %+v, %v", changed, err)
	}
}
