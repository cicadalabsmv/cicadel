package database_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

func TestClassifyUnitAndRedaction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		err       error
		wantKind  error
		wantRetry bool
	}{
		{"unique", &pgconn.PgError{Code: "23505", TableName: "users", ConstraintName: "users_email_key", Detail: "Key (email)=(secret@example.com) already exists."}, database.ErrUniqueViolation, false},
		{"fk", &pgconn.PgError{Code: "23503", TableName: "orders", ConstraintName: "orders_user_id_fkey"}, database.ErrForeignKeyViolation, false},
		{"not_null", &pgconn.PgError{Code: "23502", TableName: "users", ColumnName: "email"}, database.ErrNotNullViolation, false},
		{"check", &pgconn.PgError{Code: "23514", TableName: "items", ConstraintName: "items_price_positive"}, database.ErrCheckViolation, false},
		{"exclusion", &pgconn.PgError{Code: "23P01", TableName: "bookings", ConstraintName: "bookings_no_overlap"}, database.ErrExclusionViolation, false},
		{"serialization", &pgconn.PgError{Code: "40001"}, database.ErrSerializationFailure, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, database.ErrDeadlock, true},
		{"lock_not_available", &pgconn.PgError{Code: "55P03"}, database.ErrLockNotAvailable, false},
		{"statement_timeout", &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}, database.ErrTimeout, false},
		{"query_canceled", &pgconn.PgError{Code: "57014", Message: "canceling statement due to user request"}, database.ErrCanceled, false},
		{"connection", &pgconn.PgError{Code: "08006"}, database.ErrConnection, false},
		{"ctx_deadline", context.DeadlineExceeded, database.ErrTimeout, false},
		{"ctx_cancel", context.Canceled, database.ErrCanceled, false},
		{"gorm_dup", gorm.ErrDuplicatedKey, database.ErrUniqueViolation, false},
		{"gorm_fk", gorm.ErrForeignKeyViolated, database.ErrForeignKeyViolation, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := database.Classify(tc.err)
			if !ok {
				t.Fatalf("expected error to be classified: %v", tc.err)
			}
			if !errors.Is(got, tc.wantKind) {
				t.Fatalf("got kind %v, want %v", got.Kind, tc.wantKind)
			}
			if got.Retryable() != tc.wantRetry || database.IsRetryable(tc.err) != tc.wantRetry {
				t.Fatalf("retryable = %v, want %v", got.Retryable(), tc.wantRetry)
			}
			if strings.Contains(got.Error(), "secret@example.com") {
				t.Fatalf("classified error leaked PostgreSQL detail value: %s", got.Error())
			}
		})
	}
	if _, ok := database.Classify(nil); ok {
		t.Fatal("nil error should not classify")
	}
	if _, ok := database.Classify(errors.New("plain application error")); ok {
		t.Fatal("unclassified error should return false")
	}
}

