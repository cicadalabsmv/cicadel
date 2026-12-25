package postgres

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestDatabaseDSN(t *testing.T) {
	for _, dsn := range []string{
		"postgres://user:password@localhost/original?sslmode=disable",
		"postgresql://user:p%40ss@localhost/original?dbname=override&sslmode=disable",
		"host=localhost user=test password='a b' dbname=original sslmode=disable",
	} {
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		isolated, err := pgx.ParseConfig(databaseDSN(cfg, "cicadel_test_abcd"))
		if err != nil {
			t.Fatal(err)
		}
		if isolated.Database != "cicadel_test_abcd" || isolated.Password != cfg.Password || isolated.Host != cfg.Host || isolated.User != cfg.User {
			t.Fatalf("configuration not preserved")
		}
	}
}

func TestQueryRecorderConcurrent(t *testing.T) {
	q := &Queries{}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			q.Trace(context.Background(), time.Now(), func() (string, int64) { return "secret", 1 }, errors.New("secret"))
		})
	}
	wg.Wait()
	q.AssertCount(t, 20)
	q.AssertMax(t, 20)
	snapshot := q.Snapshot()
	snapshot[0].Rows = 100
	if q.Snapshot()[0].Rows != 1 || !q.Snapshot()[0].Failed {
		t.Fatal("snapshot aliases recorder")
	}
	q.Reset()
	q.AssertCount(t, 0)
}

func TestIsolationQueriesAndRollback(t *testing.T) {
	t.Parallel()
	a, b := New(t), New(t)
	if a.Name == b.Name || a.URL == b.URL {
		t.Fatal("database reused")
	}
	if err := a.DB.Exec("CREATE TABLE entries (id integer PRIMARY KEY, title text NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := b.SQL.QueryRow("SELECT to_regclass('entries') IS NOT NULL").Scan(&exists); err != nil || exists {
		t.Fatalf("schema leaked: %v %v", exists, err)
	}
	t.Run("transaction", func(t *testing.T) {
		tx := Transaction(t, a.DB)
		db, q := Capture(tx)
		if err := db.Exec("INSERT INTO entries VALUES (1, 'temporary')").Error; err != nil {
			t.Fatal(err)
		}
		var count int64
		if err := db.Table("entries").Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("row missing: %d %v", count, err)
		}
		q.AssertCount(t, 2)
	})
	var count int
	if err := a.SQL.QueryRow("SELECT count(*) FROM entries").Scan(&count); err != nil || count != 0 {
		t.Fatalf("rollback failed: %d %v", count, err)
	}
}

func TestDatabaseCleanup(t *testing.T) {
	adminDB := New(t)
	var name string
	t.Run("fixture", func(t *testing.T) { name = New(t).Name })
	var exists bool
	if err := adminDB.SQL.QueryRow("SELECT EXISTS (SELECT FROM pg_database WHERE datname=$1)", name).Scan(&exists); err != nil || exists {
		t.Fatalf("database survived cleanup: %v %v", exists, err)
	}
	if !strings.HasPrefix(name, "cicadel_test_") {
		t.Fatal("unexpected fixture name")
	}
}
