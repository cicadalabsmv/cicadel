package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"reflect"
	"runtime/debug"
	"sync"

	"gorm.io/gorm"
)

// ErrNoTransaction reports an OnCommit call made outside a transaction started
// by Atomic. Hooks are never run immediately: an untracked transaction (for
// example one from db.Begin or a raw db.Transaction) cannot report its commit.
var ErrNoTransaction = errors.New("database: OnCommit requires a transaction started by database.Atomic")

// Sessions derived from a transaction share its ConnPool. A present key
// with a nil slice tracks an Atomic that hasn't registered any hooks yet.
// A shard lock covers lookup and mutation together, so late registrations
// cannot race with detaching the hooks before commit.
type hookShard struct {
	sync.Mutex
	hooks map[any][]func(context.Context) error
	_     [128]byte // Keep adjacent locks on separate cache lines.
}

var (
	hookSeed = maphash.MakeSeed()
	active   [64]hookShard
)

func shardFor(key any) *hookShard {
	return &active[maphash.Comparable(hookSeed, key)%uint64(len(active))]
}

func (s *hookShard) start(key any) {
	s.Lock()
	if s.hooks == nil {
		s.hooks = make(map[any][]func(context.Context) error)
	}
	s.hooks[key] = nil
	s.Unlock()
}

func (s *hookShard) finish(key any) []func(context.Context) error {
	s.Lock()
	hooks := s.hooks[key]
	delete(s.hooks, key)
	s.Unlock()
	return hooks
}

// Savepoints are nested in the callback stack. A release leaves the hook
// sequence intact. A rollback drops everything registered since entry.
func (s *hookShard) savepoint(key any) (int, bool) {
	s.Lock()
	hooks, tracked := s.hooks[key]
	s.Unlock()
	return len(hooks), tracked
}

func (s *hookShard) rollbackTo(key any, offset int) {
	s.Lock()
	if hooks := s.hooks[key]; len(hooks) > offset {
		clear(hooks[offset:])
		s.hooks[key] = hooks[:offset]
	}
	s.Unlock()
}

// transactionKey returns the connection identifying db's transaction.
func transactionKey(db *gorm.DB) (any, bool) {
	if db == nil || db.Statement == nil {
		return nil, false
	}
	switch pool := db.Statement.ConnPool.(type) {
	case *sql.Tx:
		return pool, pool != nil
	case *gorm.PreparedStmtTX:
		return pool, pool != nil
	case gorm.TxCommitter:
		// Check the value too: a comparable struct may contain an
		// interface holding a slice, which would panic when hashed.
		v := reflect.ValueOf(pool)
		return pool, v.Comparable() && (v.Kind() != reflect.Pointer || !v.IsNil())
	default:
		return nil, false
	}
}

// Atomic runs fn in a transaction and is the canonical way to start one when
// work must happen after commit. Called with a database handle it begins a
// transaction (opts apply); called with a transaction from an enclosing
// Atomic it creates a savepoint, so fn's writes and hooks roll back alone when
// fn returns an error or panics. fn must use tx for all database work.
//
// After the outermost transaction commits, hooks registered with OnCommit run
// in registration order, then Atomic returns nil. If fn returns an error,
// panics, or the commit fails (including through ctx cancellation), nothing
// commits, no hook runs and the error or panic propagates.
//
// Hooks receive context.WithoutCancel(ctx): request values remain, but a
// client disconnecting after commit does not cancel them. Hooks needing a
// deadline should set one. A hook error or panic cannot undo the commit: it is
// logged with slog.Default at error level, later hooks still run, and Atomic
// still returns nil.
func Atomic(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error, opts ...*sql.TxOptions) error {
	if db == nil || fn == nil {
		return fmt.Errorf("database: Atomic requires a database and a function")
	}
	if key, ok := transactionKey(db); ok {
		// Without a savepoint, hooks stand or fall with the enclosing
		// transaction even if the inner callback returns an error.
		if db.DisableNestedTransaction {
			return db.WithContext(ctx).Transaction(fn)
		}
		shard := shardFor(key)
		offset, tracked := shard.savepoint(key)
		if !tracked {
			return db.WithContext(ctx).Transaction(fn)
		}
		released := false
		defer func() {
			if !released {
				shard.rollbackTo(key, offset)
			}
		}()
		err := db.WithContext(ctx).Transaction(fn)
		released = err == nil
		return err
	}
	var hooks []func(context.Context) error
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		key, ok := transactionKey(tx)
		if !ok {
			return fmt.Errorf("database: transaction connection cannot track commit hooks")
		}
		shard := shardFor(key)
		shard.start(key)
		defer func() { hooks = shard.finish(key) }()
		return fn(tx)
	}, opts...)
	if err == nil && len(hooks) > 0 {
		runHooks(context.WithoutCancel(ctx), hooks)
	}
	return err
}

// OnCommit registers fn to run after the outermost Atomic transaction that
// owns tx commits. A hook registered inside a savepoint is discarded if that
// savepoint rolls back. Outside an Atomic transaction it returns
// ErrNoTransaction and does not run fn. Hooks run after the connection is
// released, so they must not use tx; start a new Atomic for further writes.
func OnCommit(tx *gorm.DB, fn func(context.Context) error) error {
	if fn == nil {
		return fmt.Errorf("database: OnCommit requires a function")
	}
	key, ok := transactionKey(tx)
	if !ok {
		return ErrNoTransaction
	}
	shard := shardFor(key)
	shard.Lock()
	defer shard.Unlock()
	hooks, tracked := shard.hooks[key]
	if !tracked {
		return ErrNoTransaction
	}
	shard.hooks[key] = append(hooks, fn)
	return nil
}

func runHooks(ctx context.Context, hooks []func(context.Context) error) {
	for i, hook := range hooks {
		if err := runHook(ctx, hook); err != nil {
			slog.Default().ErrorContext(ctx, "database: post-commit hook failed; the transaction remains committed", "hook", i, "error", err)
		}
	}
}

func runHook(ctx context.Context, hook func(context.Context) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return hook(ctx)
}