func TestPostgresErrorsHealthAndAtomicRetry(t *testing.T) {
	t.Parallel()
	fix := postgres.New(t)
	ctx := t.Context()

	health, err := database.Health(ctx, fix.DB)
	if err != nil {
		t.Fatalf("health check: %v", err)
	}
	if health.Open < 1 {
		t.Fatalf("expected at least 1 open connection, got %+v", health)
	}

	if _, err := fix.SQL.ExecContext(ctx, `
		CREATE TABLE pg_err_parents (
			id BIGSERIAL PRIMARY KEY,
			code TEXT NOT NULL UNIQUE
		);
		CREATE TABLE pg_err_children (
			id BIGSERIAL PRIMARY KEY,
			parent_id BIGINT NOT NULL REFERENCES pg_err_parents(id),
			amount INT NOT NULL CHECK (amount > 0)
		);
		CREATE TABLE pg_retry_counters (
			id INT PRIMARY KEY,
			value INT NOT NULL
		);
		INSERT INTO pg_retry_counters (id, value) VALUES (1, 0);
	`); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	// Real PostgreSQL unique violation.
	if err := fix.DB.Exec("INSERT INTO pg_err_parents (code) VALUES (?)", "alpha").Error; err != nil {
		t.Fatal(err)
	}
	dupErr := fix.DB.Exec("INSERT INTO pg_err_parents (code) VALUES (?)", "alpha").Error
	classified, ok := database.Classify(dupErr)
	if !ok || !errors.Is(classified, database.ErrUniqueViolation) {
		t.Fatalf("unique violation classification: ok=%v err=%v", ok, classified)
	}
	if classified.Constraint != "pg_err_parents_code_key" || classified.Table != "pg_err_parents" {
		t.Fatalf("unexpected constraint metadata: %+v", classified)
	}
	if strings.Contains(classified.Error(), "alpha") {
		t.Fatalf("classified error leaked row value: %s", classified.Error())
	}

	// Real PostgreSQL foreign key violation.
	fkErr := fix.DB.Exec("INSERT INTO pg_err_children (parent_id, amount) VALUES (?, ?)", 999999, 10).Error
	if c, ok := database.Classify(fkErr); !ok || !errors.Is(c, database.ErrForeignKeyViolation) || c.Constraint == "" {
		t.Fatalf("fk violation classification: ok=%v err=%v", ok, c)
	}

	// Real PostgreSQL check constraint violation.
	checkErr := fix.DB.Exec("INSERT INTO pg_err_children (parent_id, amount) VALUES (?, ?)", 1, -5).Error
	if c, ok := database.Classify(checkErr); !ok || !errors.Is(c, database.ErrCheckViolation) {
		t.Fatalf("check violation classification: ok=%v err=%v", ok, c)
	}

	// Real PostgreSQL not-null violation.
	nnErr := fix.DB.Exec("INSERT INTO pg_err_parents (code) VALUES (NULL)").Error
	if c, ok := database.Classify(nnErr); !ok || !errors.Is(c, database.ErrNotNullViolation) || c.Column != "code" {
		t.Fatalf("not-null violation classification: ok=%v err=%+v", ok, c)
	}

	// Real PostgreSQL statement_timeout -> ErrTimeout.
	timeoutErr := database.Atomic(ctx, fix.DB, func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL statement_timeout = '30ms'").Error; err != nil {
			return err
		}
		return tx.Exec("SELECT pg_sleep(0.3)").Error
	})
	if c, ok := database.Classify(timeoutErr); !ok || !errors.Is(c, database.ErrTimeout) {
		t.Fatalf("statement_timeout classification: ok=%v err=%v (raw=%v)", ok, c, timeoutErr)
	}

	// AtomicRetry rejects nested transaction usage.
	nestedErr := database.Atomic(ctx, fix.DB, func(tx *gorm.DB) error {
		return database.AtomicRetry(ctx, tx, database.RetryOptions{}, func(inner *gorm.DB) error { return nil })
	})
	if nestedErr == nil {
		t.Fatal("expected AtomicRetry inside existing transaction to fail")
	}

	// Real PostgreSQL SERIALIZABLE contention: two concurrent transactions read
	// then update the same counter row; one hits SQLSTATE 40001 and retries.
	// OnCommit hooks must fire exactly once per logical winner (2 total).
	var commitHooks atomic.Int32
	var totalAttempts atomic.Int32
	start := make(chan struct{})
	var bothRead sync.WaitGroup
	bothRead.Add(2)
	var firstPass atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := database.AtomicRetry(ctx, fix.DB, database.RetryOptions{
				MaxAttempts: 6,
				BaseDelay:   5 * time.Millisecond,
				MaxDelay:    50 * time.Millisecond,
				TxOptions:   &sql.TxOptions{Isolation: sql.LevelSerializable},
			}, func(tx *gorm.DB) error {
				attempt := totalAttempts.Add(1)
				var val int
				if err := tx.Raw("SELECT value FROM pg_retry_counters WHERE id = 1").Scan(&val).Error; err != nil {
					return err
				}
				// Synchronize the initial two attempts so both read value=0 before either updates.
				if firstPass.Add(1) <= 2 {
					bothRead.Done()
					bothRead.Wait()
				}
				if err := database.OnCommit(tx, func(context.Context) error {
					commitHooks.Add(1)
					return nil
				}); err != nil {
					return err
				}
				_ = attempt
				return tx.Exec("UPDATE pg_retry_counters SET value = ? WHERE id = 1", val+1).Error
			})
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("AtomicRetry failed under serializable contention: %v", err)
		}
	}
	var finalVal int
	if err := fix.DB.Raw("SELECT value FROM pg_retry_counters WHERE id = 1").Scan(&finalVal).Error; err != nil {
		t.Fatal(err)
	}
	if finalVal != 2 {
		t.Fatalf("counter value = %d, want 2", finalVal)
	}
	if commitHooks.Load() != 2 {
		t.Fatalf("OnCommit hooks ran %d times, want 2 (retried attempt must not run hooks)", commitHooks.Load())
	}
	if totalAttempts.Load() < 3 {
		t.Fatalf("expected at least 3 attempts (1 serialization retry), got %d", totalAttempts.Load())
	}
}

func FuzzClassify(f *testing.F) {
	f.Add("23505", "users", "email", "users_email_key", "Key (email)=(alice@example.com) already exists.")
	f.Add("40001", "", "", "", "could not serialize access due to concurrent update")
	f.Add("57014", "", "", "", "canceling statement due to statement timeout")
	f.Add("08006", "", "", "", "connection failure")
	f.Add("99999", "t", "c", "k", "sensitive-secret-value")
	f.Fuzz(func(t *testing.T, code, table, column, constraint, detail string) {
		secretDetail := "CICADEL_SECRET_DETAIL_" + detail
		pgErr := &pgconn.PgError{
			Code:           code,
			TableName:      table,
			ColumnName:     column,
			ConstraintName: constraint,
			Detail:         secretDetail,
			Message:        secretDetail,
		}
		classified, ok := database.Classify(pgErr)
		if !ok || classified == nil {
			t.Fatalf("PgError must always classify")
		}
		if !strings.Contains(code, secretDetail) && !strings.Contains(table, secretDetail) && !strings.Contains(column, secretDetail) && !strings.Contains(constraint, secretDetail) {
			if strings.Contains(classified.Error(), secretDetail) {
				t.Fatalf("Error() leaked PgError detail/message %q: %s", secretDetail, classified.Error())
			}
		}
	})
}
