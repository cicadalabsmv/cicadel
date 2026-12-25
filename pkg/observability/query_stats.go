package observability

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// QuerySummary is an immutable snapshot of per-request GORM query metrics.
// It deliberately excludes SQL text and bound values so secrets and personal
// data never enter metrics or logs.
type QuerySummary struct {
	Count         int
	SlowCount     int
	FailedCount   int
	TotalDuration time.Duration
	MaxDuration   time.Duration
	TotalRows     int64
}

// QueryStats collects concurrency-safe query diagnostics for one scope (such as
// an HTTP request or background job). Attach it to a context with WithQueryStats
// and install QueryLogger on your GORM session.
type QueryStats struct {
	mu      sync.Mutex
	summary QuerySummary
}

// Record appends one executed query's timing and outcome.
func (s *QueryStats) Record(duration time.Duration, rows int64, slow, failed bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.summary.Count++
	if slow {
		s.summary.SlowCount++
	}
	if failed {
		s.summary.FailedCount++
	}
	if duration > 0 {
		s.summary.TotalDuration += duration
		if duration > s.summary.MaxDuration {
			s.summary.MaxDuration = duration
		}
	}
	if rows > 0 {
		s.summary.TotalRows += rows
	}
}

// Snapshot returns a point-in-time copy of the recorded query metrics.
func (s *QueryStats) Snapshot() QuerySummary {
	if s == nil {
		return QuerySummary{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summary
}

// Reset clears recorded metrics.
func (s *QueryStats) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.summary = QuerySummary{}
}

type queryStatsKey struct{}

// WithQueryStats attaches stats to ctx so QueryLogger records queries executed
// with ctx into stats.
func WithQueryStats(ctx context.Context, stats *QueryStats) context.Context {
	if stats == nil {
		return ctx
	}
	return context.WithValue(ctx, queryStatsKey{}, stats)
}

// QueryStatsFrom returns the QueryStats attached to ctx, if any.
func QueryStatsFrom(ctx context.Context) (*QueryStats, bool) {
	if ctx == nil {
		return nil, false
	}
	stats, ok := ctx.Value(queryStatsKey{}).(*QueryStats)
	return stats, ok && stats != nil
}

// QueryStatsOptions configures QueryStatsMiddleware.
type QueryStatsOptions struct {
	// Logger receives budget and slow-request warnings. Defaults to slog.Default.
	Logger *slog.Logger
	// MaxQueries logs a warning when a request executes more than MaxQueries
	// GORM queries (for detecting N+1 regressions). Zero disables the budget check.
	MaxQueries int
	// SlowRequestThreshold logs a warning when total database time for a request
	// exceeds this duration. Zero disables the threshold.
	SlowRequestThreshold time.Duration
	// OnComplete is invoked after the handler finishes with the request's final
	// QuerySummary, e.g. to export metrics or inspect counts in tests.
	OnComplete func(ctx context.Context, r *http.Request, summary QuerySummary)
}

// QueryStatsMiddleware attaches a fresh QueryStats to each request context,
// warns when query budgets or database-time thresholds are exceeded, and
// invokes OnComplete with the final summary.
func QueryStatsMiddleware(opts QueryStatsOptions) func(http.Handler) http.Handler {
	baseLogger := opts.Logger
	if baseLogger == nil {
		baseLogger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			stats := &QueryStats{}
			req := r.WithContext(WithQueryStats(r.Context(), stats))
			next.ServeHTTP(w, req)
			summary := stats.Snapshot()
			overBudget := opts.MaxQueries > 0 && summary.Count > opts.MaxQueries
			slowTotal := opts.SlowRequestThreshold > 0 && summary.TotalDuration > opts.SlowRequestThreshold
			if overBudget || slowTotal {
				logger := Logger(req.Context(), baseLogger)
				logger.WarnContext(req.Context(), "database query budget exceeded",
					"method", r.Method,
					"path", r.URL.Path,
					"queries", summary.Count,
					"max_queries", opts.MaxQueries,
					"slow_queries", summary.SlowCount,
					"failed_queries", summary.FailedCount,
					"db_duration", summary.TotalDuration,
					"max_query_duration", summary.MaxDuration,
				)
			}
			if opts.OnComplete != nil {
				opts.OnComplete(req.Context(), req, summary)
			}
		})
	}
}
