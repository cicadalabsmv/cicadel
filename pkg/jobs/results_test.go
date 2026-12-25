package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/riverqueue/river"
	"gorm.io/gorm"
)

type calcArgs struct {
	A          int           `json:"a"`
	B          int           `json:"b"`
	Delay      time.Duration `json:"delay,omitempty"`
	NoOutput   bool          `json:"no_output,omitempty"`
	ExactLimit bool          `json:"exact_limit,omitempty"`
	Oversized  bool          `json:"oversized,omitempty"`
}

func (calcArgs) Kind() string { return "svc04_calc" }

type calcOutput struct {
	Sum   int    `json:"sum"`
	Label string `json:"label,omitempty"`
}

type calcWorker struct {
	river.WorkerDefaults[calcArgs]
	oversizedErr chan error
}

func (w *calcWorker) Work(ctx context.Context, job *river.Job[calcArgs]) error {
	if job.Args.Delay > 0 {
		select {
		case <-time.After(job.Args.Delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if job.Args.Oversized {
		payload := strings.Repeat("x", jobs.MaxResultBytes)
		err := jobs.RecordResult(ctx, payload)
		if w.oversizedErr != nil {
			w.oversizedErr <- err
		}
		return err
	}
	if job.Args.ExactLimit {
		// JSON string adds 2 bytes for surrounding quotes.
		payload := strings.Repeat("a", jobs.MaxResultBytes-2)
		return jobs.RecordResult(ctx, payload)
	}
	if job.Args.NoOutput {
		return nil
	}
	return jobs.RecordResult(ctx, calcOutput{
		Sum:   job.Args.A + job.Args.B,
		Label: fmt.Sprintf("%d+%d", job.Args.A, job.Args.B),
	})
}

type flakyArgs struct {
	Key            string `json:"key"`
	FailUntilTry   int    `json:"fail_until_try"`
	ExpectedOutput string `json:"expected_output"`
}

func (flakyArgs) Kind() string { return "svc04_flaky" }

type flakyOutput struct {
	Key     string `json:"key"`
	Attempt int    `json:"attempt"`
	Message string `json:"message"`
}

type flakyWorker struct {
	river.WorkerDefaults[flakyArgs]
}

func (flakyWorker) NextRetry(*river.Job[flakyArgs]) time.Time {
	return time.Now().Add(time.Hour)
}

func (flakyWorker) Work(ctx context.Context, job *river.Job[flakyArgs]) error {
	if job.Attempt <= job.Args.FailUntilTry {
		return fmt.Errorf("attempt %d failed for %s", job.Attempt, job.Args.Key)
	}
	return jobs.RecordResult(ctx, flakyOutput{
		Key:     job.Args.Key,
		Attempt: job.Attempt,
		Message: job.Args.ExpectedOutput,
	})
}

type listExtraArgs struct {
	Tag string `json:"tag"`
}

func (listExtraArgs) Kind() string { return "svc04_extra" }

func startTestWorker(t *testing.T, db *postgres.Database, registerFn func(*river.Workers) error, queues map[string]int) func() {
	t.Helper()
	config, err := jobs.Config([]jobs.Registration{{
		App: "svc04",
		Jobs: &jobs.Jobs{
			Workers: registerFn,
			Queues:  queues,
		},
	}}, jobs.Options{ShutdownTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	config.FetchCooldown = 10 * time.Millisecond
	config.FetchPollInterval = 25 * time.Millisecond

	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- jobs.Run(runCtx, db.URL, config)
	}()

	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("worker shutdown: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func setupJobsDB(t *testing.T) (*postgres.Database, context.Context) {
	t.Helper()
	db := postgres.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	if err := jobs.Migrate(ctx, db.SQL); err != nil {
		t.Fatal(err)
	}
	return db, ctx
}

func enqueueOne(t *testing.T, ctx context.Context, db *gorm.DB, args river.JobArgs, opts *river.InsertOpts) int64 {
	t.Helper()
	var id int64
	if err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
		res, err := jobs.Enqueue(ctx, tx, args, opts)
		if err != nil {
			return err
		}
		id = res.Job.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStateValidAndTerminal(t *testing.T) {
	all := []jobs.State{
		jobs.StateAvailable,
		jobs.StateCancelled,
		jobs.StateCompleted,
		jobs.StateDiscarded,
		jobs.StatePending,
		jobs.StateRetryable,
		jobs.StateRunning,
		jobs.StateScheduled,
	}
	terminal := map[jobs.State]bool{
		jobs.StateCancelled: true,
		jobs.StateCompleted: true,
		jobs.StateDiscarded: true,
	}
	for _, st := range all {
		if !st.Valid() {
			t.Errorf("expected state %q to be valid", st)
		}
		if st.IsTerminal() != terminal[st] {
			t.Errorf("state %q: IsTerminal()=%v, want %v", st, st.IsTerminal(), terminal[st])
		}
	}
	for _, bad := range []jobs.State{"", "unknown", "COMPLETED", "failed"} {
		if bad.Valid() {
			t.Errorf("expected state %q to be invalid", bad)
		}
		if bad.IsTerminal() {
			t.Errorf("expected invalid state %q not to be terminal", bad)
		}
	}
}

func TestRecordResultValidationAndDecodeOutput(t *testing.T) {
	oversized := strings.Repeat("z", jobs.MaxResultBytes)
	if err := jobs.RecordResult(context.Background(), oversized); !errors.Is(err, jobs.ErrResultTooLarge) {
		t.Fatalf("expected ErrResultTooLarge, got %v", err)
	}
	if err := jobs.RecordResult(context.Background(), make(chan int)); err == nil {
		t.Fatal("expected marshal error for unencodable value")
	}
	if err := jobs.RecordResult(context.Background(), "ok"); err == nil {
		t.Fatal("expected error calling RecordResult outside worker")
	}

	var nilSummary *jobs.Summary
	var dst calcOutput
	if err := nilSummary.DecodeOutput(&dst); !errors.Is(err, jobs.ErrNoOutput) {
		t.Fatalf("nil summary DecodeOutput: got %v, want ErrNoOutput", err)
	}
	noOut := &jobs.Summary{ID: 1, HasOutput: false}
	if err := noOut.DecodeOutput(&dst); !errors.Is(err, jobs.ErrNoOutput) {
		t.Fatalf("empty summary DecodeOutput: got %v, want ErrNoOutput", err)
	}
	withOut := &jobs.Summary{ID: 2, HasOutput: true, RawOutput: json.RawMessage(`{"sum":9,"label":"4+5"}`)}
	if err := withOut.DecodeOutput(&dst); err != nil {
		t.Fatalf("DecodeOutput valid: %v", err)
	}
	if dst.Sum != 9 || dst.Label != "4+5" {
		t.Fatalf("unexpected decoded output: %+v", dst)
	}
}

func TestNilDBErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := jobs.Get(ctx, nil, 1); err == nil {
		t.Error("Get accepted nil db")
	}
	if _, err := jobs.GetResult[calcOutput](ctx, nil, 1); err == nil {
		t.Error("GetResult accepted nil db")
	}
	if _, err := jobs.Cancel(ctx, nil, 1); err == nil {
		t.Error("Cancel accepted nil db")
	}
	if _, err := jobs.Retry(ctx, nil, 1); err == nil {
		t.Error("Retry accepted nil db")
	}
	if _, err := jobs.List(ctx, nil, jobs.ListQuery{}); err == nil {
		t.Error("List accepted nil db")
	}
	if _, err := jobs.Wait[calcOutput](ctx, nil, 1, jobs.WaitOptions{}); err == nil {
		t.Error("Wait accepted nil db")
	}
}

func TestRecordResultAndGetResult(t *testing.T) {
	db, ctx := setupJobsDB(t)

	w := &calcWorker{}
	startTestWorker(t, db, func(workers *river.Workers) error {
		return river.AddWorkerSafely(workers, w)
	}, nil)

	// Verify Get sees uncommitted job inside tx, while outside db does not.
	var jobID int64
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		res, err := jobs.Enqueue(ctx, tx, calcArgs{A: 19, B: 23}, nil)
		if err != nil {
			return err
		}
		jobID = res.Job.ID

		inTx, err := jobs.Get(ctx, tx, jobID)
		if err != nil {
			return fmt.Errorf("Get inside tx: %w", err)
		}
		if inTx.ID != jobID || inTx.State != jobs.StateAvailable || inTx.HasOutput {
			return fmt.Errorf("unexpected in-tx summary: %+v", inTx)
		}
		if _, err := jobs.Get(ctx, db.DB, jobID); !errors.Is(err, jobs.ErrNotFound) {
			return fmt.Errorf("expected uncommitted job to be invisible outside tx, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	waited, err := jobs.Wait[calcOutput](ctx, db.DB, jobID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if waited.State != jobs.StateCompleted || !waited.HasOutput {
		t.Fatalf("unexpected waited result: %+v", waited)
	}
	if waited.Output.Sum != 42 || waited.Output.Label != "19+23" {
		t.Fatalf("unexpected decoded output: %+v", waited.Output)
	}
	if waited.Kind != "svc04_calc" || waited.Queue != river.QueueDefault {
		t.Fatalf("unexpected metadata: kind=%q queue=%q", waited.Kind, waited.Queue)
	}
	if waited.Attempt != 1 || waited.MaxAttempts < 1 {
		t.Fatalf("unexpected attempts: %d/%d", waited.Attempt, waited.MaxAttempts)
	}
	if waited.CreatedAt.IsZero() || waited.ScheduledAt.IsZero() || waited.AttemptedAt == nil || waited.FinalizedAt == nil {
		t.Fatalf("missing timestamps: created=%v scheduled=%v attempted=%v finalized=%v",
			waited.CreatedAt, waited.ScheduledAt, waited.AttemptedAt, waited.FinalizedAt)
	}

	// GetResult outside and inside a transaction returns identical decoded result.
	got, err := jobs.GetResult[calcOutput](ctx, db.DB, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Output != waited.Output || !got.HasOutput || len(got.RawOutput) == 0 {
		t.Fatalf("GetResult mismatch: %+v", got)
	}
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		inTx, err := jobs.GetResult[calcOutput](ctx, tx, jobID)
		if err != nil {
			return err
		}
		if inTx.Output != waited.Output {
			return fmt.Errorf("tx GetResult mismatch: %+v", inTx.Output)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Decoding with incompatible target type returns an error.
	if _, err := jobs.GetResult[int](ctx, db.DB, jobID); err == nil {
		t.Fatal("expected decode error for mismatched output type")
	}

	// Exact MaxResultBytes boundary succeeds.
	exactID := enqueueOne(t, ctx, db.DB, calcArgs{ExactLimit: true}, nil)
	exactRes, err := jobs.Wait[string](ctx, db.DB, exactID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if exactRes.State != jobs.StateCompleted || !exactRes.HasOutput || len(exactRes.RawOutput) != jobs.MaxResultBytes {
		t.Fatalf("exact boundary result failed: state=%s hasOutput=%v rawLen=%d",
			exactRes.State, exactRes.HasOutput, len(exactRes.RawOutput))
	}

	// Job completing without RecordResult leaves HasOutput false.
	noOutID := enqueueOne(t, ctx, db.DB, calcArgs{NoOutput: true}, nil)
	noOutRes, err := jobs.Wait[calcOutput](ctx, db.DB, noOutID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if noOutRes.State != jobs.StateCompleted || noOutRes.HasOutput || len(noOutRes.RawOutput) != 0 {
		t.Fatalf("expected no output: %+v", noOutRes)
	}
	var unused calcOutput
	if err := noOutRes.DecodeOutput(&unused); !errors.Is(err, jobs.ErrNoOutput) {
		t.Fatalf("expected ErrNoOutput, got %v", err)
	}
}

func TestOversizedRecordResultRejectedInWorker(t *testing.T) {
	db, ctx := setupJobsDB(t)

	errCh := make(chan error, 1)
	w := &calcWorker{oversizedErr: errCh}
	startTestWorker(t, db, func(workers *river.Workers) error {
		return river.AddWorkerSafely(workers, w)
	}, nil)

	jobID := enqueueOne(t, ctx, db.DB, calcArgs{Oversized: true}, &river.InsertOpts{MaxAttempts: 1})

	select {
	case err := <-errCh:
		if !errors.Is(err, jobs.ErrResultTooLarge) {
			t.Fatalf("worker RecordResult error: got %v, want ErrResultTooLarge", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for worker")
	}

	res, err := jobs.Wait[string](ctx, db.DB, jobID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != jobs.StateDiscarded || res.HasOutput {
		t.Fatalf("expected discarded job with no output, got state=%s hasOutput=%v", res.State, res.HasOutput)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error, "maximum size") {
		t.Fatalf("unexpected attempt errors: %+v", res.Errors)
	}
}

func TestMissingJobReturnsErrNotFound(t *testing.T) {
	db, ctx := setupJobsDB(t)
	const missingID int64 = 999_999_999

	if _, err := jobs.Get(ctx, db.DB, missingID); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Get: got %v, want ErrNotFound", err)
	}
	if _, err := jobs.GetResult[calcOutput](ctx, db.DB, missingID); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("GetResult: got %v, want ErrNotFound", err)
	}
	if _, err := jobs.Cancel(ctx, db.DB, missingID); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Cancel: got %v, want ErrNotFound", err)
	}
	if _, err := jobs.Retry(ctx, db.DB, missingID); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Retry: got %v, want ErrNotFound", err)
	}
	if _, err := jobs.Wait[calcOutput](ctx, db.DB, missingID, jobs.WaitOptions{}); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("Wait: got %v, want ErrNotFound", err)
	}

	// Inside a transaction as well.
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		if _, err := jobs.Get(ctx, tx, missingID); !errors.Is(err, jobs.ErrNotFound) {
			return fmt.Errorf("tx Get: got %v", err)
		}
		if _, err := jobs.Cancel(ctx, tx, missingID); !errors.Is(err, jobs.ErrNotFound) {
			return fmt.Errorf("tx Cancel: got %v", err)
		}
		if _, err := jobs.Retry(ctx, tx, missingID); !errors.Is(err, jobs.ErrNotFound) {
			return fmt.Errorf("tx Retry: got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFailureAttemptErrorsAndRetry(t *testing.T) {
	db, ctx := setupJobsDB(t)

	startTestWorker(t, db, func(workers *river.Workers) error {
		return river.AddWorkerSafely(workers, flakyWorker{})
	}, nil)

	// 1. Exhausted attempts -> Discarded with recorded AttemptError -> Retry -> Completed.
	discardedID := enqueueOne(t, ctx, db.DB, flakyArgs{
		Key:            "discard-then-retry",
		FailUntilTry:   1,
		ExpectedOutput: "recovered-from-discarded",
	}, &river.InsertOpts{MaxAttempts: 1})

	discarded, err := jobs.Wait[flakyOutput](ctx, db.DB, discardedID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if discarded.State != jobs.StateDiscarded {
		t.Fatalf("expected discarded, got %s", discarded.State)
	}
	if len(discarded.Errors) != 1 || discarded.Errors[0].Attempt != 1 ||
		!strings.Contains(discarded.Errors[0].Error, "attempt 1 failed for discard-then-retry") ||
		discarded.Errors[0].At.IsZero() {
		t.Fatalf("unexpected errors on discarded job: %+v", discarded.Errors)
	}

	retried, err := jobs.Retry(ctx, db.DB, discardedID)
	if err != nil {
		t.Fatal(err)
	}
	if retried.State != jobs.StateAvailable {
		t.Fatalf("expected available after Retry, got %s", retried.State)
	}

	completed, err := jobs.Wait[flakyOutput](ctx, db.DB, discardedID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != jobs.StateCompleted || !completed.HasOutput {
		t.Fatalf("expected completed with output, got %+v", completed)
	}
	if completed.Output.Attempt != 2 || completed.Output.Message != "recovered-from-discarded" {
		t.Fatalf("unexpected retry output: %+v", completed.Output)
	}
	if len(completed.Errors) != 1 {
		t.Fatalf("expected prior attempt error preserved, got %+v", completed.Errors)
	}

	// 2. Retryable job (backed off for retry) -> Retry makes it immediately available and completes.
	retryableID := enqueueOne(t, ctx, db.DB, flakyArgs{
		Key:            "retryable-now",
		FailUntilTry:   1,
		ExpectedOutput: "recovered-from-retryable",
	}, &river.InsertOpts{MaxAttempts: 3})

	deadline := time.Now().Add(10 * time.Second)
	for {
		s, err := jobs.Get(ctx, db.DB, retryableID)
		if err != nil {
			t.Fatal(err)
		}
		if s.State == jobs.StateRetryable && len(s.Errors) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never entered retryable state: %+v", s)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if _, err := jobs.Retry(ctx, db.DB, retryableID); err != nil {
		t.Fatal(err)
	}
	doneRetryable, err := jobs.Wait[flakyOutput](ctx, db.DB, retryableID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if doneRetryable.State != jobs.StateCompleted || doneRetryable.Output.Message != "recovered-from-retryable" {
		t.Fatalf("unexpected retryable completion: %+v", doneRetryable)
	}
}

func TestCancelAndTransactionRollback(t *testing.T) {
	db, ctx := setupJobsDB(t)

	availableID := enqueueOne(t, ctx, db.DB, calcArgs{A: 1, B: 2}, nil)
	scheduledID := enqueueOne(t, ctx, db.DB, calcArgs{A: 3, B: 4}, &river.InsertOpts{
		ScheduledAt: time.Now().Add(time.Hour),
	})

	// Cancel inside a rolled-back transaction must preserve original state.
	rollback := errors.New("abort cancel")
	err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		s, err := jobs.Cancel(ctx, tx, scheduledID)
		if err != nil {
			return err
		}
		if s.State != jobs.StateCancelled {
			return fmt.Errorf("expected cancelled inside tx, got %s", s.State)
		}
		check, err := jobs.Get(ctx, tx, scheduledID)
		if err != nil {
			return err
		}
		if check.State != jobs.StateCancelled {
			return fmt.Errorf("expected Get inside tx to see cancelled, got %s", check.State)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("expected rollback error, got %v", err)
	}

	afterRollback, err := jobs.Get(ctx, db.DB, scheduledID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRollback.State != jobs.StateScheduled {
		t.Fatalf("cancel escaped rollback: state=%s, want scheduled", afterRollback.State)
	}

	// Cancel available and scheduled jobs permanently.
	for _, id := range []int64{availableID, scheduledID} {
		cancelled, err := jobs.Cancel(ctx, db.DB, id)
		if err != nil {
			t.Fatalf("Cancel(%d): %v", id, err)
		}
		if cancelled.State != jobs.StateCancelled || cancelled.FinalizedAt == nil {
			t.Fatalf("Cancel(%d) result: state=%s finalizedAt=%v", id, cancelled.State, cancelled.FinalizedAt)
		}
		fetched, err := jobs.Get(ctx, db.DB, id)
		if err != nil {
			t.Fatalf("Get(%d): %v", id, err)
		}
		if fetched.State != jobs.StateCancelled {
			t.Fatalf("Get(%d): state=%s, want cancelled", id, fetched.State)
		}
	}
}

func TestWaitCompletionAndContextCancel(t *testing.T) {
	db, ctx := setupJobsDB(t)

	startTestWorker(t, db, func(workers *river.Workers) error {
		return river.AddWorkerSafely(workers, &calcWorker{})
	}, nil)

	// Sub-10ms PollInterval is clamped to 10ms and returns decoded output on completion.
	fastID := enqueueOne(t, ctx, db.DB, calcArgs{A: 7, B: 8, Delay: 40 * time.Millisecond}, nil)
	res, err := jobs.Wait[calcOutput](ctx, db.DB, fastID, jobs.WaitOptions{PollInterval: 1 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != jobs.StateCompleted || res.Output.Sum != 15 {
		t.Fatalf("unexpected Wait result: %+v", res)
	}

	// Context timeout cancels Wait promptly on non-terminal job.
	futureID := enqueueOne(t, ctx, db.DB, calcArgs{A: 1, B: 1}, &river.InsertOpts{
		ScheduledAt: time.Now().Add(time.Hour),
	})
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancelTimeout()
	start := time.Now()
	_, err = jobs.Wait[calcOutput](timeoutCtx, db.DB, futureID, jobs.WaitOptions{PollInterval: 15 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Wait did not respect context deadline promptly: %v", elapsed)
	}

	// Explicit cancellation cancels Wait promptly.
	cancelCtx, cancelWait := context.WithCancel(ctx)
	go func() {
		time.Sleep(35 * time.Millisecond)
		cancelWait()
	}()
	_, err = jobs.Wait[calcOutput](cancelCtx, db.DB, futureID, jobs.WaitOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestListFilteringPaginationAndValidation(t *testing.T) {
	db, ctx := setupJobsDB(t)

	id1 := enqueueOne(t, ctx, db.DB, calcArgs{A: 1, B: 1}, &river.InsertOpts{Queue: "default"})
	id2 := enqueueOne(t, ctx, db.DB, calcArgs{A: 2, B: 2}, &river.InsertOpts{Queue: "mail"})
	id3 := enqueueOne(t, ctx, db.DB, listExtraArgs{Tag: "s"}, &river.InsertOpts{
		Queue:       "mail",
		ScheduledAt: time.Now().Add(time.Hour),
	})
	id4 := enqueueOne(t, ctx, db.DB, listExtraArgs{Tag: "c"}, &river.InsertOpts{Queue: "reports"})
	if _, err := jobs.Cancel(ctx, db.DB, id4); err != nil {
		t.Fatal(err)
	}
	id5 := enqueueOne(t, ctx, db.DB, calcArgs{A: 5, B: 5}, &river.InsertOpts{Queue: "reports"})

	// Validation errors.
	if _, err := jobs.List(ctx, db.DB, jobs.ListQuery{Limit: -1}); err == nil {
		t.Fatal("accepted negative limit")
	}
	if _, err := jobs.List(ctx, db.DB, jobs.ListQuery{Limit: jobs.MaxListLimit + 1}); err == nil {
		t.Fatal("accepted limit above MaxListLimit")
	}
	if _, err := jobs.List(ctx, db.DB, jobs.ListQuery{AfterID: -1}); err == nil {
		t.Fatal("accepted negative AfterID")
	}
	if _, err := jobs.List(ctx, db.DB, jobs.ListQuery{States: []jobs.State{"bogus"}}); err == nil {
		t.Fatal("accepted invalid state")
	}

	// Default query returns all 5 jobs in ascending ID order.
	all, err := jobs.List(ctx, db.DB, jobs.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	wantAll := []int64{id1, id2, id3, id4, id5}
	if len(all) != len(wantAll) {
		t.Fatalf("got %d jobs, want %d", len(all), len(wantAll))
	}
	for i, wantID := range wantAll {
		if all[i].ID != wantID {
			t.Fatalf("index %d: got id=%d, want %d", i, all[i].ID, wantID)
		}
	}

	// Filter by States.
	schedAndCancelled, err := jobs.List(ctx, db.DB, jobs.ListQuery{
		States: []jobs.State{jobs.StateScheduled, jobs.StateCancelled},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(schedAndCancelled) != 2 || schedAndCancelled[0].ID != id3 || schedAndCancelled[1].ID != id4 {
		t.Fatalf("States filter mismatch: %+v", schedAndCancelled)
	}

	// Filter by Queues.
	mailJobs, err := jobs.List(ctx, db.DB, jobs.ListQuery{Queues: []string{"mail"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(mailJobs) != 2 || mailJobs[0].ID != id2 || mailJobs[1].ID != id3 {
		t.Fatalf("Queues filter mismatch: %+v", mailJobs)
	}

	// Filter by Kinds.
	extraJobs, err := jobs.List(ctx, db.DB, jobs.ListQuery{Kinds: []string{"svc04_extra"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(extraJobs) != 2 || extraJobs[0].ID != id3 || extraJobs[1].ID != id4 {
		t.Fatalf("Kinds filter mismatch: %+v", extraJobs)
	}

	// Combined filters.
	combined, err := jobs.List(ctx, db.DB, jobs.ListQuery{
		States: []jobs.State{jobs.StateAvailable},
		Queues: []string{"mail", "reports"},
		Kinds:  []string{"svc04_calc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(combined) != 2 || combined[0].ID != id2 || combined[1].ID != id5 {
		t.Fatalf("combined filter mismatch: %+v", combined)
	}

	// Pagination with Limit + AfterID.
	var paged []int64
	var afterID int64
	for {
		page, err := jobs.List(ctx, db.DB, jobs.ListQuery{Limit: 2, AfterID: afterID})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if len(page) > 2 {
			t.Fatalf("page exceeded limit: %d", len(page))
		}
		for _, item := range page {
			paged = append(paged, item.ID)
		}
		afterID = page[len(page)-1].ID
	}
	if len(paged) != len(wantAll) {
		t.Fatalf("paginated count=%d, want %d (%v)", len(paged), len(wantAll), paged)
	}
	for i, wantID := range wantAll {
		if paged[i] != wantID {
			t.Fatalf("paged[%d]=%d, want %d", i, paged[i], wantID)
		}
	}

	// List inside a transaction sees uncommitted enqueued jobs.
	if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
		res, err := jobs.Enqueue(ctx, tx, listExtraArgs{Tag: "in-tx"}, &river.InsertOpts{Queue: "txq"})
		if err != nil {
			return err
		}
		inTx, err := jobs.List(ctx, tx, jobs.ListQuery{Queues: []string{"txq"}})
		if err != nil {
			return err
		}
		if len(inTx) != 1 || inTx[0].ID != res.Job.ID {
			return fmt.Errorf("tx List mismatch: %+v", inTx)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentReadsAndWritesRace(t *testing.T) {
	db, ctx := setupJobsDB(t)

	startTestWorker(t, db, func(workers *river.Workers) error {
		return river.AddWorkerSafely(workers, &calcWorker{})
	}, map[string]int{river.QueueDefault: 4})

	const n = 12
	var wg sync.WaitGroup
	var completedCount atomic.Int32
	errCh := make(chan error, n*3)

	// Concurrently enqueue and Wait for jobs.
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var id int64
			if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
				res, err := jobs.Enqueue(ctx, tx, calcArgs{A: i, B: i * 2}, nil)
				if err != nil {
					return err
				}
				id = res.Job.ID
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("enqueue %d: %w", i, err)
				return
			}
			res, err := jobs.Wait[calcOutput](ctx, db.DB, id, jobs.WaitOptions{PollInterval: 10 * time.Millisecond})
			if err != nil {
				errCh <- fmt.Errorf("wait %d: %w", i, err)
				return
			}
			if res.State != jobs.StateCompleted || res.Output.Sum != i*3 {
				errCh <- fmt.Errorf("job %d: got state=%s sum=%d", i, res.State, res.Output.Sum)
				return
			}
			if _, err := jobs.GetResult[calcOutput](ctx, db.DB, id); err != nil {
				errCh <- fmt.Errorf("getresult %d: %w", i, err)
				return
			}
			completedCount.Add(1)
		}(i)
	}

	// Concurrently list and cancel/retry scheduled jobs.
	for i := range 4 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var id int64
			if err := database.Atomic(ctx, db.DB, func(tx *gorm.DB) error {
				res, err := jobs.Enqueue(ctx, tx, calcArgs{A: 100 + i, B: 1}, &river.InsertOpts{
					ScheduledAt: time.Now().Add(time.Hour),
				})
				if err != nil {
					return err
				}
				id = res.Job.ID
				return nil
			}); err != nil {
				errCh <- fmt.Errorf("enqueue scheduled %d: %w", i, err)
				return
			}
			if _, err := jobs.List(ctx, db.DB, jobs.ListQuery{Kinds: []string{"svc04_calc"}, Limit: 20}); err != nil {
				errCh <- fmt.Errorf("list %d: %w", i, err)
				return
			}
			if _, err := jobs.Cancel(ctx, db.DB, id); err != nil {
				errCh <- fmt.Errorf("cancel %d: %w", i, err)
				return
			}
			if _, err := jobs.Retry(ctx, db.DB, id); err != nil {
				errCh <- fmt.Errorf("retry %d: %w", i, err)
				return
			}
			res, err := jobs.Wait[calcOutput](ctx, db.DB, id, jobs.WaitOptions{PollInterval: 10 * time.Millisecond})
			if err != nil {
				errCh <- fmt.Errorf("wait retried %d: %w", i, err)
				return
			}
			if res.State != jobs.StateCompleted || res.Output.Sum != 101+i {
				errCh <- fmt.Errorf("retried %d: state=%s sum=%d", i, res.State, res.Output.Sum)
				return
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if got := completedCount.Load(); got != n {
		t.Fatalf("completedCount=%d, want %d", got, n)
	}
}
