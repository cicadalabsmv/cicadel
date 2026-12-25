// Package postgres creates disposable PostgreSQL databases for application tests.
// It never migrates or truncates the administrator connection's database.
// For a database that already has an app's recorded schema, use
// apptest.MigratedDB, or apply migrations to a Database with apptest.Migrate.
package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/internal/testenv"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

// Database owns a newly created database. URL is suitable for other connections
// (sessions, workers, migrations); all must close before this fixture's cleanup.
// The administrator needs CREATEDB. Use a dedicated local/CI PostgreSQL server.
type Database struct {
	DB   *gorm.DB
	SQL  *sql.DB
	URL  string
	Name string
}

// New reads only CICADEL_TEST_DATABASE_URL, creates a random database from
// template0, and drops that database on cleanup, including failed tests. Missing
// configuration skips unless CICADEL_TEST_REQUIRE_INTEGRATION=1. No migrations or
// schema synchronization are implicit: apply the application's real migrations.
func New(t testing.TB) *Database {
	t.Helper()
	admin, cfg := openAdmin(t)
	return createDatabase(t, admin, cfg)
}

// Alias fixtures share a single administrator pool for the lifetime of
// the test. Each application database still gets its own pool and cleanup.
func openAdmin(t testing.TB) (*sql.DB, *pgx.ConnConfig) {
	t.Helper()
	dsn := testenv.Require(t, "CICADEL_TEST_DATABASE_URL")
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse CICADEL_TEST_DATABASE_URL: invalid PostgreSQL configuration")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Errorf("close PostgreSQL administrator: %v", err)
		}
	})
	return admin, cfg
}

func createDatabase(t testing.TB, admin *sql.DB, cfg *pgx.ConnConfig) *Database {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatalf("generate test database name: %v", err)
	}
	name := "cicadel_test_" + hex.EncodeToString(random[:])
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+quoted+" TEMPLATE template0"); err != nil {
		t.Fatalf("create isolated PostgreSQL database (test server requires CREATEDB): %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated database %s: %v", name, err)
		}
	})
	// Build a connection string from the parsed configuration, retaining keyword
	// DSNs, SSL options, and escaped credentials without string replacement.
	// ConnString returns the original string, so append a libpq dbname override.
	isolatedDSN := databaseDSN(cfg, name)
	s := settings.Defaults()
	s.DatabaseURL = isolatedDSN
	s.MaxOpenConns, s.MaxIdleConns = 5, 5
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatalf("open isolated PostgreSQL database: %v", err)
	}
	t.Cleanup(func() {
		if err := database.Close(db); err != nil {
			t.Errorf("close isolated PostgreSQL pool: %v", err)
		}
	})
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	return &Database{DB: db, SQL: pool, URL: isolatedDSN, Name: name}
}

// Transaction returns a transaction rolled back after the test. Inject it into
// code under test. Code opening another connection will not share this transaction;
// use a separate Database for commit, worker, or multi-connection tests.
func Transaction(t testing.TB, db *gorm.DB) *gorm.DB {
	t.Helper()
	// database/sql cancels transactions when their Begin context ends. Keep that
	// lifetime separate because Go cancels t.Context before running cleanups.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)
	tx := db.WithContext(ctx).Begin()
	if tx.Error != nil {
		t.Fatalf("begin test transaction: %v", tx.Error)
	}
	t.Cleanup(func() {
		// A canceled test context must not prevent database/sql's rollback.
		err := tx.Rollback().Error
		if err != nil && err != sql.ErrTxDone {
			t.Errorf("rollback test transaction: %v", err)
		}
	})
	return tx.WithContext(t.Context())
}
