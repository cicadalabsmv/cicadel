package fieldsapp

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"example.com/fieldsapp/models"
	"example.com/fieldsapp/query"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestGeneratedSQL(t *testing.T) {
	sql, err := os.ReadFile("generated.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"id" uuid NOT NULL PRIMARY KEY`,
		`"total" numeric(12,2) NOT NULL DEFAULT 0`,
		`"discount" numeric(5,2)`,
		`"details" jsonb NOT NULL`,
		`"line_ids" bigint[] NOT NULL DEFAULT '{}'`,
		`"tags" text[] NOT NULL`,
		`"parent" uuid,`,
		`"extra" jsonb,`,
		`"code" text NOT NULL`,
	} {
		if !strings.Contains(string(sql), want) {
			t.Errorf("generated SQL lacks %s:\n%s", want, sql)
		}
	}
}

func TestEndToEnd(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS fieldsapp_invoices, cicadel_fieldsapp_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='fieldsapp'")
	}
	cleanup()
	defer cleanup()

	d := migrations.Definition{Name: "fieldsapp", Directory: "migrations"}
	catalog, err := migrations.Load(d)
	if err != nil {
		t.Fatal(err)
	}
	runner := migrations.Runner{DB: pool, Catalog: catalog}
	if err := runner.Apply(ctx, migrations.ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	// The recorded history matches the models: nothing new to generate.
	d.Models = []any{models.Invoice{}}
	d.CustomTypes = map[string]migrations.CustomType{"sku": {Name: "sku", Version: 1, SQL: "text"}}
	if result, err := migrations.Generate(d, migrations.Options{Check: true}); err != nil || result.Changed {
		t.Fatalf("models drifted from recorded history: %+v, %v", result, err)
	}

	discount := fields.MustParseDecimal("1.25")
	parent := fields.NewUUIDv7()
	invoice := models.Invoice{
		ID:       fields.NewUUIDv7(),
		Total:    fields.MustParseDecimal("1234567890.12"),
		Discount: &discount,
		Details:  fields.NewJSON(models.Details{Customer: "Aminath", Lines: []string{"tea", "rice"}}),
		LineIDs:  fields.Int64Array{3, 1, -9223372036854775808},
		Tags:     fields.TextArray{"vip", `quote"d`, "with,comma", "NULL", ""},
		Parent:   &parent,
		Code:     models.SKU("A-123"),
	}
	if err := db.WithContext(ctx).Create(&invoice).Error; err != nil {
		t.Fatal(err)
	}
	// A row relying on database defaults and NULL columns.
	bare := models.Invoice{ID: fields.NewUUID(), Details: fields.NewJSON(models.Details{}), Code: "B-123"}
	if err := db.WithContext(ctx).Omit("Total", "LineIDs").Create(&bare).Error; err != nil {
		t.Fatal(err)
	}

	var got models.Invoice
	if err := db.WithContext(ctx).First(&got, "id = ?", invoice.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ID != invoice.ID || got.Total.String() != "1234567890.12" || got.Discount == nil || got.Discount.String() != "1.25" ||
		!reflect.DeepEqual(got.Details, invoice.Details) || !reflect.DeepEqual(got.LineIDs, invoice.LineIDs) ||
		!reflect.DeepEqual(got.Tags, invoice.Tags) || got.Parent == nil || *got.Parent != parent || got.Extra != nil || got.Code != invoice.Code {
		t.Fatalf("round trip differs:\n got %+v\nwant %+v", got, invoice)
	}
	var defaults models.Invoice
	if err := db.WithContext(ctx).First(&defaults, "id = ?", bare.ID).Error; err != nil {
		t.Fatal(err)
	}
	if defaults.Total.String() != "0.00" || defaults.Discount != nil || defaults.Parent != nil || len(defaults.LineIDs) != 0 || defaults.LineIDs == nil {
		t.Fatalf("defaults: %+v", defaults)
	}

	// Exact decimal arithmetic in PostgreSQL agrees with Decimal.
	var sum fields.Decimal
	if err := db.WithContext(ctx).Raw("SELECT sum(total) FROM fieldsapp_invoices").Scan(&sum).Error; err != nil || !sum.Equal(invoice.Total) {
		t.Fatal(sum, err)
	}
	var contains int64
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM fieldsapp_invoices WHERE line_ids @> ? AND tags @> ? AND details->>'customer' = ?", fields.Int64Array{1}, fields.TextArray{`quote"d`}, "Aminath").Scan(&contains).Error; err != nil || contains != 1 {
		t.Fatal(contains, err)
	}

	// Generated typed queries accept and return the same field types.
	q := query.Use(db)
	found, err := q.Invoice.WithContext(ctx).Where(q.Invoice.ID.Eq(invoice.ID), q.Invoice.Total.Eq(fields.MustParseDecimal("1234567890.120"))).First()
	if err != nil || found.ID != invoice.ID || found.Details.Data.Customer != "Aminath" {
		t.Fatal(found, err)
	}
	if _, err := q.Invoice.WithContext(ctx).Where(q.Invoice.ID.Eq(invoice.ID)).Update(q.Invoice.Total, fields.MustParseDecimal("99.99")); err != nil {
		t.Fatal(err)
	}
	extra := fields.NewJSON(map[string]int{"n": 7})
	if _, err := q.Invoice.WithContext(ctx).Where(q.Invoice.ID.Eq(invoice.ID)).Update(q.Invoice.Extra, extra); err != nil {
		t.Fatal(err)
	}
	updated, err := q.Invoice.WithContext(ctx).Where(q.Invoice.ID.Eq(invoice.ID)).First()
	if err != nil || updated.Total.String() != "99.99" || updated.Extra == nil || updated.Extra.Data["n"] != 7 {
		t.Fatal(updated, err)
	}
	if n, err := q.Invoice.WithContext(ctx).Where(q.Invoice.Parent.IsNull()).Count(); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if found, err := q.Invoice.WithContext(ctx).Where(q.Invoice.Code.Eq(models.SKU("A-123"))).First(); err != nil || found.ID != invoice.ID {
		t.Fatal(found, err)
	}
	// Form binding uses an explicit parser and rejects invalid input before SQL.
	form, err := model.New[models.Invoice](db, model.Config[models.Invoice]{Fields: []model.Field{{Name: "Code", Parse: func(s string) (any, error) { return models.ParseSKU(s) }}}})
	if err != nil {
		t.Fatal(err)
	}
	if e := form.Bind(url.Values{"code": {"bad' OR 1=1"}}).Errors(); len(e) == 0 {
		t.Fatal("invalid SKU accepted by form")
	}
	if e := form.Bind(url.Values{"code": {"A-123"}}).Errors(); len(e) != 0 {
		t.Fatal(e)
	}
	updatedForm, err := form.Bind(url.Values{"code": {"C-123"}}).Update(ctx, bare.ID, func(tx *gorm.DB) *gorm.DB { return tx })
	if err != nil || updatedForm.Code != "C-123" {
		t.Fatal(updatedForm, err)
	}
	var formLoaded models.Invoice
	if err := db.First(&formLoaded, "id = ?", bare.ID).Error; err != nil || formLoaded.Code != "C-123" {
		t.Fatal(formLoaded, err)
	}
	// Fixtures use encoding/json for field values; the display form is String.
	wire, err := json.Marshal(invoice.Code)
	if err != nil || string(wire) != `"A-123"` {
		t.Fatal(string(wire), err)
	}
	var restored models.SKU
	if err := json.Unmarshal(wire, &restored); err != nil || restored.String() != "A-123" {
		t.Fatal(restored, err)
	}
	if err := json.Unmarshal([]byte(`"bad sku"`), &restored); err == nil {
		t.Fatal("invalid fixture value accepted")
	}
}
