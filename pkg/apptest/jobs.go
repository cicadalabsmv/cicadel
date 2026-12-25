package apptest

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"
)

// waitingJobStates are the states a job is in after jobs.InsertTx commits and
// before a worker finishes it.
var waitingJobStates = []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable}

// EnqueuedJobs returns the River jobs of T's kind that are waiting to run
// (available, scheduled or retryable), oldest first, with decoded arguments.
// db is the database the application enqueues into with jobs.InsertTx; River's
// tables must exist (jobs.Migrate). Jobs in a rolled-back transaction are absent.
func EnqueuedJobs[T river.JobArgs](t testing.TB, db *sql.DB) []*river.Job[T] {
	t.Helper()
	rows := waitingJobs[T](t, db)
	result := make([]*river.Job[T], 0, len(rows))
	for _, row := range rows {
		var args T
		if err := json.Unmarshal(row.EncodedArgs, &args); err != nil {
			t.Fatalf("decode %s job %d arguments: %v", row.Kind, row.ID, err)
		}
		result = append(result, &river.Job[T]{JobRow: row, Args: args})
	}
	return result
}

// RunJobs works every waiting job of T's kind once, synchronously and oldest
// first, with worker. Scheduled jobs run immediately. Each job runs through
// River's executor (middleware, timeouts, snooze and cancel) and its new state
// commits in its own transaction, so the worker sees the application's committed
// data. A worker error is reported with t.Errorf and leaves that job waiting
// for a retry; jobs enqueued while running wait for the next call. It returns
// the job rows after work. Do not run a real River worker on the same database.
func RunJobs[T river.JobArgs](t testing.TB, db *sql.DB, worker river.Worker[T]) []*rivertype.JobRow {
	t.Helper()
	runner := rivertest.NewWorker(t, riverdatabasesql.New(db), &river.Config{}, worker)
	rows := waitingJobs[T](t, db)
	result := make([]*rivertype.JobRow, 0, len(rows))
	for _, row := range rows {
		result = append(result, runJob(t, db, runner, row))
	}
	return result
}

func runJob[T river.JobArgs](t testing.TB, db *sql.DB, runner *rivertest.Worker[T, *sql.Tx], row *rivertype.JobRow) *rivertype.JobRow {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin job transaction: %v", err)
	}
	defer tx.Rollback() // releases the connection if WorkJob stops the test
	work, workErr := runner.WorkJob(t.Context(), t, tx, row)
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit %s job %d: %v", row.Kind, row.ID, err)
	}
	if workErr != nil {
		t.Errorf("%s job %d failed: %v", row.Kind, row.ID, workErr)
	}
	return work.Job
}

func waitingJobs[T river.JobArgs](t testing.TB, db *sql.DB) []*rivertype.JobRow {
	t.Helper()
	if db == nil {
		t.Fatal("apptest: jobs database required")
	}
	var args T
	client, err := jobs.NewProducer(db)
	if err != nil {
		t.Fatalf("create River client: %v", err)
	}
	params := river.NewJobListParams().Kinds(args.Kind()).States(waitingJobStates...).OrderBy(river.JobListOrderByID, river.SortOrderAsc).First(10_000)
	listed, err := client.JobList(t.Context(), params)
	if err != nil {
		t.Fatalf("list %s jobs: %v", args.Kind(), err)
	}
	return listed.Jobs
}
