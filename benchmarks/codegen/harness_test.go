package codegenbench

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type benchHarness struct {
	DB       *gorm.DB
	Sessions *security.Sessions
	Stats    *observability.QueryStats
	App      *cicadel.Application
}

func openQueryStatsDB(t testing.TB, ddl string) (*gorm.DB, *observability.QueryStats) {
	t.Helper()
	f := postgres.New(t)
	if err := f.DB.Exec(ddl).Error; err != nil {
		t.Fatalf("exec ddl: %v", err)
	}
	stats := &observability.QueryStats{}
	qLogger := observability.NewQueryLogger(slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	db := f.DB.Session(&gorm.Session{Logger: qLogger})
	return db, stats
}

func setupB1DB(t testing.TB) (*gorm.DB, *observability.QueryStats) {
	t.Helper()
	return openQueryStatsDB(t, `
	CREATE TABLE bench_blog_categories (
		id BIGSERIAL PRIMARY KEY,
		name VARCHAR(120) NOT NULL,
		slug VARCHAR(120) NOT NULL UNIQUE,
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE TABLE bench_blog_posts (
		id BIGSERIAL PRIMARY KEY,
		category_id BIGINT REFERENCES bench_blog_categories(id),
		author_id BIGINT NOT NULL,
		title VARCHAR(200) NOT NULL,
		slug VARCHAR(200) NOT NULL,
		body TEXT NOT NULL,
		published BOOLEAN NOT NULL DEFAULT FALSE,
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`)
}

func setupB2DB(t testing.TB) (*gorm.DB, *observability.QueryStats) {
	t.Helper()
	return openQueryStatsDB(t, `
	CREATE TABLE bench_saas_workspaces (
		id BIGSERIAL PRIMARY KEY,
		name VARCHAR(120) NOT NULL,
		slug VARCHAR(120) NOT NULL UNIQUE,
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE TABLE bench_saas_projects (
		id BIGSERIAL PRIMARY KEY,
		tenant_id BIGINT NOT NULL,
		owner_id BIGINT NOT NULL,
		name VARCHAR(160) NOT NULL,
		code VARCHAR(40) NOT NULL,
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE TABLE bench_saas_tasks (
		id BIGSERIAL PRIMARY KEY,
		tenant_id BIGINT NOT NULL,
		owner_id BIGINT NOT NULL,
		project_id BIGINT NOT NULL REFERENCES bench_saas_projects(id),
		title VARCHAR(200) NOT NULL,
		status VARCHAR(32) NOT NULL DEFAULT 'open',
		priority VARCHAR(32) NOT NULL DEFAULT 'normal',
		notes TEXT NOT NULL DEFAULT '',
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`)
}

func setupB3DB(t testing.TB) (*gorm.DB, *observability.QueryStats) {
	t.Helper()
	return openQueryStatsDB(t, `
	CREATE TABLE bench_catalog_products (
		id BIGSERIAL PRIMARY KEY,
		name VARCHAR(200) NOT NULL,
		sku VARCHAR(64) NOT NULL,
		price_cents BIGINT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		published BOOLEAN NOT NULL DEFAULT FALSE,
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`)
}

func buildBenchApp(t testing.TB, db *gorm.DB, stats *observability.QueryStats, buildRoutes func(*security.Sessions) ([]urls.Route, error)) *benchHarness {
	t.Helper()
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	messages := flash.New(sessions)

	routes, err := buildRoutes(sessions)
	if err != nil {
		t.Fatalf("buildRoutes: %v", err)
	}
	routes = append(routes,
		urls.Path("POST", "/test-login", "test_login", func(w http.ResponseWriter, r *http.Request) {
			uid, _ := strconv.ParseInt(r.FormValue("uid"), 10, 64)
			tid, _ := strconv.ParseInt(r.FormValue("tid"), 10, 64)
			sessions.Put(r.Context(), "uid", uid)
			sessions.Put(r.Context(), "tid", tid)
			sessions.Put(r.Context(), "role", r.FormValue("role"))
			w.WriteHeader(http.StatusNoContent)
		}),
		urls.Path("GET", "/accounts/login", "login", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>Login</title></head><body><form method="post"><input type="hidden" name="csrf_token" value="%s"></form></body></html>`, sessions.CSRFToken(r.Context()))
		}),
	)

	queryStatsMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(observability.WithQueryStats(r.Context(), stats)))
		})
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{{
		Name:   "bench",
		Routes: routes,
	}}, queryStatsMW, sessions.LoadAndSave, messages.Middleware, sessions.CSRF)

	return &benchHarness{
		DB:       db,
		Sessions: sessions,
		Stats:    stats,
		App:      app,
	}
}

func loginClient(t testing.TB, app *cicadel.Application, uid, tid int64, role string) *apptest.Client {
	t.Helper()
	c := apptest.NewClient(app)
	tok := c.CSRFToken(t, "/accounts/login")
	c.PostForm(t, "/test-login", url.Values{
		"uid":        {strconv.FormatInt(uid, 10)},
		"tid":        {strconv.FormatInt(tid, 10)},
		"role":       {role},
		"csrf_token": {tok},
	}).Status(t, http.StatusNoContent)
	return c
}
