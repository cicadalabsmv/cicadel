package database_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/internal/testenv"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gorm.io/gorm"
)

func TestSharedPool(t *testing.T) {
	s := settings.Defaults()
	s.DatabaseURL = testenv.Require(t, "CICADEL_TEST_DATABASE_URL")
	s.MaxOpenConns, s.MaxIdleConns = 1, 1
	s.ConnMaxLifetime, s.ConnMaxIdleTime = 4*time.Minute, time.Minute
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(db)
	pool, ok := database.Pool(db.WithContext(ctx))
	if !ok {
		t.Fatal("missing pool on session")
	}
	cfg := pool.Config()
	if cfg.MaxConns != 1 || cfg.MaxConnLifetime != s.ConnMaxLifetime || cfg.MaxConnIdleTime != s.ConnMaxIdleTime {
		t.Fatal("pgx limits differ from settings")
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if st := sqlDB.Stats(); st.MaxOpenConnections != 1 || st.Idle != 0 {
		t.Fatalf("SQL adapter stats: %+v", st)
	}
	var pid int32
	if err := db.WithContext(ctx).Raw("SELECT pg_backend_pid()").Scan(&pid).Error; err != nil {
		t.Fatal(err)
	}
	pids, err := database.Query(ctx, db, "SELECT pg_backend_pid() FROM generate_series(1,$1::int)", pgx.RowTo[int32], 2)
	if err != nil || !slices.Equal(pids, []int32{pid, pid}) {
		t.Fatalf("GORM backend %d, native backends %v, err %v", pid, pids, err)
	}
	health, err := database.Health(ctx, db)
	if err != nil || health.MaxOpen != 1 || health.Open != 1 || health.Idle != 1 || health.InUse != 0 {
		t.Fatalf("health: %+v, %v", health, err)
	}
	if err := database.Close(db); err != nil {
		t.Fatal(err)
	}
	if pool.Stat().TotalConns() != 0 || pool.Ping(ctx) == nil || sqlDB.PingContext(ctx) == nil {
		t.Fatal("Close left the shared pool or adapter open")
	}
}

func TestQueryBoundaries(t *testing.T) {
	offline, err := database.Offline()
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(offline)
	ctx := t.Context()
	reject := func(db *gorm.DB) error {
		if _, ok := database.Pool(db); ok {
			return errors.New("unexpected native pool")
		}
		if _, err := database.Query(ctx, db, "SELECT 1", pgx.RowTo[int]); !errors.Is(err, database.ErrNoPool) {
			return errors.New("expected ErrNoPool")
		}
		return nil
	}
	for _, db := range []*gorm.DB{nil, offline} {
		if err := reject(db); err != nil {
			t.Fatal(err)
		}
	}
	f := postgres.New(t)
	if err := reject(f.DB.Session(&gorm.Session{DryRun: true})); err != nil {
		t.Fatal(err)
	}
	if err := f.DB.Transaction(reject); err != nil {
		t.Fatal(err)
	}
	if err := f.DB.Connection(reject); err != nil {
		t.Fatal(err)
	}
	pool, ok := database.Pool(f.DB)
	if !ok {
		t.Fatal("test fixture missing native pool")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := database.Query(cancelled, f.DB, "SELECT 1", pgx.RowTo[int]); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query: %v", err)
	}
	sentinel := errors.New("scan failed")
	_, err = database.Query(ctx, f.DB, "SELECT generate_series(1,100)", func(pgx.CollectableRow) (int, error) {
		return 0, sentinel
	})
	if !errors.Is(err, sentinel) || pool.Stat().AcquiredConns() != 0 {
		t.Fatalf("scan failure: %v, acquired %d", err, pool.Stat().AcquiredConns())
	}
	if err := f.SQL.Close(); err != nil {
		t.Fatal(err)
	}
	if pool.Ping(ctx) == nil {
		t.Fatal("sql.DB.Close left pgxpool open")
	}
}

func TestPoolIdleLimit(t *testing.T) {
	for _, limit := range []int{0, 1} {
		s := settings.Defaults()
		s.DatabaseURL = testenv.Require(t, "CICADEL_TEST_DATABASE_URL")
		s.MaxOpenConns, s.MaxIdleConns = 4, limit
		s.ConnMaxIdleTime = 0
		db, err := database.Open(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close(db)
		pool, ok := database.Pool(db)
		if !ok {
			t.Fatal("missing shared pool")
		}
		var conns []*pgxpool.Conn
		for range s.MaxOpenConns {
			c, err := pool.Acquire(t.Context())
			if err != nil {
				for _, held := range conns {
					held.Release()
				}
				t.Fatal(err)
			}
			conns = append(conns, c)
		}
		var wg sync.WaitGroup
		for _, c := range conns {
			wg.Go(c.Release)
		}
		wg.Wait()
		// pgxpool invokes AfterRelease asynchronously.
		deadline := time.Now().Add(5 * time.Second)
		for {
			st := pool.Stat()
			if st.AcquiredConns() == 0 && int(st.TotalConns()) == limit {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %d idle connections, got %d of %d", limit, st.IdleConns(), st.TotalConns())
			}
			time.Sleep(time.Millisecond)
		}
		health, err := database.Health(t.Context(), db)
		if err != nil || health.MaxIdleClosed < int64(s.MaxOpenConns-limit) {
			t.Fatalf("idle limit %d: health %+v, %v", limit, health, err)
		}
	}
}
