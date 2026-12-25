package apptest

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"
)

// BuildFunc matches a standard generated project.Build entrypoint.
type BuildFunc func(context.Context, ...string) (management.Manager, func(), error)

// ProjectOptions configures StartProject and Project.
type ProjectOptions struct {
	// Env sets additional environment variables or overrides the test defaults
	// before invoking buildFn.
	Env map[string]string
	// SkipMigrate skips running "migrate" and "syncpermissions" during setup.
	SkipMigrate bool
	// MaxQueriesPerRequest fails the test whenever a request sent through
	// Client() or NewClient() executes more than this many GORM queries.
	MaxQueriesPerRequest int
}

// ProjectHarness holds a running Cicadel application backed by an isolated,
// disposable database and per-request query statistics.
type ProjectHarness struct {
	Manager     management.Manager
	App         *cicadel.Application
	DB          *gorm.DB
	DatabaseURL string
	Database    *postgres.Database

	tb                   testing.TB
	stats                *observability.QueryStats
	maxQueriesPerRequest int
	defaultClient        *Client
}

// Project starts a Cicadel project for testing using StartProject with default options.
// Because StartProject configures process environment variables via t.Setenv,
// do not call t.Parallel() in a test (or ancestor test) that calls Project.
func Project(t testing.TB, buildFn BuildFunc, opts ...ProjectOptions) *ProjectHarness {
	t.Helper()
	return StartProject(t, buildFn, opts...)
}

// StartProject provisions a disposable database via NewDatabase,
// activates the fast test-only password hashing profile for the lifetime of t
// (never enabled in production builds), sets safe test environment defaults
// (DATABASE_URL, CICADEL_DEBUG=true, CICADEL_SECURE_COOKIES=false,
// CICADEL_ALLOWED_HOSTS=testserver, and CICADEL_SECRET_KEY if unset) plus any
// opts.Env overrides via t.Setenv, calls buildFn, runs recorded migrations
// (unless SkipMigrate), starts the application via FromManager, syncs
// permissions if the project defines syncpermissions, and registers cleanup in
// LIFO order.
//
// Because project.Build reads process environment variables and StartProject
// sets them with t.Setenv, do not call t.Parallel() in a test (or ancestor
// test) that uses StartProject; Go's testing package panics if t.Parallel()
// and t.Setenv are combined. For parallel tests that inject dependencies
// directly without mutating process environment variables, use apptest.New
// with postgres.New or apptest.MigratedDB.
func StartProject(t testing.TB, buildFn BuildFunc, opts ...ProjectOptions) *ProjectHarness {
	t.Helper()
	if buildFn == nil {
		t.Fatal("apptest: StartProject requires a build function")
	}
	if testing.Testing() {
		t.Cleanup(security.EnableFastTestPasswordHashing())
	}

	var opt ProjectOptions
	for _, o := range opts {
		if o.Env != nil {
			if opt.Env == nil {
				opt.Env = make(map[string]string, len(o.Env))
			}
			for k, v := range o.Env {
				opt.Env[k] = v
			}
		}
		if o.SkipMigrate {
			opt.SkipMigrate = true
		}
		if o.MaxQueriesPerRequest > 0 {
			opt.MaxQueriesPerRequest = o.MaxQueriesPerRequest
		}
	}

	fixture := NewDatabase(t)

	env := map[string]string{
		"DATABASE_URL":           fixture.URL,
		"CICADEL_DEBUG":          "true",
		"CICADEL_SECURE_COOKIES": "false",
		"CICADEL_ALLOWED_HOSTS":  "testserver",
	}
	if os.Getenv("CICADEL_SECRET_KEY") == "" {
		env["CICADEL_SECRET_KEY"] = TestSecretKey
	}
	for k, v := range opt.Env {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Setenv(k, env[k])
	}

	manager, closeFn, err := buildFn(t.Context())
	if err != nil {
		t.Fatalf("apptest: build project: %v", err)
	}
	if closeFn != nil {
		t.Cleanup(closeFn)
	}

	installQueryStatsLogger(manager.DB)
	if manager.Databases != nil {
		for _, alias := range manager.Databases.Names() {
			if db, dbErr := manager.Databases.For(alias); dbErr == nil {
				installQueryStatsLogger(db)
			}
		}
	}

	if !opt.SkipMigrate {
		if err := manager.Run(t.Context(), []string{"migrate"}); err != nil {
			t.Fatalf("apptest: migrate project: %v", err)
		}
	}

	app := FromManager(t, manager)

	if !opt.SkipMigrate {
		if syncCmd := manager.Commands["syncpermissions"]; syncCmd != nil {
			if err := syncCmd(app.Context(t.Context()), nil); err != nil {
				t.Fatalf("apptest: sync permissions: %v", err)
			}
		}
	}

	db := manager.DB
	if db == nil {
		db = fixture.DB
	}
	h := &ProjectHarness{
		Manager:              manager,
		App:                  app,
		DB:                   db,
		DatabaseURL:          fixture.URL,
		Database:             fixture,
		tb:                   t,
		stats:                &observability.QueryStats{},
		maxQueriesPerRequest: opt.MaxQueriesPerRequest,
	}
	h.defaultClient = h.NewClient()
	return h
}

