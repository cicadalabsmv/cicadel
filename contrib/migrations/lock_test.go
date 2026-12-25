package migrations

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3/lock"
)

func TestPostgresLockWaiterDoesNotBlockConcurrentIndex(t *testing.T) {
	pool := runnerDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	owner, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	waiter, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	if _, err := owner.ExecContext(ctx, "CREATE TABLE ym_lock_index (id bigint)"); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec("DROP TABLE ym_lock_index")
	if err := acquireMigrationLock(ctx, owner); err != nil {
		t.Fatal(err)
	}
	defer owner.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", lock.DefaultLockID)
	var pid int
	if err := waiter.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	joined := false
	go func() { done <- acquireMigrationLock(ctx, waiter) }()
	defer func() {
		cancel()
		if !joined {
			<-done
		}
		waiter.ExecContext(context.Background(), "SELECT pg_advisory_unlock_all()")
	}()
	// Observe the first attempt rather than relying on a scheduling delay. This
	// accepts either the old blocking SELECT or the new nonblocking SELECT.
	for {
		var query string
		if err := pool.QueryRowContext(ctx, "SELECT query FROM pg_stat_activity WHERE pid=$1", pid).Scan(&query); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(query, "advisory_lock") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	// An expression index must wait for old snapshots. A blocking lock waiter
	// retains one and deadlocks with this statement while owner holds the lock.
	if _, err := owner.ExecContext(ctx, "CREATE INDEX CONCURRENTLY ym_lock_index_expr ON ym_lock_index ((id + 1))"); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", lock.DefaultLockID); err != nil {
		t.Fatal(err)
	}
	err = <-done
	joined = true
	if err != nil {
		t.Fatalf("waiting migration failed: %v", err)
	}
}
