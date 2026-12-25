package model

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type compositeFormRow struct {
	Tenant int64  `gorm:"primaryKey;autoIncrement:false"`
	Code   string `gorm:"primaryKey"`
	Title  string
}

func (compositeFormRow) TableName() string { return "db12_form_rows" }

func TestCompositeFormPostgres(t *testing.T) {
	dsn := "postgres://cicadel:cicadel@localhost:5432/cicadel_test?sslmode=disable"
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Skipf("PostgreSQL unavailable: %v", err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { db.Exec(`DROP TABLE IF EXISTS db12_form_rows`); sqlDB.Close() })
	if err := db.Exec(`DROP TABLE IF EXISTS db12_form_rows`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS db12_form_rows (tenant bigint NOT NULL, code text NOT NULL, title text NOT NULL, PRIMARY KEY (tenant, code))`).Error; err != nil {
		t.Fatal(err)
	}
	f, err := New[compositeFormRow](db, Config[compositeFormRow]{Fields: []Field{{Name: "Title", Required: true}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	created, err := f.Bind(url.Values{"title": {"first"}, "tenant": {"999"}}).Create(ctx, compositeFormRow{Tenant: 7, Code: "a"})
	if err != nil || created.Tenant != 7 {
		t.Fatalf("create: %+v %v", created, err)
	}
	if _, err := f.Bind(url.Values{"title": {"second"}}).Update(ctx, map[string]any{"tenant": int64(7)}, func(q *gorm.DB) *gorm.DB { return q }); err == nil || !strings.Contains(err.Error(), "composite primary key") {
		t.Fatalf("missing key: %v", err)
	}
	updated, err := f.Bind(url.Values{"title": {"second"}}).Update(ctx, map[string]any{"tenant": int64(7), "code": "a"}, func(q *gorm.DB) *gorm.DB { return q.Where("tenant = ?", 7) })
	if err != nil || updated.Title != "second" {
		t.Fatalf("update: %+v %v", updated, err)
	}
	var got compositeFormRow
	if err := db.Where("tenant = ? AND code = ?", 7, "a").First(&got).Error; err != nil || got.Title != "second" {
		t.Fatalf("read: %+v %v", got, err)
	}
}