// Client returns the harness's shared default HTTP client. Its cookie jar
// persists across calls within the test.
func (h *ProjectHarness) Client() *Client {
	return h.defaultClient
}

// NewClient returns a new HTTP client with an isolated cookie jar wired
// through the harness's query-tracking handler.
func (h *ProjectHarness) NewClient() *Client {
	c := NewClient(h.handler())
	c.queryStats = h.stats
	return c
}

// QueryStats returns the harness's cumulative query statistics recorder for
// requests executed through Client() and NewClient().
func (h *ProjectHarness) QueryStats() *observability.QueryStats {
	return h.stats
}

// AssertMaxQueries runs fn and fails the test if requests made through the
// harness execute more than max GORM queries.
func (h *ProjectHarness) AssertMaxQueries(t testing.TB, max int, fn func()) {
	t.Helper()
	if max < 0 {
		t.Fatal("apptest: query budget must not be negative")
	}
	if fn == nil {
		t.Fatal("apptest: AssertMaxQueries requires a function")
	}
	before := h.stats.Snapshot().Count
	fn()
	got := h.stats.Snapshot().Count - before
	if got > max {
		t.Errorf("GORM query budget exceeded: got %d, maximum %d", got, max)
	}
}

// AssertCRUD delegates to apptest.AssertCRUD, defaulting Client, QueryStats,
// and MaxQueries from the harness when unset on spec.
func (h *ProjectHarness) AssertCRUD(t testing.TB, spec CRUDSpec) {
	t.Helper()
	if spec.Client == nil {
		spec.Client = h.Client()
	}
	if spec.QueryStats == nil {
		spec.QueryStats = h.stats
	}
	if spec.MaxQueries == 0 && h.maxQueriesPerRequest > 0 {
		spec.MaxQueries = h.maxQueriesPerRequest
	}
	AssertCRUD(t, spec)
}

func (h *ProjectHarness) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqStats := &observability.QueryStats{}
		ctx := observability.WithQueryStats(r.Context(), reqStats)
		h.App.ServeHTTP(w, r.WithContext(ctx))
		summary := reqStats.Snapshot()
		recordSummary(h.stats, summary)
		if h.maxQueriesPerRequest > 0 && summary.Count > h.maxQueriesPerRequest {
			h.tb.Errorf("request %s %s executed %d GORM queries, maximum %d", r.Method, r.URL.Path, summary.Count, h.maxQueriesPerRequest)
		}
	})
}

func recordSummary(dst *observability.QueryStats, s observability.QuerySummary) {
	if dst == nil || s.Count <= 0 {
		return
	}
	if s.Count == 1 {
		dst.Record(s.TotalDuration, s.TotalRows, s.SlowCount > 0, s.FailedCount > 0)
		return
	}
	dst.Record(s.MaxDuration, s.TotalRows, s.SlowCount > 0, s.FailedCount > 0)
	rem := s.TotalDuration - s.MaxDuration
	rest := time.Duration(s.Count - 1)
	per := rem / rest
	mod := rem % rest
	for i := 1; i < s.Count; i++ {
		d := per
		if time.Duration(i-1) < mod {
			d++
		}
		dst.Record(d, 0, i < s.SlowCount, i < s.FailedCount)
	}
}

func installQueryStatsLogger(db *gorm.DB) {
	if db == nil {
		return
	}
	switch db.Logger.(type) {
	case *observability.QueryLogger, *queryStatsLogger:
		return
	default:
		db.Logger = &queryStatsLogger{inner: db.Logger}
	}
}

type queryStatsLogger struct {
	inner gormlog.Interface
}

func (l *queryStatsLogger) LogMode(level gormlog.LogLevel) gormlog.Interface {
	if l.inner == nil {
		return l
	}
	return &queryStatsLogger{inner: l.inner.LogMode(level)}
}

func (l *queryStatsLogger) Info(ctx context.Context, msg string, data ...any) {
	if l.inner != nil {
		l.inner.Info(ctx, msg, data...)
	}
}

func (l *queryStatsLogger) Warn(ctx context.Context, msg string, data ...any) {
	if l.inner != nil {
		l.inner.Warn(ctx, msg, data...)
	}
}

func (l *queryStatsLogger) Error(ctx context.Context, msg string, data ...any) {
	if l.inner != nil {
		l.inner.Error(ctx, msg, data...)
	}
}

func (l *queryStatsLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if stats, ok := observability.QueryStatsFrom(ctx); ok {
		elapsed := time.Since(begin)
		failed := err != nil && !errors.Is(err, gorm.ErrRecordNotFound)
		_, rows := fc()
		stats.Record(elapsed, rows, false, failed)
	}
	if l.inner != nil {
		l.inner.Trace(ctx, begin, fc, err)
	}
}
