package database_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

type roItem struct {
	ID   int64  `gorm:"primaryKey"`
	Name string `gorm:"not null"`
}

func (roItem) TableName() string { return "cicadel_ro_items" }

func assertReadOnlyBehavior(t *testing.T, db *gorm.DB) {
	t.Helper()

	var items []roItem
	if err := db.Order("id").Find(&items).Error; err != nil {
		t.Fatalf("SELECT failed on read-only db: %v", err)
	}
	if len(items) != 1 || items[0].Name != "seed" {
		t.Fatalf("unexpected SELECT result: %+v", items)
	}

	var rawName string
	if err := db.Raw("SELECT name FROM cicadel_ro_items WHERE id = ?", items[0].ID).Scan(&rawName).Error; err != nil || rawName != "seed" {
		t.Fatalf("Raw SELECT failed on read-only db: name=%q err=%v", rawName, err)
	}

	if err := db.Create(&roItem{Name: "blocked"}).Error; !errors.Is(err, database.ErrReadOnly) {
		t.Fatalf("GORM Create expected ErrReadOnly, got %v", err)
	}
	if err := db.Model(&roItem{}).Where("id = ?", items[0].ID).Update("name", "mutated").Error; !errors.Is(err, database.ErrReadOnly) {
		t.Fatalf("GORM Update expected ErrReadOnly, got %v", err)
	}
	if err := db.Delete(&roItem{}, items[0].ID).Error; !errors.Is(err, database.ErrReadOnly) {
		t.Fatalf("GORM Delete expected ErrReadOnly, got %v", err)
	}
	if err := db.Exec("INSERT INTO cicadel_ro_items(name) VALUES(?)", "raw-blocked").Error; !errors.Is(err, database.ErrReadOnly) {
		t.Fatalf("db.Exec INSERT expected ErrReadOnly, got %v", err)
	}
	if err := db.Exec("UPDATE cicadel_ro_items SET name = ?", "raw-mutated").Error; !errors.Is(err, database.ErrReadOnly) {
		t.Fatalf("db.Exec UPDATE expected ErrReadOnly, got %v", err)
	}
	if err := db.Exec("DELETE FROM cicadel_ro_items").Error; !errors.Is(err, database.ErrReadOnly) {
		t.Fatalf("db.Exec DELETE expected ErrReadOnly, got %v", err)
	}
}

