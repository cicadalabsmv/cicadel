package database_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
)

type note struct {
	ID   int64
	Body string
}

func (note) TableName() string { return "commit_hook_notes" }

func hookDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := postgres.New(t).DB
	if err := db.Exec("CREATE TABLE commit_hook_notes (id BIGSERIAL PRIMARY KEY, body TEXT NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

// recorder collects hook names; hooks append to it from the committing goroutine.
type recorder struct {
	mu    sync.Mutex
	names []string
}

func (r *recorder) hook(name string) func(context.Context) error {
	return func(context.Context) error {
		r.mu.Lock()
		r.names = append(r.names, name)
		r.mu.Unlock()
		return nil
	}
}

func (r *recorder) want(t *testing.T, names ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.names, names) {
		t.Fatalf("hooks ran %q, want %q", r.names, names)
	}
}

func count(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&note{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func mustRegister(t *testing.T, tx *gorm.DB, fn func(context.Context) error) {
	t.Helper()
	if err := database.OnCommit(tx, fn); err != nil {
		t.Fatal(err)
	}
}

func TestOnCommitRunsAfterCommitInOrder(t *testing.T) {
	db := hookDB(t)
	ctx := context.Background()
	var r recorder
	var visible int64 = -1
	err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		if err := tx.Create(&note{Body: "saved"}).Error; err != nil {
			return err
		}
		mustRegister(t, tx, r.hook("first"))
		// Any handle derived from the transaction registers on it.
		mustRegister(t, tx.Session(&gorm.Session{}).WithContext(context.Background()), r.hook("second"))
		mustRegister(t, tx, func(ctx context.Context) error {
			// A new connection sees the committed row: the hook runs after commit.
			visible = count(t, db)
			return nil
		})
		r.want(t)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.want(t, "first", "second")
	if visible != 1 {
		t.Fatalf("hook saw %d committed rows, want 1", visible)
	}
}

func TestOnCommitDiscardedOnRollback(t *testing.T) {
	db := hookDB(t)
	ctx := context.Background()
	var r recorder
	stop := errors.New("stop")
	err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		tx.Create(&note{Body: "discarded"})
		mustRegister(t, tx, r.hook("error"))
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("Atomic returned %v, want %v", err, stop)
	}
	func() {
		defer func() {
			if recover() != "boom" {
				t.Fatal("panic did not propagate")
			}
		}()
		_ = database.Atomic(ctx, db, func(tx *gorm.DB) error {
			tx.Create(&note{Body: "discarded"})
			mustRegister(t, tx, r.hook("panic"))
			panic("boom")
		})
	}()
	// A failed statement aborts the PostgreSQL transaction; commit fails too.
	err = database.Atomic(ctx, db, func(tx *gorm.DB) error {
		mustRegister(t, tx, r.hook("failed statement"))
		tx.Exec("SELECT 1/0")
		return nil
	})
	if err == nil {
		t.Fatal("commit of an aborted transaction succeeded")
	}
	r.want(t)
	if n := count(t, db); n != 0 {
		t.Fatalf("%d rows survived rollback", n)
	}
	// The connection is reusable and later transactions start clean.
	if err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		mustRegister(t, tx, r.hook("clean"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.want(t, "clean")
}

func TestOnCommitSavepoints(t *testing.T) {
	db := hookDB(t)
	ctx := context.Background()
	var r recorder
	inner := errors.New("inner rollback")
	err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		tx.Create(&note{Body: "outer"})
		mustRegister(t, tx, r.hook("outer-before"))
		if err := database.Atomic(ctx, tx, func(tx *gorm.DB) error {
			tx.Create(&note{Body: "released"})
			mustRegister(t, tx, r.hook("released"))
			// A rolled-back savepoint nested in a released one drops only its own hooks.
			err := database.Atomic(ctx, tx, func(tx *gorm.DB) error {
				tx.Create(&note{Body: "rolled back deep"})
				mustRegister(t, tx, r.hook("rolled-back-deep"))
				return inner
			})
			if !errors.Is(err, inner) {
				t.Fatalf("deep savepoint returned %v", err)
			}
			mustRegister(t, tx, r.hook("released-after"))
			return nil
		}); err != nil {
			return err
		}
		err := database.Atomic(ctx, tx, func(tx *gorm.DB) error {
			tx.Create(&note{Body: "released 2"})
			mustRegister(t, tx, r.hook("released-2"))
			return database.Atomic(ctx, tx, func(tx *gorm.DB) error {
				mustRegister(t, tx, r.hook("released-into-released-2"))
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		// Panics roll back only the savepoint when recovered by the caller.
		func() {
			defer func() { _ = recover() }()
			_ = database.Atomic(ctx, tx, func(tx *gorm.DB) error {
				mustRegister(t, tx, r.hook("panicked"))
				panic("savepoint panic")
			})
		}()
		err = database.Atomic(ctx, tx, func(tx *gorm.DB) error {
			mustRegister(t, tx, r.hook("rolled-back-2"))
			return inner
		})
		if !errors.Is(err, inner) {
			t.Fatalf("savepoint returned %v", err)
		}
		mustRegister(t, tx, r.hook("outer-after"))
		r.want(t)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.want(t, "outer-before", "released", "released-after", "released-2", "released-into-released-2", "outer-after")
	var bodies []string
	db.Model(&note{}).Order("id").Pluck("body", &bodies)
	if !slices.Equal(bodies, []string{"outer", "released", "released 2"}) {
		t.Fatalf("committed rows %q", bodies)
	}
}

func TestOnCommitSavepointRollbackDropsInnerHooks(t *testing.T) {
	db := hookDB(t)
	ctx := context.Background()
	var r recorder
	inner := errors.New("inner rollback")
	err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		mustRegister(t, tx, r.hook("outer"))
		if err := database.Atomic(ctx, tx, func(tx *gorm.DB) error {
			tx.Create(&note{Body: "rolled back"})
			mustRegister(t, tx, r.hook("inner"))
			return inner
		}); !errors.Is(err, inner) {
			t.Fatalf("savepoint returned %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.want(t, "outer")
	if n := count(t, db); n != 0 {
		t.Fatalf("savepoint rows survived: %d", n)
	}
	// An outer rollback drops hooks from released savepoints too.
	stop := errors.New("outer rollback")
	err = database.Atomic(ctx, db, func(tx *gorm.DB) error {
		if err := database.Atomic(ctx, tx, func(tx *gorm.DB) error {
			mustRegister(t, tx, r.hook("released-then-outer-rollback"))
			return nil
		}); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	r.want(t, "outer")
}

func TestOnCommitOutsideAtomic(t *testing.T) {
	db := hookDB(t)
	ctx := context.Background()
	ran := false
	mark := func(context.Context) error { ran = true; return nil }
	if err := database.OnCommit(db, mark); !errors.Is(err, database.ErrNoTransaction) {
		t.Fatalf("outside a transaction: %v", err)
	}
	if err := database.OnCommit(nil, mark); !errors.Is(err, database.ErrNoTransaction) {
		t.Fatalf("nil handle: %v", err)
	}
	// A transaction not started by Atomic cannot report its commit.
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := database.OnCommit(tx, mark); !errors.Is(err, database.ErrNoTransaction) {
			t.Fatalf("untracked transaction: %v", err)
		}
		// Atomic nested in it is a plain savepoint and still cannot track hooks.
		return database.Atomic(ctx, tx, func(tx *gorm.DB) error {
			if err := database.OnCommit(tx, mark); !errors.Is(err, database.ErrNoTransaction) {
				t.Fatalf("savepoint in untracked transaction: %v", err)
			}
			return tx.Create(&note{Body: "savepoint"}).Error
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db); n != 1 {
		t.Fatalf("savepoint in untracked transaction wrote %d rows", n)
	}
	var stale *gorm.DB
	err = database.Atomic(ctx, db, func(tx *gorm.DB) error {
		stale = tx
		return database.OnCommit(tx, func(context.Context) error {
			// Registering on the finished transaction fails; hooks start new work.
			if err := database.OnCommit(stale, mark); !errors.Is(err, database.ErrNoTransaction) {
				t.Errorf("committed transaction accepted hook: %v", err)
			}
			return database.Atomic(context.Background(), db, func(tx *gorm.DB) error {
				return tx.Create(&note{Body: "from hook"}).Error
			})
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if ran {
		t.Fatal("rejected hook ran")
	}
	if n := count(t, db); n != 2 {
		t.Fatalf("hook transaction: %d rows", n)
	}
	if err := database.Atomic(ctx, db, nil); err == nil {
		t.Fatal("nil function accepted")
	}
	if err := database.Atomic(ctx, nil, func(*gorm.DB) error { return nil }); err == nil {
		t.Fatal("nil database accepted")
	}
	if err := database.Atomic(ctx, db, func(tx *gorm.DB) error { return database.OnCommit(tx, nil) }); err == nil {
		t.Fatal("nil hook accepted")
	}
}

// Tests replacing slog.Default must not run in parallel.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func TestOnCommitHookFailuresAreLogged(t *testing.T) {
	db := hookDB(t)
	logs := captureLogs(t)
	var r recorder
	err := database.Atomic(context.Background(), db, func(tx *gorm.DB) error {
		tx.Create(&note{Body: "kept"})
		mustRegister(t, tx, r.hook("one"))
		mustRegister(t, tx, func(context.Context) error { return errors.New("mail server unavailable") })
		mustRegister(t, tx, r.hook("two"))
		mustRegister(t, tx, func(context.Context) error { panic("hook panic") })
		mustRegister(t, tx, r.hook("three"))
		return nil
	})
	if err != nil {
		t.Fatalf("hook failures changed the commit result: %v", err)
	}
	r.want(t, "one", "two", "three")
	if n := count(t, db); n != 1 {
		t.Fatalf("hook failure undid the commit: %d rows", n)
	}
	out := logs.String()
	for _, want := range []string{"level=ERROR", "post-commit hook failed", "hook=1", "mail server unavailable", "hook=3", "panic: hook panic"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q:\n%s", want, out)
		}
	}
}

type ctxKey struct{}

func TestOnCommitContext(t *testing.T) {
	db := hookDB(t)
	var r recorder
	// Cancellation before commit rolls back and drops hooks.
	ctx, cancel := context.WithCancel(context.Background())
	err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		if err := tx.Create(&note{Body: "cancelled"}).Error; err != nil {
			return err
		}
		mustRegister(t, tx, r.hook("cancelled"))
		cancel()
		return nil
	})
	if err == nil {
		t.Fatal("transaction committed after its context was cancelled")
	}
	r.want(t)
	if n := count(t, db); n != 0 {
		t.Fatalf("cancelled transaction wrote %d rows", n)
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if err := database.Atomic(cancelled, db, func(tx *gorm.DB) error {
		return database.OnCommit(tx, r.hook("never begun"))
	}); err == nil {
		t.Fatal("transaction began with a cancelled context")
	}
	r.want(t)

	// After commit, hooks keep context values but ignore the caller's cancellation.
	ctx, cancel = context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "request-7"))
	defer cancel()
	var seen []string
	err = database.Atomic(ctx, db, func(tx *gorm.DB) error {
		mustRegister(t, tx, func(context.Context) error { cancel(); return nil })
		mustRegister(t, tx, func(hookCtx context.Context) error {
			seen = append(seen, fmt.Sprint(hookCtx.Value(ctxKey{}), " ", hookCtx.Err()))
			return nil
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []string{"request-7 <nil>"}) {
		t.Fatalf("hook context: %q", seen)
	}
}

func TestOnCommitConcurrentTransactionsAreIndependent(t *testing.T) {
	db := hookDB(t)
	const workers = 16
	var wg sync.WaitGroup
	results := make([][]string, workers)
	stop := errors.New("rollback")
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var r recorder
			err := database.Atomic(context.Background(), db, func(tx *gorm.DB) error {
				for j := range 3 {
					if err := database.OnCommit(tx, r.hook(fmt.Sprintf("%d-%d", i, j))); err != nil {
						return err
					}
				}
				if err := tx.Create(&note{Body: fmt.Sprint(i)}).Error; err != nil {
					return err
				}
				if i%2 == 1 {
					return stop
				}
				return nil
			})
			if err != nil && !errors.Is(err, stop) {
				t.Error(err)
			}
			results[i] = r.names
		}()
	}
	wg.Wait()
	for i, got := range results {
		var want []string
		if i%2 == 0 {
			want = []string{fmt.Sprintf("%d-0", i), fmt.Sprintf("%d-1", i), fmt.Sprintf("%d-2", i)}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("worker %d ran %q, want %q", i, got, want)
		}
	}
	if n := count(t, db); n != workers/2 {
		t.Fatalf("%d rows committed, want %d", n, workers/2)
	}
}

// A custom GORM pool may wrap the SQL transaction in its own committer.
type wrappedPool struct{ gorm.ConnPool }
type wrappedTx struct{ *sql.Tx }

func (p wrappedPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.ConnPool.(gorm.TxBeginner).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &wrappedTx{tx}, nil
}

func TestOnCommitCustomPools(t *testing.T) {
	db := localDB(t)
	db.Statement.ConnPool = wrappedPool{db.Statement.ConnPool}
	var r recorder
	if err := database.Atomic(t.Context(), db, func(tx *gorm.DB) error {
		mustRegister(t, tx, r.hook("outer"))
		return database.Atomic(t.Context(), tx, func(nested *gorm.DB) error {
			return database.OnCommit(nested, r.hook("nested"))
		})
	}); err != nil {
		t.Fatal(err)
	}
	r.want(t, "outer", "nested")

	// Even statically comparable types can hold unhashable interface values.
	for _, pool := range []gorm.ConnPool{
		(*sql.Tx)(nil), (*gorm.PreparedStmtTX)(nil), (*wrappedTx)(nil),
		struct {
			*sql.Tx
			tags []string
		}{},
		struct {
			*sql.Tx
			tag any
		}{tag: []string{"invalid"}},
	} {
		db.Statement.ConnPool = pool
		if err := database.OnCommit(db, r.hook("invalid")); !errors.Is(err, database.ErrNoTransaction) {
			t.Errorf("OnCommit(%T) = %v", pool, err)
		}
	}
}

func TestConcurrentAtomicSavepoints(t *testing.T) {
	db := localDB(t)
	for i := range 64 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var r recorder
			stop := errors.New("rollback")
			var stale *gorm.DB
			err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
				stale = tx
				// Roll back a released inner savepoint before the first
				// surviving hook, then reuse the same transaction.
				err := database.Atomic(ctx, tx, func(inner *gorm.DB) error {
					if err := database.Atomic(ctx, inner, func(deep *gorm.DB) error {
						return database.OnCommit(deep, r.hook("discard"))
					}); err != nil {
						return err
					}
					return stop
				})
				if !errors.Is(err, stop) {
					t.Fatalf("savepoint returned %v", err)
				}
				mustRegister(t, tx, r.hook("before"))
				func() {
					defer func() {
						if recover() != stop {
							t.Fatal("missing savepoint panic")
						}
					}()
					_ = database.Atomic(ctx, tx, func(inner *gorm.DB) error {
						mustRegister(t, inner, r.hook("panic"))
						panic(stop)
					})
				}()
				if err := database.Atomic(ctx, tx, func(inner *gorm.DB) error {
					return database.OnCommit(inner, r.hook("after"))
				}); err != nil {
					return err
				}
				if i%2 == 0 {
					return stop
				}
				return nil
			})
			if i%2 == 0 {
				if !errors.Is(err, stop) {
					t.Fatalf("rollback returned %v", err)
				}
				r.want(t)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				r.want(t, "before", "after")
			}
			if err := database.OnCommit(stale, r.hook("late")); !errors.Is(err, database.ErrNoTransaction) {
				t.Fatalf("stale transaction accepted hook: %v", err)
			}
		})
	}
}

func TestOnCommitConcurrentRegistrationAtCommit(t *testing.T) {
	db := localDB(t)
	var wg sync.WaitGroup
	var accepted, ran atomic.Int32
	register := func(tx *gorm.DB) {
		err := database.OnCommit(tx, func(context.Context) error {
			ran.Add(1)
			return nil
		})
		if err == nil {
			accepted.Add(1)
		} else if !errors.Is(err, database.ErrNoTransaction) {
			t.Error(err)
		}
	}
	err := database.Atomic(t.Context(), db, func(tx *gorm.DB) error {
		for range 32 {
			wg.Go(func() { register(tx) })
		}
		wg.Wait()
		if accepted.Load() != 32 || ran.Load() != 0 {
			t.Fatalf("before commit: accepted %d, ran %d", accepted.Load(), ran.Load())
		}
		// Registrations racing with callback exit must either run once
		// or receive ErrNoTransaction.
		for range 32 {
			wg.Go(func() { register(tx) })
		}
		return nil
	})
	wg.Wait()
	if err != nil || accepted.Load() != ran.Load() {
		t.Fatalf("commit: accepted %d, ran %d, err %v", accepted.Load(), ran.Load(), err)
	}
}
