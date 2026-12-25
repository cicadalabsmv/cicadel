package observability

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"
)

// QueryLogger reports query timing and outcomes without SQL text or arguments.
// Assign to db.Logger; normal queries use DEBUG, slow queries WARN and failures
// ERROR. GORM ErrRecordNotFound is a normal application outcome.
type QueryLogger struct {
	Logger        *slog.Logger
	SlowThreshold time.Duration
	Alias         string
	level         gormlog.LogLevel
}

// NewAliasQueryLogger labels and records one named PostgreSQL alias.
func NewAliasQueryLogger(logger *slog.Logger, slow time.Duration, alias string) *QueryLogger {
	q := NewQueryLogger(logger, slow)
	q.Alias = alias
	return q
}

func NewQueryLogger(logger *slog.Logger, slow time.Duration) *QueryLogger {
	if logger == nil {
		logger = slog.Default()
	}
	if slow <= 0 {
		slow = 200 * time.Millisecond
	}
	return &QueryLogger{Logger: logger, SlowThreshold: slow, level: gormlog.Info}
}
func (q *QueryLogger) LogMode(level gormlog.LogLevel) gormlog.Interface {
	copy := *q
	copy.level = level
	return &copy
}

// ParamsFilter implements GORM's optional ParamsFilter interface so GORM does
// not spend CPU/memory interpolating SQL text or bind parameters when
// QueryLogger only reads RowsAffected from Trace's callback.
func (q *QueryLogger) ParamsFilter(_ context.Context, _ string, _ ...any) (string, []any) {
	return "", nil
}

// GORM's free-form format strings may contain values. Lifecycle timing is
// reported exclusively through Trace rather than forwarding those strings.
func (q *QueryLogger) Info(context.Context, string, ...interface{})  {}
func (q *QueryLogger) Warn(context.Context, string, ...interface{})  {}
func (q *QueryLogger) Error(context.Context, string, ...interface{}) {}
func (q *QueryLogger) Trace(ctx context.Context, begin time.Time, result func() (string, int64), err error) {
	elapsed := time.Since(begin)
	failed := err != nil && !errors.Is(err, gorm.ErrRecordNotFound)
	slow := !failed && elapsed > q.SlowThreshold
	stats, hasStats := QueryStatsFrom(ctx)
	aliases, hasAliasStats := AliasQueryStatsFrom(ctx)
	recordAlias := hasAliasStats && q.Alias != ""

	level := slog.LevelDebug
	levelAllowed := q.level != gormlog.Silent
	if levelAllowed {
		if failed {
			if q.level < gormlog.Error {
				levelAllowed = false
			} else {
				level = slog.LevelError
			}
		} else if slow {
			if q.level < gormlog.Warn {
				levelAllowed = false
			} else {
				level = slog.LevelWarn
			}
		} else if q.level < gormlog.Info {
			levelAllowed = false
		}
	}

	baseLogger := q.Logger
	if baseLogger == nil {
		baseLogger = slog.Default()
	}
	willLog := levelAllowed && baseLogger.Enabled(ctx, level)
	if !hasStats && !recordAlias && !willLog {
		return
	}

	_, rows := result()
	if hasStats {
		stats.Record(elapsed, rows, slow, failed)
	}
	if recordAlias {
		aliases.Record(q.Alias, elapsed, rows, slow, failed)
	}
	if !willLog {
		return
	}

	id := RequestID(ctx)
	switch {
	case id != "" && q.Alias != "":
		baseLogger.LogAttrs(ctx, level, "database query",
			slog.String("request_id", id),
			slog.Duration("duration", elapsed),
			slog.Int64("rows", rows),
			slog.Bool("failed", failed),
			slog.String("database_alias", q.Alias),
		)
	case id != "":
		baseLogger.LogAttrs(ctx, level, "database query",
			slog.String("request_id", id),
			slog.Duration("duration", elapsed),
			slog.Int64("rows", rows),
			slog.Bool("failed", failed),
		)
	case q.Alias != "":
		baseLogger.LogAttrs(ctx, level, "database query",
			slog.Duration("duration", elapsed),
			slog.Int64("rows", rows),
			slog.Bool("failed", failed),
			slog.String("database_alias", q.Alias),
		)
	default:
		baseLogger.LogAttrs(ctx, level, "database query",
			slog.Duration("duration", elapsed),
			slog.Int64("rows", rows),
			slog.Bool("failed", failed),
		)
	}
}
