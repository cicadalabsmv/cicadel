package main

import (
	"context"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
	"os"
	"testing"
)

type allocationRecord struct {
	ID    int64
	Title string
}

func (allocationRecord) TableName() string { return "cicadel_allocation_records" }
func BenchmarkORM(b *testing.B) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		b.Skip("requires isolated PostgreSQL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, e := database.Open(context.Background(), s)
	if e != nil {
		b.Fatal(e)
	}
	pool, _ := db.DB()
	defer pool.Close()
	db.Exec("DROP TABLE IF EXISTS cicadel_allocation_records")
	defer db.Exec("DROP TABLE IF EXISTS cicadel_allocation_records")
	if e = db.Exec("CREATE TABLE cicadel_allocation_records(id BIGSERIAL PRIMARY KEY,title TEXT NOT NULL)").Error; e != nil {
		b.Fatal(e)
	}
	if e = db.Create(&allocationRecord{Title: "seed"}).Error; e != nil {
		b.Fatal(e)
	}
	b.Run("read", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var item allocationRecord
			if e := db.WithContext(context.Background()).First(&item, 1).Error; e != nil {
				b.Fatal(e)
			}
		}
	})
	b.Run("write", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if e := db.Transaction(func(tx *gorm.DB) error { return tx.Create(&allocationRecord{Title: "write"}).Error }); e != nil {
				b.Fatal(e)
			}
		}
	})
}
