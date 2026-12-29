package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// Structured database error kinds returned by Classify and matched with errors.Is.
var (
	ErrInvalidType          = errors.New("database: invalid type")
	ErrUniqueViolation      = errors.New("database: unique violation")
	ErrForeignKeyViolation  = errors.New("database: foreign key violation")
	ErrNotNullViolation     = errors.New("database: not null violation")
	ErrCheckViolation       = errors.New("database: check violation")
	ErrExclusionViolation   = errors.New("database: exclusion violation")
	ErrSerializationFailure = errors.New("database: serialization failure")
	ErrDeadlock             = errors.New("database: deadlock detected")
	ErrLockNotAvailable     = errors.New("database: lock not available")
	ErrTimeout              = errors.New("database: timeout")
	ErrCanceled             = errors.New("database: canceled")
	ErrConnection           = errors.New("database: connection error")
	ErrReadOnly             = errors.New("database is read-only")
)

// Error is a redacted, structured classification of a PostgreSQL, SQLite or GORM error.
// Error messages never include PostgreSQL DETAIL/HINT text or row values.
type Error struct {
	Kind       error
	Code       string
	Schema     string
	Table      string
	Column     string
	Constraint string
	Cause      error
}

func (e *Error) Error() string {
	var b strings.Builder
	if e.Kind != nil {
		b.WriteString(e.Kind.Error())
	} else {
		b.WriteString("database: postgresql error")
	}
	if e.Code != "" {
		fmt.Fprintf(&b, " (%s)", e.Code)
	}
	if e.Table != "" {
		fmt.Fprintf(&b, " on table %q", e.Table)
	}
	if e.Column != "" {
		fmt.Fprintf(&b, " column %q", e.Column)
	}
	if e.Constraint != "" {
		fmt.Fprintf(&b, " constraint %q", e.Constraint)
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.Cause }

func (e *Error) Is(target error) bool {
	return e.Kind != nil && errors.Is(e.Kind, target)
}

// Retryable reports whether the failure is a transient PostgreSQL concurrency
// conflict (serialization failure 40001 or deadlock 40P01) that can be retried
// by re-executing the entire transaction.
func (e *Error) Retryable() bool {
	if e == nil {
		return false
	}
	return errors.Is(e.Kind, ErrSerializationFailure) || errors.Is(e.Kind, ErrDeadlock)
}

// Classify inspects err for PostgreSQL SQLSTATE codes, SQLite errors, GORM constraint
// sentinels, and context cancellation/deadline errors. The returned Error omits
// parameter values and PostgreSQL detail messages so it is safe to log.
func Classify(err error) (*Error, bool) {
	if err == nil {
		return nil, false
	}
	var existing *Error
	if errors.As(err, &existing) {
		return existing, true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr != nil {
		classified := &Error{
			Code:       pgErr.Code,
			Schema:     pgErr.SchemaName,
			Table:      pgErr.TableName,
			Column:     pgErr.ColumnName,
			Constraint: pgErr.ConstraintName,
			Cause:      err,
		}
		switch pgErr.Code {
		case "22P02", "42804", "22001", "22003", "22007", "22008":
			classified.Kind = ErrInvalidType
		case "23505":
			classified.Kind = ErrUniqueViolation
		case "23503", "23001": // foreign_key_violation, restrict_violation
			classified.Kind = ErrForeignKeyViolation
		case "23502":
			classified.Kind = ErrNotNullViolation
		case "23514":
			classified.Kind = ErrCheckViolation
		case "23P01":
			classified.Kind = ErrExclusionViolation
		case "25006":
			classified.Kind = ErrReadOnly
		case "40001":
			classified.Kind = ErrSerializationFailure
		case "40P01":
			classified.Kind = ErrDeadlock
		case "55P03":
			classified.Kind = ErrLockNotAvailable
		case "57014":
			if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(pgErr.Message), "timeout") {
				classified.Kind = ErrTimeout
			} else {
				classified.Kind = ErrCanceled
			}
		default:
			if strings.HasPrefix(pgErr.Code, "08") {
				classified.Kind = ErrConnection
			}
		}
		return classified, true
	}
	if e, ok := sqliteError(err); ok {
		return e, true
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Kind: ErrTimeout, Cause: err}, true
	case errors.Is(err, context.Canceled):
		return &Error{Kind: ErrCanceled, Cause: err}, true
	case errors.Is(err, gorm.ErrDuplicatedKey):
		return &Error{Kind: ErrUniqueViolation, Code: "23505", Cause: err}, true
	case errors.Is(err, gorm.ErrForeignKeyViolated):
		return &Error{Kind: ErrForeignKeyViolation, Code: "23503", Cause: err}, true
	case errors.Is(err, gorm.ErrCheckConstraintViolated):
		return &Error{Kind: ErrCheckViolation, Code: "23514", Cause: err}, true
	default:
		return nil, false
	}
}

// IsRetryable reports whether err is a transient PostgreSQL serialization
// failure or deadlock that can be retried by re-running the transaction.
func IsRetryable(err error) bool {
	classified, ok := Classify(err)
	return ok && classified.Retryable()
}

