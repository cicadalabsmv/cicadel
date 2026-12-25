package postgres_test

import (
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
)

func TestTransactionSavepointAndQueryDiagnostics(t *testing.T) {
	t.Parallel()
	fix := postgres.New(t)
	ctx := t.Context()
	if _, err := fix.SQL.ExecContext(ctx, `CREATE TABLE tx_notes (id BIGSERIAL PRIMARY KEY, title TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	tx := postgres.Transaction(t, fix.DB)
	captured, queries := postgres.Capture(tx)

	if err := captured.Exec("INSERT INTO tx_notes (title) VALUES (?)", "outer").Error; err != nil {
		t.Fatal(err)
	}
	// Nested savepoint inside postgres.Transaction rolls back independently.
	_ = database.Atomic(ctx, captured, func(inner *gorm.DB) error {
		if err := inner.Exec("INSERT INTO tx_notes (title) VALUES (?)", "rolled-back").Error; err != nil {
			return err
		}
		return gorm.ErrInvalidTransaction
	})

	var count int64
	if err := captured.Raw("SELECT count(*) FROM tx_notes").Scan(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("count inside transaction = %d, want 1", count)
	}
	queries.AssertNoFailures(t)
	if queries.TotalDuration() <= 0 {
		t.Fatalf("expected positive TotalDuration, got %v", queries.TotalDuration())
	}
	if slow := queries.SlowQueries(0); len(slow) == 0 {
		t.Fatalf("expected SlowQueries(0) to include recorded queries")
	}

	// Independent connection must not see uncommitted transaction data.
	var outside int64
	if err := fix.DB.Raw("SELECT count(*) FROM tx_notes").Scan(&outside).Error; err != nil {
		t.Fatal(err)
	}
	if outside != 0 {
		t.Fatalf("uncommitted transaction leaked %d rows", outside)
	}
	_ = time.Nanosecond
}
