package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/rivertype"
	"gorm.io/gorm"
)

// State is a River job's lifecycle state.
type State string

const (
	StateAvailable State = State(rivertype.JobStateAvailable)
	StateCancelled State = State(rivertype.JobStateCancelled)
	StateCompleted State = State(rivertype.JobStateCompleted)
	StateDiscarded State = State(rivertype.JobStateDiscarded)
	StatePending   State = State(rivertype.JobStatePending)
	StateRetryable State = State(rivertype.JobStateRetryable)
	StateRunning   State = State(rivertype.JobStateRunning)
	StateScheduled State = State(rivertype.JobStateScheduled)
)

// IsTerminal reports whether s is a finalized River job state.
func (s State) IsTerminal() bool {
	switch s {
	case StateCancelled, StateCompleted, StateDiscarded:
		return true
	default:
		return false
	}
}

// Valid reports whether s is a recognized River job state.
func (s State) Valid() bool {
	switch s {
	case StateAvailable, StateCancelled, StateCompleted, StateDiscarded,
		StatePending, StateRetryable, StateRunning, StateScheduled:
		return true
	default:
		return false
	}
}

const (
	// MaxResultBytes caps JSON output recorded by RecordResult so workers
	// cannot bloat river_job.metadata.
	MaxResultBytes = 64 << 10

	// DefaultListLimit is used by List when ListQuery.Limit is zero.
	DefaultListLimit = 100

	// MaxListLimit is the maximum page size accepted by List.
	MaxListLimit = 1000

	defaultWaitPollInterval = 50 * time.Millisecond
	minWaitPollInterval     = 10 * time.Millisecond
)

var (
	// ErrNotFound reports that no River job exists for the given ID.
	ErrNotFound = errors.New("jobs: job not found")

	// ErrResultTooLarge reports that a job's JSON result exceeds MaxResultBytes.
	ErrResultTooLarge = errors.New("jobs: result exceeds maximum size")

	// ErrNoOutput reports that a job has no recorded output payload.
	ErrNoOutput = errors.New("jobs: job has no recorded output")
)

// AttemptError describes a failed execution attempt recorded by River.
type AttemptError struct {
	At      time.Time `json:"at"`
	Attempt int       `json:"attempt"`
	Error   string    `json:"error"`
	Trace   string    `json:"trace"`
}

// Summary is a point-in-time snapshot of a River job's state, timing, errors
// and raw recorded output.
type Summary struct {
	ID          int64
	Kind        string
	Queue       string
	State       State
	Attempt     int
	MaxAttempts int
	CreatedAt   time.Time
	ScheduledAt time.Time
	AttemptedAt *time.Time
	FinalizedAt *time.Time
	Errors      []AttemptError
	HasOutput   bool
	RawOutput   json.RawMessage
}

// DecodeOutput unmarshals the job's recorded output into dst. It returns
// ErrNoOutput when no output was recorded.
func (s *Summary) DecodeOutput(dst any) error {
	if s == nil || !s.HasOutput {
		return ErrNoOutput
	}
	if err := json.Unmarshal(s.RawOutput, dst); err != nil {
		return fmt.Errorf("jobs: decode output for job %d: %w", s.ID, err)
	}
	return nil
}

// Result pairs a job Summary with its JSON-decoded typed output.
type Result[T any] struct {
	Summary
	Output T
}

// ListQuery filters and paginates jobs returned by List.
type ListQuery struct {
	States  []State
	Queues  []string
	Kinds   []string
	Limit   int
	AfterID int64
}

// WaitOptions configures how Wait polls for job completion.
type WaitOptions struct {
	// PollInterval controls how often Wait checks the job row. Values <= 0
	// default to 50ms; positive values below 10ms are clamped to 10ms.
	PollInterval time.Duration

	// MaxPollInterval optionally caps exponential poll backoff with jitter when
	// greater than PollInterval. Zero keeps a fixed PollInterval.
	MaxPollInterval time.Duration
}

// RecordResult marshals value as JSON and records it as the current job's
// output in River metadata. It must be called inside a River Worker.Work
// method and rejects encoded payloads larger than MaxResultBytes with
// ErrResultTooLarge.
func RecordResult[T any](ctx context.Context, value T) error {
	b, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("jobs: marshal result: %w", err)
	}
	if len(b) > MaxResultBytes {
		return fmt.Errorf("%w: %d bytes exceeds %d-byte limit", ErrResultTooLarge, len(b), MaxResultBytes)
	}
	return river.RecordOutput(ctx, json.RawMessage(b))
}

