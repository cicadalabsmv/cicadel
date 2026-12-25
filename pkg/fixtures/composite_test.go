package fixtures_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/fixtures"
)

type compositeFixtureRow struct {
	Tenant int64  `gorm:"primaryKey;autoIncrement:false"`
	Code   string `gorm:"primaryKey"`
	Title  string
	Detail string
}

func (compositeFixtureRow) TableName() string           { return "db12_fixture_rows" }
func (compositeFixtureRow) NaturalKeyColumns() []string { return []string{"title"} }

func TestCompositeFixturesParity(t *testing.T) {
	p := apptest.NewDatabase(t)
	if err := p.DB.Exec(`CREATE TABLE db12_fixture_rows (tenant bigint NOT NULL, code text NOT NULL, title text NOT NULL, detail text, PRIMARY KEY(tenant,code))`).Error; err != nil {
		t.Fatal(err)
	}
	models, err := cicadel.ModelRegistry([]cicadel.App{{Name: "db12", Models: []cicadel.Model{cicadel.ModelOf[compositeFixtureRow]("row", "db12_fixture_rows")}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.DB.Create(&compositeFixtureRow{Tenant: 2, Code: "b", Title: "first"}).Error; err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := fixtures.Dump(t.Context(), p.DB, models, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"pk":[2,"b"]`) {
		t.Fatal(out.String())
	}
	content := strings.Replace(out.String(), `"first"`, `"second"`, 1)
	if n, err := fixtures.Load(t.Context(), p.DB, models, fixtures.Fixture{Name: "composite.json", Data: []byte(content)}); err != nil || n != 1 {
		t.Fatalf("load %d: %v", n, err)
	}
	var got compositeFixtureRow
	if err := p.DB.Where("tenant = ? AND code = ?", 2, "b").First(&got).Error; err != nil || got.Title != "second" {
		t.Fatalf("row %+v: %v", got, err)
	}
}

func TestCompositeNaturalKeyFixturesParity(t *testing.T) {
	p := apptest.NewDatabase(t)
	if err := p.DB.Exec(`CREATE TABLE db12_fixture_rows (tenant bigint NOT NULL, code text NOT NULL, title text NOT NULL UNIQUE, detail text, PRIMARY KEY(tenant,code))`).Error; err != nil {
		t.Fatal(err)
	}
	models, err := cicadel.ModelRegistry([]cicadel.App{{Name: "db12", Models: []cicadel.Model{cicadel.ModelOf[compositeFixtureRow]("row", "db12_fixture_rows")}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.DB.Create(&compositeFixtureRow{Tenant: 2, Code: "b", Title: "natural", Detail: "first"}).Error; err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := fixtures.DumpWithOptions(t.Context(), p.DB, models, &out, fixtures.DumpOptions{NaturalKeys: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"natural_key":["natural"]`) || strings.Contains(out.String(), `"pk":`) {
		t.Fatal(out.String())
	}
	updated := strings.Replace(out.String(), `"detail":"first"`, `"detail":"second"`, 1)
	if n, err := fixtures.Load(t.Context(), p.DB, models, fixtures.Fixture{Name: "natural.json", Data: []byte(updated)}); err != nil || n != 1 {
		t.Fatalf("load %d: %v", n, err)
	}
	var count int64
	if err := p.DB.Model(&compositeFixtureRow{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("duplicate natural row: %d %v", count, err)
	}
	var got compositeFixtureRow
	if err := p.DB.First(&got, "tenant = ? AND code = ?", 2, "b").Error; err != nil || got.Detail != "second" {
		t.Fatalf("natural update: %+v %v", got, err)
	}
}
