package database_test

import (
	"bytes"
	"database/sql"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/internal/testenv"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

func TestStandaloneWriteRoundTrips(t *testing.T) {
	s := settings.Defaults()
	s.DatabaseURL = testenv.Require(t, "CICADEL_TEST_DATABASE_URL")
	t.Run("defaults", func(t *testing.T) { checkWriteRoundTrips(t, s, 1) })
	s.SkipDefaultTransaction = false
	t.Run("implicit transaction", func(t *testing.T) { checkWriteRoundTrips(t, s, 3) })
}

func checkWriteRoundTrips(t *testing.T, s settings.Settings, want int) {
	t.Helper()
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(db)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if pool.Stats().MaxOpenConnections != 25 || db.PrepareStmt {
		t.Fatal("expected 25 open connections allowed and GORM PrepareStmt disabled")
	}

	// Pin the connection for the temporary table, pgx statement cache and
	// protocol trace. GORM's SQL logger cannot see driver BEGIN and COMMIT.
	err = db.WithContext(t.Context()).Connection(func(conn *gorm.DB) error {
		conn = conn.Session(&gorm.Session{NewDB: true})
		if err := conn.Exec("CREATE TEMP TABLE write_probe (value text)").Error; err != nil {
			return err
		}
		insert := func() error {
			return conn.Table("write_probe").Create(map[string]any{"value": "test"}).Error
		}
		if err := insert(); err != nil { // Warm pgx's statement cache.
			return err
		}
		var trace bytes.Buffer
		raw := conn.Statement.ConnPool.(*sql.Conn)
		if err := raw.Raw(func(driverConn any) error {
			driverConn.(*stdlib.Conn).Conn().PgConn().Frontend().Trace(&trace, pgproto3.TracerOptions{})
			return nil
		}); err != nil {
			return err
		}
		if err := insert(); err != nil {
			return err
		}
		// Each completed protocol exchange ends with ReadyForQuery.
		if got := bytes.Count(trace.Bytes(), []byte("\tReadyForQuery\t")); got != want {
			t.Fatalf("got %d round trips, want %d\n%s", got, want, &trace)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
