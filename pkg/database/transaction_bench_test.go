package database_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"runtime"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	pgdialect "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Keep real GORM sessions, unique *sql.Tx keys and savepoint calls, but
// remove network and server time from the tracking benchmark.
type localConnector struct{ driver.Connector }
type localConn struct{ driver.Conn }
type localTx struct{}

func (localConnector) Connect(context.Context) (driver.Conn, error) { return localConn{}, nil }
func (localConn) Begin() (driver.Tx, error)                         { return localTx{}, nil }
func (localConn) Close() error                                      { return nil }
func (localConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (localTx) Commit() error   { return nil }
func (localTx) Rollback() error { return nil }

func localDB(t testing.TB) *gorm.DB {
	t.Helper()
	pool := sql.OpenDB(localConnector{})
	pool.SetMaxIdleConns(runtime.GOMAXPROCS(0))
	t.Cleanup(func() { pool.Close() })
	db, err := gorm.Open(pgdialect.New(pgdialect.Config{Conn: pool}))
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func BenchmarkAtomicTracking(b *testing.B) {
	benchmarkAtomic(b, localDB(b), func(*gorm.DB) error { return nil })
}

func BenchmarkAtomicPostgres(b *testing.B) {
	db := postgres.New(b).DB
	if err := db.Exec("CREATE TABLE bench_writes (value integer)").Error; err != nil {
		b.Fatal(err)
	}
	benchmarkAtomic(b, db, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO bench_writes VALUES (1)").Error
	})
}

func benchmarkAtomic(b *testing.B, db *gorm.DB, work func(*gorm.DB) error) {
	ctx := b.Context()
	withHook := func(tx *gorm.DB) error {
		if err := work(tx); err != nil {
			return err
		}
		return database.OnCommit(tx, func(context.Context) error { return nil })
	}
	for _, tc := range []struct {
		name string
		fn   func(*gorm.DB) error
	}{
		{"NoHook", work},
		{"OnCommit", withHook},
		{"Savepoint", func(tx *gorm.DB) error { return database.Atomic(ctx, tx, withHook) }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if err := database.Atomic(ctx, db, tc.fn); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

func BenchmarkAliasesHealth(b *testing.B) {
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = postgres.New(b).URL
	s.MaxOpenConns, s.MaxIdleConns = 10, 10
	s.Databases = make(map[string]settings.DatabaseAlias)
	for _, name := range []string{"east", "west", "north"} {
		s.Databases[name] = settings.DatabaseAlias{URL: s.DatabaseURL, MaxOpenConns: 10, MaxIdleConns: 10, ConnMaxLifetime: time.Hour}
	}
	ctx := b.Context()
	a, err := database.OpenAliases(ctx, s)
	if err != nil {
		b.Fatal(err)
	}
	defer a.Close()
	check := func() {
		if result, err := a.Health(ctx); err != nil || len(result) != 4 {
			b.Errorf("health = %v, %v", result, err)
		}
	}
	b.Run("SingleCaller", func(b *testing.B) {
		for b.Loop() {
			check()
		}
	})
	b.Run("Parallel", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				check()
			}
		})
	})
}
