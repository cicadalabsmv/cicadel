package database_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

func openSQLite(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close(db) })
	return db
}

func TestSQLiteConnections(t *testing.T) {
	for _, prefix := range []string{":memory:", "sqlite://:memory:", "file:", "sqlite://"} {
		t.Run(prefix, func(t *testing.T) {
			dsn := prefix
			memory := prefix == ":memory:" || prefix == "sqlite://:memory:"
			if !memory {
				dsn += filepath.Join(t.TempDir(), "test.sqlite")
			}
			db := openSQLite(t, dsn)
			pool, _ := db.DB()
			if database.Dialect(db) != "sqlite" || pool.Stats().MaxOpenConnections != 1 {
				t.Fatal(pool.Stats())
			}
			if err := db.Exec("CREATE TABLE test(id INTEGER PRIMARY KEY) STRICT").Error; err != nil {
				t.Fatal(err)
			}
			if !memory {
				pool.SetMaxIdleConns(0)
			}
			for _, pragma := range []string{"foreign_keys", "busy_timeout", "journal_mode"} {
				var got string
				want := map[string]string{"foreign_keys": "1", "busy_timeout": "5000", "journal_mode": "wal"}[pragma]
				if memory && pragma == "journal_mode" {
					want = "memory"
				}
				if err := pool.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
					t.Fatal(pragma, got, err)
				}
			}
			if err := db.Exec("INSERT INTO test VALUES(1)").Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("SELECT pg_advisory_lock(1)").Error; err == nil {
				t.Fatal("advisory lock accepted")
			}
		})
	}
	for _, dsn := range []string{"file:", "sqlite://", "file:db?_pragma=foreign_keys(OFF)", "file:db?_txlock=deferred"} {
		s := settings.Defaults()
		s.DatabaseURL = dsn
		if _, err := database.Open(t.Context(), s); !errors.Is(err, database.ErrInvalidDatabaseURL) {
			t.Fatal(dsn, err)
		}
	}
}

func TestSQLiteBusy(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "busy.sqlite")
	a, b := openSQLite(t, dsn), openSQLite(t, dsn)
	if err := b.Exec("PRAGMA busy_timeout=1").Error; err != nil {
		t.Fatal(err)
	}
	tx := a.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	err := b.Exec("CREATE TABLE busy(id INTEGER PRIMARY KEY) STRICT").Error
	if e, ok := database.Classify(err); !ok || !errors.Is(e, database.ErrLockNotAvailable) {
		t.Fatal(err)
	}
}

func TestSQLitePortableSQL(t *testing.T) {
	db := openSQLite(t, ":memory:")
	for _, query := range []string{"PRAGMA foreign_keys=OFF", "PRAGMA ignore_check_constraints(1)", "SELECT 1 GROUP /* comment */ BY 1", "INSERT OR IGNORE INTO test VALUES(1)"} {
		if err := db.Exec(query).Error; err == nil {
			t.Fatalf("accepted %s", query)
		}
	}
	var valid int
	if err := db.Raw("SELECT cicadel_valid_field('text[]', ?)", "{\"group by\"}").Scan(&valid).Error; err != nil || valid != 1 {
		t.Fatal(valid, err)
	}
	if err := db.Raw("SELECT cicadel_valid_field('bigint[]', '{invalid}')").Scan(&valid).Error; err != nil || valid != 0 {
		t.Fatal(valid, err)
	}
}