// Get fetches the current Summary for job id. It works both inside and outside
// a GORM transaction and returns ErrNotFound when the job does not exist.
func Get(ctx context.Context, db *gorm.DB, id int64) (*Summary, error) {
	client, sqlTx, err := clientForDB(db)
	if err != nil {
		return nil, err
	}
	var row *rivertype.JobRow
	if sqlTx != nil {
		row, err = client.JobGetTx(ctx, sqlTx, id)
	} else {
		row, err = client.JobGet(ctx, id)
	}
	if err != nil {
		return nil, mapRiverErr(err)
	}
	return summaryFromRow(row), nil
}

// GetResult fetches job id and decodes its typed Output when HasOutput is true.
// When no output has been recorded, Output is left at its zero value and
// HasOutput is false. It returns ErrNotFound when the job does not exist.
func GetResult[T any](ctx context.Context, db *gorm.DB, id int64) (*Result[T], error) {
	summary, err := Get(ctx, db, id)
	if err != nil {
		return nil, err
	}
	res := &Result[T]{Summary: *summary}
	if summary.HasOutput {
		if err := summary.DecodeOutput(&res.Output); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// Cancel cancels job id via River. Inside a GORM transaction, cancellation
// commits or rolls back atomically with the transaction. It returns ErrNotFound
// when the job does not exist.
func Cancel(ctx context.Context, db *gorm.DB, id int64) (*Summary, error) {
	client, sqlTx, err := clientForDB(db)
	if err != nil {
		return nil, err
	}
	var row *rivertype.JobRow
	if sqlTx != nil {
		row, err = client.JobCancelTx(ctx, sqlTx, id)
	} else {
		row, err = client.JobCancel(ctx, id)
	}
	if err != nil {
		return nil, mapRiverErr(err)
	}
	return summaryFromRow(row), nil
}

// Retry makes job id immediately available to be worked again via River. Inside
// a GORM transaction, the update commits or rolls back atomically with the
// transaction. It returns ErrNotFound when the job does not exist.
func Retry(ctx context.Context, db *gorm.DB, id int64) (*Summary, error) {
	client, sqlTx, err := clientForDB(db)
	if err != nil {
		return nil, err
	}
	var row *rivertype.JobRow
	if sqlTx != nil {
		row, err = client.JobRetryTx(ctx, sqlTx, id)
	} else {
		row, err = client.JobRetry(ctx, id)
	}
	if err != nil {
		return nil, mapRiverErr(err)
	}
	return summaryFromRow(row), nil
}

// List returns jobs matching query ordered by ascending job ID. It works both
// inside and outside a GORM transaction.
func List(ctx context.Context, db *gorm.DB, query ListQuery) ([]Summary, error) {
	limit := query.Limit
	if limit < 0 || limit > MaxListLimit {
		return nil, fmt.Errorf("jobs: list limit must be between 0 and %d, got %d", MaxListLimit, limit)
	}
	if limit == 0 {
		limit = DefaultListLimit
	}
	if query.AfterID < 0 {
		return nil, fmt.Errorf("jobs: list AfterID must be non-negative, got %d", query.AfterID)
	}

	params := river.NewJobListParams().
		OrderBy(river.JobListOrderByID, river.SortOrderAsc).
		First(limit)

	if len(query.States) > 0 {
		states := make([]rivertype.JobState, len(query.States))
		for i, st := range query.States {
			if !st.Valid() {
				return nil, fmt.Errorf("jobs: invalid job state %q", st)
			}
			states[i] = rivertype.JobState(st)
		}
		params = params.States(states...)
	}
	if len(query.Queues) > 0 {
		params = params.Queues(query.Queues...)
	}
	if len(query.Kinds) > 0 {
		params = params.Kinds(query.Kinds...)
	}
	if query.AfterID > 0 {
		params = params.After(river.JobListCursorFromJob(&rivertype.JobRow{ID: query.AfterID}))
	}

	client, sqlTx, err := clientForDB(db)
	if err != nil {
		return nil, err
	}
	var res *river.JobListResult
	if sqlTx != nil {
		res, err = client.JobListTx(ctx, sqlTx, params)
	} else {
		res, err = client.JobList(ctx, params)
	}
	if err != nil {
		return nil, mapRiverErr(err)
	}

	summaries := make([]Summary, 0, len(res.Jobs))
	for _, row := range res.Jobs {
		summaries = append(summaries, *summaryFromRow(row))
	}
	return summaries, nil
}

// Wait polls job id until it reaches a terminal state or ctx is done, then
// returns its decoded Result. It returns ErrNotFound immediately if the job
// does not exist.
func Wait[T any](ctx context.Context, db *gorm.DB, id int64, opts WaitOptions) (*Result[T], error) {
	if id <= 0 {
		return nil, fmt.Errorf("jobs: job ID must be positive")
	}
	client, sqlTx, err := clientForDB(db)
	if err != nil {
		return nil, err
	}
	interval := opts.PollInterval
	switch {
	case interval <= 0:
		interval = defaultWaitPollInterval
	case interval < minWaitPollInterval:
		interval = minWaitPollInterval
	}
	maxInterval := opts.MaxPollInterval
	if maxInterval < interval {
		maxInterval = interval
	}

	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	cur := interval
	for {
		var row *rivertype.JobRow
		if sqlTx != nil {
			row, err = client.JobGetTx(ctx, sqlTx, id)
		} else {
			row, err = client.JobGet(ctx, id)
		}
		if err != nil {
			return nil, mapRiverErr(err)
		}
		if State(row.State).IsTerminal() {
			summary := summaryFromRow(row)
			res := &Result[T]{Summary: *summary}
			if summary.HasOutput {
				if err := summary.DecodeOutput(&res.Output); err != nil {
					return nil, err
				}
			}
			return res, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		waitDur := cur
		if maxInterval > interval {
			// +/-12.5% jitter around the current backoff interval.
			jitter := waitDur / 8
			if jitter > 0 {
				waitDur = waitDur - jitter + time.Duration(rand.Int64N(int64(2*jitter)+1))
			}
			if cur < maxInterval {
				cur *= 2
				if cur > maxInterval {
					cur = maxInterval
				}
			}
		}
		if timer == nil {
			timer = time.NewTimer(waitDur)
		} else {
			timer.Reset(waitDur)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

type cachedRiverClient struct {
	mu     sync.Mutex
	client *river.Client[*sql.Tx]
}

var riverClientsByDB sync.Map // map[weak.Pointer[sql.DB]]*cachedRiverClient

func cachedClientForSQLDB(sqlDB *sql.DB) (*river.Client[*sql.Tx], error) {
	key := weak.Make(sqlDB)
	entryAny, loaded := riverClientsByDB.Load(key)
	if !loaded {
		entry := &cachedRiverClient{}
		var existed bool
		entryAny, existed = riverClientsByDB.LoadOrStore(key, entry)
		if !existed {
			runtime.AddCleanup(sqlDB, func(k weak.Pointer[sql.DB]) {
				riverClientsByDB.Delete(k)
			}, key)
		}
	}
	entry := entryAny.(*cachedRiverClient)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.client != nil {
		return entry.client, nil
	}
	client, err := river.NewClient(riverdatabasesql.New(sqlDB), &river.Config{})
	if err != nil {
		return nil, err
	}
	entry.client = client
	return client, nil
}

func clientForDB(db *gorm.DB) (*river.Client[*sql.Tx], *sql.Tx, error) {
	if db == nil {
		return nil, nil, fmt.Errorf("jobs: database connection is required")
	}
	if sqlTx, ok := activeTx(db); ok {
		client, err := inserter()
		if err != nil {
			return nil, nil, err
		}
		return client, sqlTx, nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, fmt.Errorf("jobs: unwrap sql.DB: %w", err)
	}
	if sqlDB == nil {
		return nil, nil, fmt.Errorf("jobs: database connection is required")
	}
	client, err := cachedClientForSQLDB(sqlDB)
	if err != nil {
		return nil, nil, err
	}
	return client, nil, nil
}

func mapRiverErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, rivertype.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

func summaryFromRow(row *rivertype.JobRow) *Summary {
	s := &Summary{
		ID:          row.ID,
		Kind:        row.Kind,
		Queue:       row.Queue,
		State:       State(row.State),
		Attempt:     row.Attempt,
		MaxAttempts: row.MaxAttempts,
		CreatedAt:   row.CreatedAt,
		ScheduledAt: row.ScheduledAt,
		AttemptedAt: cloneTimePtr(row.AttemptedAt),
		FinalizedAt: cloneTimePtr(row.FinalizedAt),
	}
	if len(row.Errors) > 0 {
		s.Errors = make([]AttemptError, len(row.Errors))
		for i, e := range row.Errors {
			s.Errors[i] = AttemptError{
				At:      e.At,
				Attempt: e.Attempt,
				Error:   e.Error,
				Trace:   e.Trace,
			}
		}
	}
	if out := row.Output(); len(out) > 0 {
		s.HasOutput = true
		s.RawOutput = append(json.RawMessage(nil), out...)
	}
	return s
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}