func TestReadOnlySQLiteParity(t *testing.T) {
	ctx := t.Context()
	dbFile := filepath.Join(t.TempDir(), "readonly.sqlite")
	dsn := "sqlite://" + dbFile

	// Seed with read-write Open.
	rwSettings := settings.Defaults()
	rwSettings.DatabaseURL = dsn
	rw, err := database.Open(ctx, rwSettings)
	if err != nil {
		t.Fatalf("Open rw: %v", err)
	}
	t.Cleanup(func() { _ = database.Close(rw) })

	if err := rw.Exec("CREATE TABLE cicadel_ro_items (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL) STRICT").Error; err != nil {
		t.Fatal(err)
	}
	if err := rw.Create(&roItem{Name: "seed"}).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("OpenReadOnly file", func(t *testing.T) {
		ro, err := database.OpenReadOnly(ctx, rwSettings)
		if err != nil {
			t.Fatalf("OpenReadOnly: %v", err)
		}
		t.Cleanup(func() { _ = database.Close(ro) })
		assertReadOnlyBehavior(t, ro)
	})

	t.Run("OpenReadOnly memory", func(t *testing.T) {
		memSettings := settings.Defaults()
		memSettings.DatabaseURL = ":memory:"
		mem, err := database.OpenReadOnly(ctx, memSettings)
		if err != nil {
			t.Fatalf("OpenReadOnly :memory:: %v", err)
		}
		t.Cleanup(func() { _ = database.Close(mem) })
		var one int
		if err := mem.Raw("SELECT 1").Scan(&one).Error; err != nil || one != 1 {
			t.Fatalf("SELECT 1 on read-only :memory:: got %d, %v", one, err)
		}
		if err := mem.Exec("CREATE TABLE nope (id INTEGER PRIMARY KEY)").Error; !errors.Is(err, database.ErrReadOnly) {
			t.Fatalf("expected ErrReadOnly on :memory: DDL, got %v", err)
		}
	})

	t.Run("OpenAliasesReadOnly", func(t *testing.T) {
		s := settings.Defaults()
		s.Debug = true
		s.DatabaseURL = dsn
		aliases, err := database.OpenAliasesReadOnly(ctx, s)
		if err != nil {
			t.Fatalf("OpenAliasesReadOnly: %v", err)
		}
		t.Cleanup(func() { _ = aliases.Close() })
		ro, err := aliases.For("default")
		if err != nil {
			t.Fatal(err)
		}
		assertReadOnlyBehavior(t, ro)
	})

	t.Run("ReadOnlyGuard and cleanup", func(t *testing.T) {
		cleanup, err := database.ReadOnlyGuard(rw)
		if err != nil {
			t.Fatalf("ReadOnlyGuard: %v", err)
		}
		assertReadOnlyBehavior(t, rw)

		// Even direct sql.DB writes are rejected while SQLite query_only is active.
		sqlDB, err := rw.DB()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sqlDB.Exec("INSERT INTO cicadel_ro_items(name) VALUES('bypass')"); err == nil {
			t.Fatal("direct sql.DB write succeeded under ReadOnlyGuard")
		}

		// Attempting to turn off query_only through GORM Exec is blocked.
		if err := rw.Exec("PRAGMA query_only = OFF").Error; !errors.Is(err, database.ErrReadOnly) {
			t.Fatalf("expected ErrReadOnly for PRAGMA query_only = OFF, got %v", err)
		}

		if err := cleanup(); err != nil {
			t.Fatalf("cleanup: %v", err)
		}
		// Calling cleanup twice is idempotent.
		if err := cleanup(); err != nil {
			t.Fatalf("second cleanup: %v", err)
		}

		// Writes work again after cleanup.
		after := roItem{Name: "after-cleanup"}
		if err := rw.Create(&after).Error; err != nil {
			t.Fatalf("Create after cleanup failed: %v", err)
		}
		if err := rw.Delete(&after).Error; err != nil {
			t.Fatalf("Delete after cleanup failed: %v", err)
		}
	})
}

func TestReadOnlyPostgresParity(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set CICADEL_TEST_DATABASE_URL to run PostgreSQL read-only parity tests")
	}
	ctx := t.Context()
	s := settings.Defaults()
	s.DatabaseURL = dsn

	rw, err := database.Open(ctx, s)
	if err != nil {
		t.Fatalf("Open rw: %v", err)
	}
	t.Cleanup(func() { _ = database.Close(rw) })

	if err := rw.Exec("DROP TABLE IF EXISTS cicadel_ro_items").Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Exec("DROP TABLE IF EXISTS cicadel_ro_items").Error })
	if err := rw.Exec("CREATE TABLE cicadel_ro_items (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	if err := rw.Create(&roItem{Name: "seed"}).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("OpenReadOnly", func(t *testing.T) {
		ro, err := database.OpenReadOnly(ctx, s)
		if err != nil {
			t.Fatalf("OpenReadOnly: %v", err)
		}
		t.Cleanup(func() { _ = database.Close(ro) })
		assertReadOnlyBehavior(t, ro)
	})

	t.Run("OpenAliasesReadOnly", func(t *testing.T) {
		sRO := s
		sRO.Debug = true
		aliases, err := database.OpenAliasesReadOnly(ctx, sRO)
		if err != nil {
			t.Fatalf("OpenAliasesReadOnly: %v", err)
		}
		t.Cleanup(func() { _ = aliases.Close() })
		ro, err := aliases.For("default")
		if err != nil {
			t.Fatal(err)
		}
		assertReadOnlyBehavior(t, ro)
	})

	t.Run("ReadOnlyGuard and cleanup", func(t *testing.T) {
		cleanup, err := database.ReadOnlyGuard(rw)
		if err != nil {
			t.Fatalf("ReadOnlyGuard: %v", err)
		}
		assertReadOnlyBehavior(t, rw)

		if err := cleanup(); err != nil {
			t.Fatalf("cleanup: %v", err)
		}
		after := roItem{Name: "after-cleanup"}
		if err := rw.Create(&after).Error; err != nil {
			t.Fatalf("Create after cleanup failed: %v", err)
		}
	})
}
