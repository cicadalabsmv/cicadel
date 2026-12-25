package apptest

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	"gorm.io/gorm"
)

// Enqueued returns the jobs of T's kind waiting to run (available, scheduled,
// retryable or pending), oldest first, with decoded arguments. db may be a
// test database or a transaction from postgres.Transaction; jobs enqueued in
// that uncommitted transaction are included. The database needs River's
// schema: run the project's migrate command, or jobs.Migrate, first.
func Enqueued[T river.JobArgs](t testing.TB, db *gorm.DB) []*river.Job[T] {
	t.Helper()
	var kind T
	client, err := river.NewClient(riverdatabasesql.New(nil), &river.Config{})
	if err != nil {
		t.Fatalf("create job inspector: %v", err)
	}
	params := river.NewJobListParams().Kinds(kind.Kind()).First(10_000).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable, rivertype.JobStatePending)
	var rows []*rivertype.JobRow
	err = db.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		sqlTx, ok := tx.Statement.ConnPool.(*sql.Tx)
		if !ok {
			return gorm.ErrInvalidTransaction
		}
		result, err := client.JobListTx(t.Context(), sqlTx, params)
		if result != nil {
			rows = result.Jobs
		}
		return err
	})
	if err != nil {
		t.Fatalf("list enqueued %s jobs: %v", kind.Kind(), err)
	}
	out := make([]*river.Job[T], 0, len(rows))
	for _, row := range rows {
		job := &river.Job[T]{JobRow: row}
		if err := json.Unmarshal(row.EncodedArgs, &job.Args); err != nil {
			t.Fatalf("decode %s job %d: %v", kind.Kind(), row.ID, err)
		}
		out = append(out, job)
	}
	return out
}

// RunWorkers works every job that is available now in app's queues with the
// installed apps' workers, then stops, and returns one event per job:
// completed, failed, cancelled or snoozed. Jobs those jobs enqueue are not
// waited for; call RunWorkers again. Periodic jobs are not scheduled. options
// may set Report to observe failures; other fields default as in the worker
// command. databaseURL is the test database's URL (postgres.Database.URL)
// and must see committed jobs, so do not enqueue in a rolled-back test
// transaction.
func RunWorkers(t testing.TB, app *cicadel.Application, databaseURL string, options jobs.Options) []*river.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if options.Logger == nil {
		options.Logger = slog.New(slog.DiscardHandler)
	}
	config, err := app.WorkerConfig(options)
	if err != nil {
		t.Fatalf("configure job workers: %v", err)
	}
	config.PeriodicJobs = nil
	config.TestOnly = true
	config.FetchCooldown = 10 * time.Millisecond
	config.FetchPollInterval = 50 * time.Millisecond
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal("open job worker pool: invalid database URL")
	}
	defer pool.Close()
	queues := make([]string, 0, len(config.Queues))
	for name := range config.Queues {
		queues = append(queues, name)
	}
	slices.Sort(queues)
	var pending int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM river_job WHERE state = 'available' AND scheduled_at <= now() AND queue = ANY($1)", queues).Scan(&pending); err != nil {
		t.Fatalf("count available jobs: %v", err)
	}
	if pending == 0 {
		return nil
	}
	client, err := river.NewClient(riverpgxv5.New(pool), config)
	if err != nil {
		t.Fatalf("create job worker: %v", err)
	}
	events, unsubscribe := client.Subscribe(river.EventKindJobCompleted, river.EventKindJobFailed, river.EventKindJobCancelled, river.EventKindJobSnoozed)
	defer unsubscribe()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("start job worker: %v", err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := client.Stop(stop); err != nil {
			t.Errorf("stop job worker: %v", err)
		}
	}()
	out := make([]*river.Event, 0, pending)
	for len(out) < pending {
		select {
		case event := <-events:
			out = append(out, event)
		case <-ctx.Done():
			t.Fatalf("worked %d of %d available jobs before the deadline", len(out), pending)
		}
	}
	return out
}
