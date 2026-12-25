package observability_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"
)

func TestQueryStatsMiddlewareOnPostgres(t *testing.T) {
	t.Parallel()
	fix := postgres.New(t)
	ctx := t.Context()

	if _, err := fix.SQL.ExecContext(ctx, `CREATE TABLE qs_items (id BIGSERIAL PRIMARY KEY, secret TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fix.SQL.ExecContext(ctx, `INSERT INTO qs_items (secret) VALUES ('super-secret-token-value')`); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	// Even with GORM logger at Warn (so normal queries do not emit debug logs),
	// QueryStats still counts every query on the request context.
	db := fix.DB.Session(&gorm.Session{
		Logger: observability.NewQueryLogger(logger, 50*time.Millisecond).LogMode(gormlog.Warn),
	})

	var mu sync.Mutex
	var summaries []observability.QuerySummary
	handler := observability.QueryStatsMiddleware(observability.QueryStatsOptions{
		Logger:     logger,
		MaxQueries: 2,
		OnComplete: func(_ context.Context, _ *http.Request, s observability.QuerySummary) {
			mu.Lock()
			summaries = append(summaries, s)
			mu.Unlock()
		},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := 1
		if r.URL.Path == "/nplusone" {
			n = 4
		}
		for range n {
			var s string
			_ = db.WithContext(r.Context()).Raw("SELECT secret FROM qs_items WHERE secret = ?", "super-secret-token-value").Scan(&s).Error
		}
		if r.URL.Path == "/fail" {
			_ = db.WithContext(r.Context()).Exec("SELECT * FROM qs_does_not_exist").Error
		}
		w.WriteHeader(http.StatusOK)
	}))

	// Run concurrent requests to verify per-request QueryStats isolation under -race.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/ok", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
		}()
	}
	wg.Wait()

	// Trigger N+1 budget warning.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nplusone", nil))

	// Trigger failed query counter.
	recFail := httptest.NewRecorder()
	handler.ServeHTTP(recFail, httptest.NewRequest(http.MethodGet, "/fail", nil))

	mu.Lock()
	got := append([]observability.QuerySummary(nil), summaries...)
	mu.Unlock()

	if len(got) != 6 {
		t.Fatalf("expected 6 summaries, got %d", len(got))
	}
	for i := 0; i < 4; i++ {
		if got[i].Count != 1 || got[i].FailedCount != 0 {
			t.Fatalf("concurrent /ok summary[%d] = %+v, want count=1 failed=0", i, got[i])
		}
	}
	if got[4].Count != 4 || got[4].TotalDuration <= 0 {
		t.Fatalf("/nplusone summary = %+v, want count=4 and positive duration", got[4])
	}
	if got[5].Count != 2 || got[5].FailedCount != 1 {
		t.Fatalf("/fail summary = %+v, want count=2 failed=1", got[5])
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "database query budget exceeded") {
		t.Fatalf("expected budget warning log, got:\n%s", logs)
	}
	if strings.Contains(logs, "super-secret-token-value") || strings.Contains(logs, "SELECT secret") {
		t.Fatalf("query stats/logger leaked SQL or bound value:\n%s", logs)
	}
}
