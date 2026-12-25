package postgres

import (
	"context"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Query deliberately omits SQL and bound arguments to keep credentials and
// personal data out of test reports. Failed queries count toward budgets too.
type Query struct {
	Duration time.Duration
	Rows     int64
	Failed   bool
}

type Queries struct {
	mu    sync.Mutex
	items []Query
}

// Capture returns a new GORM session with a private recorder. It does not mutate
// the original database logger. Inject this session into the app under test.
// Only GORM statements on this session/its descendants are recorded, not raw
// database/sql calls, BEGIN/COMMIT/ROLLBACK, or unrelated connections.
func Capture(db *gorm.DB) (*gorm.DB, *Queries) {
	q := &Queries{}
	return db.Session(&gorm.Session{Logger: q}), q
}
func (q *Queries) Snapshot() []Query {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]Query(nil), q.items...)
}
func (q *Queries) Reset() { q.mu.Lock(); defer q.mu.Unlock(); q.items = nil }
func (q *Queries) AssertCount(t testing.TB, want int) {
	t.Helper()
	if got := len(q.Snapshot()); got != want {
		t.Errorf("GORM query count = %d, want %d", got, want)
	}
}
func (q *Queries) AssertMax(t testing.TB, max int) {
	t.Helper()
	if max < 0 {
		t.Fatal("query budget must not be negative")
	}
	if got := len(q.Snapshot()); got > max {
		t.Errorf("GORM query budget exceeded: got %d, maximum %d", got, max)
	}
}

// AssertNoFailures fails the test if any recorded GORM query returned an error.
func (q *Queries) AssertNoFailures(t testing.TB) {
	t.Helper()
	var failed int
	for _, item := range q.Snapshot() {
		if item.Failed {
			failed++
		}
	}
	if failed > 0 {
		t.Errorf("recorded %d failed GORM queries, want 0", failed)
	}
}

// TotalDuration returns the summed duration of all recorded GORM queries.
func (q *Queries) TotalDuration() time.Duration {
	var total time.Duration
	for _, item := range q.Snapshot() {
		total += item.Duration
	}
	return total
}

// SlowQueries returns all recorded queries whose duration meets or exceeds threshold.
func (q *Queries) SlowQueries(threshold time.Duration) []Query {
	var slow []Query
	for _, item := range q.Snapshot() {
		if item.Duration >= threshold {
			slow = append(slow, item)
		}
	}
	return slow
}
func (q *Queries) LogMode(logger.LogLevel) logger.Interface { return q }
func (q *Queries) Info(context.Context, string, ...any)     {}
func (q *Queries) Warn(context.Context, string, ...any)     {}
func (q *Queries) Error(context.Context, string, ...any)    {}
func (q *Queries) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	_, rows := fc()
	item := Query{Duration: time.Since(begin), Rows: rows, Failed: err != nil}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, item)
}