// RetryOptions configures AtomicRetry. Zero values select safe defaults.
type RetryOptions struct {
	// MaxAttempts is the total number of attempts, including the first.
	// Defaults to 3 and is capped at 10.
	MaxAttempts int
	// BaseDelay is the initial backoff delay before the first retry.
	// Defaults to 10ms.
	BaseDelay time.Duration
	// MaxDelay caps the exponential backoff delay. Defaults to 250ms.
	MaxDelay time.Duration
	// TxOptions are passed to database.Atomic on each attempt.
	TxOptions *sql.TxOptions
	// ShouldRetry overrides retry classification when non-nil. Defaults to IsRetryable.
	ShouldRetry func(error) bool
}

// AtomicRetry executes fn inside database.Atomic, retrying on transient
// PostgreSQL serialization failures and deadlocks with bounded jittered
// exponential backoff. fn must be idempotent with respect to retried attempts
// and must not perform irreversible external side effects directly; register
// post-commit side effects with OnCommit so they run once after the winning
// transaction commits.
//
// AtomicRetry cannot be called inside an existing transaction, because a
// PostgreSQL serialization or deadlock error aborts the entire enclosing
// transaction.
func AtomicRetry(ctx context.Context, db *gorm.DB, opts RetryOptions, fn func(tx *gorm.DB) error) error {
	if db == nil || fn == nil {
		return fmt.Errorf("database: AtomicRetry requires a database and a function")
	}
	if _, inTx := transactionKey(db); inTx {
		return fmt.Errorf("database: AtomicRetry cannot run inside an existing transaction")
	}
	attempts := opts.MaxAttempts
	if attempts <= 0 {
		attempts = 3
	}
	if attempts > 10 {
		attempts = 10
	}
	base := opts.BaseDelay
	if base <= 0 {
		base = 10 * time.Millisecond
	}
	maxDelay := opts.MaxDelay
	if maxDelay <= 0 {
		maxDelay = 250 * time.Millisecond
	}
	if maxDelay < base {
		maxDelay = base
	}
	shouldRetry := opts.ShouldRetry
	if shouldRetry == nil {
		shouldRetry = IsRetryable
	}
	var txOpts []*sql.TxOptions
	if opts.TxOptions != nil {
		txOpts = []*sql.TxOptions{opts.TxOptions}
	}
	var lastErr error
	delay := base
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := Atomic(ctx, db, fn, txOpts...)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt+1 >= attempts || !shouldRetry(err) {
			return err
		}
		wait := delay
		if wait > maxDelay {
			wait = maxDelay
		}
		// Full jitter in [wait/2, wait] reduces retry lockstep under contention.
		half := wait / 2
		if half > 0 {
			wait = half + time.Duration(rand.Int64N(int64(half)+1))
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if delay < maxDelay {
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
	return lastErr
}

// PoolHealth reports physical connection counts and wait statistics for the pool.
type PoolHealth struct {
	MaxOpen           int
	Open              int
	InUse             int
	Idle              int
	WaitCount         int64
	WaitDuration      time.Duration
	MaxIdleClosed     int64
	MaxLifetimeClosed int64
}

// Health pings PostgreSQL using ctx and returns the current pool statistics.
func Health(ctx context.Context, db *gorm.DB) (PoolHealth, error) {
	if db == nil {
		return PoolHealth{}, fmt.Errorf("database: nil database handle")
	}
	pool, err := db.DB()
	if err != nil {
		return PoolHealth{}, err
	}
	if err := pool.PingContext(ctx); err != nil {
		return PoolHealth{}, fmt.Errorf("database health check failed: %w", err)
	}
	stats := pool.Stats()
	if shared := attachedPool(db); shared != nil {
		// SQL adapter connections are short-lived checkouts. Only pgx can
		// report physical connections, including those borrowed directly.
		st := shared.pool.Stat()
		return PoolHealth{
			MaxOpen:           int(st.MaxConns()),
			Open:              int(st.TotalConns()),
			InUse:             int(st.AcquiredConns()),
			Idle:              int(st.IdleConns()),
			WaitCount:         stats.WaitCount + st.EmptyAcquireCount(),
			WaitDuration:      stats.WaitDuration + st.EmptyAcquireWaitTime(),
			MaxIdleClosed:     shared.maxIdleClosed.Load(),
			MaxLifetimeClosed: st.MaxLifetimeDestroyCount(),
		}, nil
	}
	return PoolHealth{
		MaxOpen:           stats.MaxOpenConnections,
		Open:              stats.OpenConnections,
		InUse:             stats.InUse,
		Idle:              stats.Idle,
		WaitCount:         stats.WaitCount,
		WaitDuration:      stats.WaitDuration,
		MaxIdleClosed:     stats.MaxIdleClosed,
		MaxLifetimeClosed: stats.MaxLifetimeClosed,
	}, nil
}

// Close closes the SQL adapter and any shared pgx pool. Release all borrowed
// connections and finish transactions first. A nil db is a no-op.
func Close(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	return pool.Close()
}
