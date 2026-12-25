// Package jobs integrates River with GORM transactions and PostgreSQL workers.
package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"gorm.io/gorm"
	"modernc.org/sqlite"
)

// Migrate is an explicit deployment operation; it is never called by NewProducer.
func Migrate(ctx context.Context, db *sql.DB) error {
	if _, ok := db.Driver().(*sqlite.Driver); ok {
		return fmt.Errorf("River jobs require PostgreSQL")
	}
	m, e := rivermigrate.New(riverdatabasesql.New(db), nil)
	if e != nil {
		return e
	}
	_, e = m.Migrate(ctx, rivermigrate.DirectionUp, nil)
	return e
}
func NewProducer(db *sql.DB) (*river.Client[*sql.Tx], error) {
	if _, ok := db.Driver().(*sqlite.Driver); ok {
		return nil, fmt.Errorf("River jobs require PostgreSQL")
	}
	return river.NewClient(riverdatabasesql.New(db), &river.Config{})
}

// InsertTx must run inside db.Transaction. The job commits or rolls back with
// application data. Prepared-statement wrappers aren't supported by this helper.
func InsertTx(ctx context.Context, client *river.Client[*sql.Tx], tx *gorm.DB, args river.JobArgs, opts *river.InsertOpts) error {
	sqlTx, ok := tx.Statement.ConnPool.(*sql.Tx)
	if !ok {
		return fmt.Errorf("jobs.InsertTx requires an active GORM database/sql transaction")
	}
	_, e := client.InsertTx(ctx, sqlTx, args, opts)
	return e
}

// NewWorker returns River directly so retry, timeout and queue policy remain
// configurable. Start and Stop are owned by the caller; Stop before closing pool.
func NewWorker(pool *pgxpool.Pool, workers *river.Workers, concurrency int) (*river.Client[pgx.Tx], error) {
	if concurrency < 1 || workers == nil {
		return nil, fmt.Errorf("workers and positive concurrency required")
	}
	return river.NewClient(riverpgxv5.New(pool), &river.Config{Workers: workers, Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: concurrency}}})
}
