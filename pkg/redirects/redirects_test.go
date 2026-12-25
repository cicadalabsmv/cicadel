package redirects_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/redirects"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"gorm.io/gorm"
)

func newTestCache(t *testing.T) *cache.Client {
	t.Helper()
	backend, err := cache.NewMemoryBackend(1024, 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := cache.NewRegistry(map[string]cache.Alias{
		"default": {Backend: backend, Namespace: "redirects-test", Version: "v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := reg.Lookup("default")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func migrateRedirects(t *testing.T, db *gorm.DB, extraApps ...cicadel.App) *cicadel.Application {
	t.Helper()
	apps := append([]cicadel.App{redirects.Descriptor()}, extraApps...)
	app := apptest.New(t, apptest.Settings(), apps)
	if err := (management.Manager{App: app, DB: db}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return app
}

func TestDescriptorAndMigrations(t *testing.T) {
	d := redirects.Descriptor()
	if d.Name != "redirects" || d.Migrations == nil || d.Manifest == nil {
		t.Fatalf("unexpected descriptor: %+v", d)
	}
	if d.Manifest.Module != "github.com/cicadalabsmv/cicadel" || d.Manifest.API != cicadel.AppAPIVersion || !slices.Equal(d.Manifest.Providers, []string{"postgres"}) {
		t.Fatalf("unexpected manifest: %+v", d.Manifest)
	}

	db := postgres.New(t).DB
	app := migrateRedirects(t, db)
	mgr := management.Manager{App: app, DB: db}
	if err := mgr.Run(t.Context(), []string{"migrate", "verify"}); err != nil {
		t.Fatalf("migrate verify: %v", err)
	}
	if err := mgr.Run(t.Context(), []string{"migrate", "--target", "redirects=0", "--allow-data-loss"}); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if err := mgr.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatalf("migrate re-apply: %v", err)
	}
}

func TestNewValidation(t *testing.T) {
	db := postgres.New(t).DB
	if _, err := redirects.New(nil, redirects.Options{}); err == nil {
		t.Fatal("accepted nil db")
	}
	if _, err := redirects.New(db, redirects.Options{CacheTTL: -time.Second}); err == nil {
		t.Fatal("accepted negative CacheTTL")
	}
	for _, badHost := range []string{"", "*.example.com", "https://example.com", "example.com/path", "example.com?a=1", "user@example.com", "bad host"} {
		if _, err := redirects.New(db, redirects.Options{AllowedHosts: []string{badHost}}); err == nil {
			t.Errorf("accepted invalid AllowedHost %q", badHost)
		}
	}
	if _, err := redirects.New(db, redirects.Options{AllowedHosts: []string{"Example.COM", "docs.example.com:8443"}}); err != nil {
		t.Fatalf("rejected valid AllowedHosts: %v", err)
	}
}

func TestCRUDAndValidation(t *testing.T) {
	db := postgres.New(t).DB
	migrateRedirects(t, db)

	svc, err := redirects.New(db, redirects.Options{
		AllowedHosts: []string{"partner.example.com", "docs.example.com:8443"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if svc.App().Name != "redirects" {
		t.Fatalf("App().Name = %q", svc.App().Name)
	}

	ctx := t.Context()

	// Validation failures.
	invalid := []struct {
		name string
		r    redirects.Redirect
	}{
		{"empty old path", redirects.Redirect{OldPath: "", NewPath: "/new", StatusCode: 301, Active: true}},
		{"relative old path", redirects.Redirect{OldPath: "old", NewPath: "/new", StatusCode: 301, Active: true}},
		{"protocol-relative old path", redirects.Redirect{OldPath: "//evil.test/old", NewPath: "/new", StatusCode: 301, Active: true}},
		{"old path with query", redirects.Redirect{OldPath: "/old?a=1", NewPath: "/new", StatusCode: 301, Active: true}},
		{"old path with fragment", redirects.Redirect{OldPath: "/old#frag", NewPath: "/new", StatusCode: 301, Active: true}},
		{"old path with backslash", redirects.Redirect{OldPath: `/old\x`, NewPath: "/new", StatusCode: 301, Active: true}},
		{"old path with newline", redirects.Redirect{OldPath: "/old\n", NewPath: "/new", StatusCode: 301, Active: true}},
		{"status 0", redirects.Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 0, Active: true}},
		{"status 200", redirects.Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 200, Active: true}},
		{"status 303", redirects.Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 303, Active: true}},
		{"status 404", redirects.Redirect{OldPath: "/old", NewPath: "/new", StatusCode: 404, Active: true}},
		{"410 with new path", redirects.Redirect{OldPath: "/gone", NewPath: "/elsewhere", StatusCode: 410, Active: true}},
		{"301 empty new path", redirects.Redirect{OldPath: "/old", NewPath: "", StatusCode: 301, Active: true}},
		{"self loop exact", redirects.Redirect{OldPath: "/loop", NewPath: "/loop", StatusCode: 301, Active: true}},
		{"self loop with query", redirects.Redirect{OldPath: "/loop", NewPath: "/loop?x=1", StatusCode: 301, Active: true}},
		{"self loop with fragment", redirects.Redirect{OldPath: "/loop", NewPath: "/loop#top", StatusCode: 301, Active: true}},
		{"open redirect unapproved host", redirects.Redirect{OldPath: "/ext", NewPath: "https://evil.test/phish", StatusCode: 301, Active: true}},
		{"open redirect wrong port", redirects.Redirect{OldPath: "/ext", NewPath: "https://partner.example.com:9999/x", StatusCode: 301, Active: true}},
		{"open redirect credentials", redirects.Redirect{OldPath: "/ext", NewPath: "https://user:pass@partner.example.com/x", StatusCode: 301, Active: true}},
		{"protocol-relative new path", redirects.Redirect{OldPath: "/ext", NewPath: "//partner.example.com/x", StatusCode: 301, Active: true}},
		{"javascript scheme", redirects.Redirect{OldPath: "/ext", NewPath: "javascript:alert(1)", StatusCode: 301, Active: true}},
		{"backslash new path", redirects.Redirect{OldPath: "/ext", NewPath: `/\evil.test`, StatusCode: 301, Active: true}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Create(ctx, tc.r); !errors.Is(err, redirects.ErrInvalidRedirect) {
				t.Fatalf("Create(%s) err = %v, want ErrInvalidRedirect", tc.name, err)
			}
		})
	}

	// Local-only service rejects even partner.example.com.
	localOnly, err := redirects.New(db, redirects.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localOnly.Create(ctx, redirects.Redirect{
		OldPath: "/partner", NewPath: "https://partner.example.com/welcome", StatusCode: 301, Active: true,
	}); !errors.Is(err, redirects.ErrInvalidRedirect) {
		t.Fatalf("localOnly allowed cross-host redirect: %v", err)
	}

	// Valid creates: local active, local inactive, cross-host allowed, 410 gone.
	r1, err := svc.Create(ctx, redirects.Redirect{OldPath: "/old-a", NewPath: "/new-a", StatusCode: 301, Active: true})
	if err != nil || r1.ID <= 0 || !r1.Active || r1.CreatedAt.IsZero() {
		t.Fatalf("Create r1: %+v %v", r1, err)
	}
	r2, err := svc.Create(ctx, redirects.Redirect{OldPath: "/inactive", NewPath: "/target", StatusCode: 302, Active: false})
	if err != nil || r2.Active {
		t.Fatalf("Create inactive: %+v %v", r2, err)
	}
	r3, err := svc.Create(ctx, redirects.Redirect{OldPath: "/partner", NewPath: "https://PARTNER.example.com/docs?ref=1", StatusCode: 308, Active: true})
	if err != nil {
		t.Fatalf("Create cross-host: %v", err)
	}
	r4, err := svc.Create(ctx, redirects.Redirect{OldPath: "/removed", NewPath: "", StatusCode: 410, Active: true})
	if err != nil {
		t.Fatalf("Create 410: %v", err)
	}

	// Duplicate old_path fails at PostgreSQL unique constraint.
	if _, err := svc.Create(ctx, redirects.Redirect{OldPath: "/old-a", NewPath: "/other", StatusCode: 301, Active: true}); err == nil {
		t.Fatal("duplicate old_path succeeded")
	}

	// Get & List.
	got, err := svc.Get(ctx, r1.ID)
	if err != nil || got.OldPath != "/old-a" || got.NewPath != "/new-a" {
		t.Fatalf("Get: %+v %v", got, err)
	}
	if _, err := svc.Get(ctx, 999999); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing Get err = %v", err)
	}
	all, err := svc.List(ctx)
	if err != nil || len(all) != 4 {
		t.Fatalf("List: len=%d err=%v", len(all), err)
	}

	// Update.
	r1.OldPath = "/old-a-renamed"
	r1.NewPath = "/new-a-v2"
	r1.StatusCode = 307
	updated, err := svc.Update(ctx, *r1)
	if err != nil || updated.OldPath != "/old-a-renamed" || updated.StatusCode != 307 {
		t.Fatalf("Update: %+v %v", updated, err)
	}
	if _, err := svc.Update(ctx, redirects.Redirect{ID: 999999, OldPath: "/x", NewPath: "/y", StatusCode: 301}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing Update err = %v", err)
	}

	// Resolve checks active flag.
	if _, ok, err := svc.Resolve(ctx, "/inactive"); err != nil || ok {
		t.Fatalf("inactive resolved: ok=%v err=%v", ok, err)
	}
	if res, ok, err := svc.Resolve(ctx, "/partner"); err != nil || !ok || res.ID != r3.ID {
		t.Fatalf("resolve partner: %+v ok=%v err=%v", res, ok, err)
	}
	if res, ok, err := svc.Resolve(ctx, "/removed"); err != nil || !ok || res.ID != r4.ID || res.StatusCode != 410 {
		t.Fatalf("resolve 410: %+v ok=%v err=%v", res, ok, err)
	}

	// Delete.
	if err := svc.Delete(ctx, r4.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := svc.Delete(ctx, r4.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("second Delete err = %v", err)
	}
}

type flushTrackingWriter struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushTrackingWriter) Flush() {
	f.flushes++
	f.ResponseRecorder.Flush()
}

func TestMiddleware404FallbackStreamingAndPreserveQuery(t *testing.T) {
	db := postgres.New(t).DB
	migrateRedirects(t, db)

	capturedDB, queries := postgres.Capture(db)
	svc, err := redirects.New(capturedDB, redirects.Options{
		PreserveQuery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	for _, r := range []redirects.Redirect{
		{OldPath: "/m301", NewPath: "/dest-301", StatusCode: 301, Active: true},
		{OldPath: "/m302", NewPath: "/dest-302?fixed=1", StatusCode: 302, Active: true},
		{OldPath: "/m307", NewPath: "/dest-307#section", StatusCode: 307, Active: true},
		{OldPath: "/m308", NewPath: "/dest-308", StatusCode: 308, Active: true},
		{OldPath: "/m410", NewPath: "", StatusCode: 410, Active: true},
		{OldPath: "/disabled", NewPath: "/never", StatusCode: 301, Active: false},
		{OldPath: "/exists", NewPath: "/should-not-override", StatusCode: 301, Active: true},
	} {
		if _, err := svc.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /exists", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Origin", "app")
		_, _ = w.Write([]byte("live page"))
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		_ = response.Stream(w, "text/event-stream", func(out io.Writer) error {
			if _, err := io.WriteString(out, "data: one\n\n"); err != nil {
				return err
			}
			_, err := io.WriteString(out, "data: two\n\n")
			return err
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Custom-404", "original")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<h1>Custom 404</h1>"))
	})
	handler := svc.Middleware(mux)

	// 1. Existing 200 route is untouched and makes zero redirect DB queries.
	queries.Reset()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/exists", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "live page" || rec.Header().Get("X-Origin") != "app" {
		t.Fatalf("existing route altered: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	queries.AssertCount(t, 0)

	// 2. Streaming response preserves Flush / ResponseController without buffering.
	queries.Reset()
	fw := &flushTrackingWriter{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(fw, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if fw.Code != http.StatusOK || fw.flushes < 2 || !strings.Contains(fw.Body.String(), "data: two") {
		t.Fatalf("streaming broken: code=%d flushes=%d body=%q", fw.Code, fw.flushes, fw.Body.String())
	}
	queries.AssertCount(t, 0)

	// 3. POST returning 404 is never intercepted.
	queries.Reset()
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/m301", nil))
	if postRec.Code != http.StatusNotFound || postRec.Header().Get("Location") != "" {
		t.Fatalf("POST intercepted: %d %v", postRec.Code, postRec.Header())
	}
	queries.AssertCount(t, 0)

	// 4. 301/302/307/308 redirects with PreserveQuery rules.
	for _, tc := range []struct {
		method string
		req    string
		code   int
		loc    string
	}{
		{http.MethodGet, "/m301?utm=1&b=2", 301, "/dest-301?utm=1&b=2"},
		{http.MethodHead, "/m301?a=1", 301, "/dest-301?a=1"},
		{http.MethodGet, "/m302?ignored=1", 302, "/dest-302?fixed=1"},
		{http.MethodGet, "/m307?a=1", 307, "/dest-307?a=1#section"},
		{http.MethodGet, "/m308", 308, "/dest-308"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.req, nil))
		if w.Code != tc.code || w.Header().Get("Location") != tc.loc {
			t.Errorf("%s %s -> code=%d loc=%q, want code=%d loc=%q", tc.method, tc.req, w.Code, w.Header().Get("Location"), tc.code, tc.loc)
		}
		if w.Header().Get("X-Custom-404") != "" {
			t.Errorf("%s %s leaked 404 header", tc.method, tc.req)
		}
		if tc.method == http.MethodHead && w.Body.Len() != 0 {
			t.Errorf("HEAD %s wrote body %q", tc.req, w.Body.String())
		}
	}

	// 5. 410 Gone (GET and HEAD).
	gRec := httptest.NewRecorder()
	handler.ServeHTTP(gRec, httptest.NewRequest(http.MethodGet, "/m410", nil))
	if gRec.Code != http.StatusGone || gRec.Header().Get("X-Content-Type-Options") != "nosniff" || gRec.Header().Get("X-Custom-404") != "" {
		t.Fatalf("GET 410: %d %v", gRec.Code, gRec.Header())
	}
	hRec := httptest.NewRecorder()
	handler.ServeHTTP(hRec, httptest.NewRequest(http.MethodHead, "/m410", nil))
	if hRec.Code != http.StatusGone || hRec.Body.Len() != 0 {
		t.Fatalf("HEAD 410: %d body=%q", hRec.Code, hRec.Body.String())
	}

	// 6. Unmatched and inactive 404s replay original 404 headers and body verbatim.
	for _, p := range []string{"/no-such-page", "/disabled"} {
		uRec := httptest.NewRecorder()
		handler.ServeHTTP(uRec, httptest.NewRequest(http.MethodGet, p, nil))
		if uRec.Code != http.StatusNotFound || uRec.Header().Get("X-Custom-404") != "original" || uRec.Body.String() != "<h1>Custom 404</h1>" {
			t.Fatalf("unmatched 404 %s: %d %v %q", p, uRec.Code, uRec.Header(), uRec.Body.String())
		}
	}

	// 7. PreserveQuery: false drops incoming query string.
	noQuerySvc, err := redirects.New(db, redirects.Options{PreserveQuery: false})
	if err != nil {
		t.Fatal(err)
	}
	nqRec := httptest.NewRecorder()
	noQuerySvc.Middleware(mux).ServeHTTP(nqRec, httptest.NewRequest(http.MethodGet, "/m301?drop=1", nil))
	if nqRec.Code != 301 || nqRec.Header().Get("Location") != "/dest-301" {
		t.Fatalf("PreserveQuery=false: %d loc=%q", nqRec.Code, nqRec.Header().Get("Location"))
	}

	// 8. Defense-in-depth: tampered DB row with external host is refused on 404.
	if err := db.Exec(`INSERT INTO redirects_redirects (old_path, new_path, status_code, active) VALUES ('/tampered', 'https://evil.test/pwn', 301, true)`).Error; err != nil {
		t.Fatal(err)
	}
	tRec := httptest.NewRecorder()
	handler.ServeHTTP(tRec, httptest.NewRequest(http.MethodGet, "/tampered", nil))
	if tRec.Code != http.StatusNotFound || tRec.Header().Get("Location") != "" {
		t.Fatalf("tampered open redirect was served: %d %v", tRec.Code, tRec.Header())
	}
}

func TestCacheHitMissInvalidationAndRollbackSafety(t *testing.T) {
	db := postgres.New(t).DB
	migrateRedirects(t, db)

	capturedDB, queries := postgres.Capture(db)
	c := newTestCache(t)
	svc, err := redirects.New(capturedDB, redirects.Options{
		Cache:    c,
		CacheTTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	// 1. Negative miss caching.
	queries.Reset()
	if _, ok, err := svc.Resolve(ctx, "/future"); err != nil || ok {
		t.Fatalf("initial miss: ok=%v err=%v", ok, err)
	}
	queries.AssertCount(t, 1)
	if _, ok, err := svc.Resolve(ctx, "/future"); err != nil || ok {
		t.Fatalf("cached miss: ok=%v err=%v", ok, err)
	}
	queries.AssertCount(t, 1) // 0 additional SQL queries!

	// 2. Rolled-back Create must NOT invalidate cached negative miss or insert row.
	rollbackErr := errors.New("abort transaction")
	err = database.Atomic(ctx, capturedDB, func(tx *gorm.DB) error {
		if _, err := svc.WithDB(tx).Create(ctx, redirects.Redirect{
			OldPath: "/future", NewPath: "/rolled-back", StatusCode: 301, Active: true,
		}); err != nil {
			return err
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("expected rollbackErr, got %v", err)
	}
	queries.Reset()
	if _, ok, err := svc.Resolve(ctx, "/future"); err != nil || ok {
		t.Fatalf("after rollback: ok=%v err=%v", ok, err)
	}
	queries.AssertCount(t, 0) // Negative cache entry remained intact!

	// 3. Committed Create invalidates cached negative miss.
	created, err := svc.Create(ctx, redirects.Redirect{
		OldPath: "/future", NewPath: "/now", StatusCode: 301, Active: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	queries.Reset()
	got, ok, err := svc.Resolve(ctx, "/future")
	if err != nil || !ok || got.NewPath != "/now" {
		t.Fatalf("after create: %+v ok=%v err=%v", got, ok, err)
	}
	queries.AssertCount(t, 1)
	// Second Resolve hits positive cache.
	got, ok, err = svc.Resolve(ctx, "/future")
	if err != nil || !ok || got.NewPath != "/now" {
		t.Fatalf("cached hit: %+v ok=%v err=%v", got, ok, err)
	}
	queries.AssertCount(t, 1)

	// 4. Rolled-back savepoint inside Atomic discards inner invalidation while keeping outer commit hook.
	if _, ok, err := svc.Resolve(ctx, "/outer-path"); err != nil || ok {
		t.Fatal(ok, err)
	}
	err = database.Atomic(ctx, capturedDB, func(tx *gorm.DB) error {
		if _, err := svc.WithDB(tx).Create(ctx, redirects.Redirect{
			OldPath: "/outer-path", NewPath: "/outer-dest", StatusCode: 301, Active: true,
		}); err != nil {
			return err
		}
		_ = database.Atomic(ctx, tx, func(sp *gorm.DB) error {
			if err := svc.WithDB(sp).Delete(ctx, created.ID); err != nil {
				return err
			}
			return rollbackErr
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// /outer-path was invalidated on commit and now resolves.
	if got, ok, err := svc.Resolve(ctx, "/outer-path"); err != nil || !ok || got.NewPath != "/outer-dest" {
		t.Fatalf("outer commit: %+v ok=%v err=%v", got, ok, err)
	}
	// /future savepoint rolled back: positive cache entry is still untouched (0 SQL queries)!
	queries.Reset()
	if got, ok, err := svc.Resolve(ctx, "/future"); err != nil || !ok || got.NewPath != "/now" {
		t.Fatalf("after savepoint rollback: %+v ok=%v err=%v", got, ok, err)
	}
	queries.AssertCount(t, 0)

	// 5. Update renaming OldPath invalidates BOTH previous and new OldPath keys.
	if _, ok, err := svc.Resolve(ctx, "/renamed"); err != nil || ok {
		t.Fatal(ok, err)
	}
	created.OldPath = "/renamed"
	created.NewPath = "/renamed-dest"
	if _, err := svc.Update(ctx, *created); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := svc.Resolve(ctx, "/future"); err != nil || ok {
		t.Fatalf("old path still cached after rename: ok=%v err=%v", ok, err)
	}
	if got, ok, err := svc.Resolve(ctx, "/renamed"); err != nil || !ok || got.NewPath != "/renamed-dest" {
		t.Fatalf("new path not resolved after rename: %+v ok=%v err=%v", got, ok, err)
	}

	// 6. Delete invalidates cached positive hit.
	if err := svc.Delete(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := svc.Resolve(ctx, "/renamed"); err != nil || ok {
		t.Fatalf("deleted path still cached: ok=%v err=%v", ok, err)
	}
}

func TestConcurrentResolveAndMiddlewareRace(t *testing.T) {
	db := postgres.New(t).DB
	migrateRedirects(t, db)
	svc, err := redirects.New(db, redirects.Options{Cache: newTestCache(t), PreserveQuery: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for i := range 5 {
		if _, err := svc.Create(ctx, redirects.Redirect{
			OldPath:    fmt.Sprintf("/race-%d", i),
			NewPath:    fmt.Sprintf("/target-%d", i),
			StatusCode: 301,
			Active:     true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	handler := svc.Middleware(http.NotFoundHandler())
	var wg sync.WaitGroup
	for i := range 20 {
		idx := i % 5
		wg.Go(func() {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/race-%d?k=v", idx), nil))
			if rec.Code != 301 {
				t.Errorf("code = %d, want 301", rec.Code)
			}
			_, _, _ = svc.Resolve(ctx, "/missing")
		})
	}
	wg.Wait()
}

type adminStaff struct{}

func (adminStaff) Member(r *http.Request) (admin.Member, bool) {
	if r.Header.Get("X-User") == "ada" {
		return admin.Member{ID: 1, Name: "ada"}, true
	}
	return admin.Member{}, false
}

func (adminStaff) HasPermission(_ context.Context, m admin.Member, _ string) (bool, error) {
	return m.ID == 1, nil
}

func TestAdminIntegrationAndCacheInvalidation(t *testing.T) {
	db := postgres.New(t).DB
	c := newTestCache(t)
	svc, err := redirects.New(db, redirects.Options{
		Cache:         c,
		AllowedHosts:  []string{"docs.example.com"},
		PreserveQuery: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := redirects.RegisterAdmin(nil, svc); err == nil {
		t.Fatal("accepted nil site")
	}

	site, err := admin.NewSite(admin.SiteConfig{
		DB:         db,
		Staff:      adminStaff{},
		CSRFToken:  func(context.Context) string { return "csrf-token" },
		Title:      "Back office",
		Middleware: []cicadel.Middleware{func(next http.Handler) http.Handler { return next }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := redirects.RegisterAdmin(site, nil); err == nil {
		t.Fatal("accepted nil service")
	}
	if err := redirects.RegisterAdmin(site, svc); err != nil {
		t.Fatal(err)
	}

	app := migrateRedirects(t, db, site.App())
	send := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req := httptest.NewRequest(method, path, body)
		req.Host = "testserver"
		req.Header.Set("X-User", "ada")
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	ctx := t.Context()

	// Seed negative cache miss for /legacy before creating via admin.
	if _, ok, err := svc.Resolve(ctx, "/legacy"); err != nil || ok {
		t.Fatal(ok, err)
	}

	// 1. Admin Create: valid active 301 invalidates cached miss.
	res := send(http.MethodPost, "/admin/redirects/new", url.Values{
		"OldPath":    {"/legacy"},
		"NewPath":    {"/modern"},
		"StatusCode": {"301"},
		"Active":     {"on"},
	})
	if res.Code != http.StatusSeeOther {
		t.Fatalf("admin create 301 = %d: %s", res.Code, res.Body.String())
	}
	if got, ok, err := svc.Resolve(ctx, "/legacy"); err != nil || !ok || got.NewPath != "/modern" {
		t.Fatalf("resolve after admin create: %+v ok=%v err=%v", got, ok, err)
	}

	// 2. Admin Create: inactive redirect (Active omitted) persists Active=false.
	res = send(http.MethodPost, "/admin/redirects/new", url.Values{
		"OldPath":    {"/draft-old"},
		"NewPath":    {"/draft-new"},
		"StatusCode": {"302"},
	})
	if res.Code != http.StatusSeeOther {
		t.Fatalf("admin create inactive = %d: %s", res.Code, res.Body.String())
	}
	if _, ok, err := svc.Resolve(ctx, "/draft-old"); err != nil || ok {
		t.Fatalf("inactive admin redirect resolved as active: ok=%v err=%v", ok, err)
	}

	// 3. Admin Create: 410 Gone with empty NewPath succeeds.
	res = send(http.MethodPost, "/admin/redirects/new", url.Values{
		"OldPath":    {"/dead-link"},
		"NewPath":    {""},
		"StatusCode": {"410"},
		"Active":     {"on"},
	})
	if res.Code != http.StatusSeeOther {
		t.Fatalf("admin create 410 = %d: %s", res.Code, res.Body.String())
	}

	// 4. Admin Create validation rejections return 422.
	for _, tc := range []struct {
		name string
		form url.Values
	}{
		{"open redirect", url.Values{"OldPath": {"/bad1"}, "NewPath": {"https://evil.test/x"}, "StatusCode": {"301"}, "Active": {"on"}}},
		{"self loop", url.Values{"OldPath": {"/bad2"}, "NewPath": {"/bad2"}, "StatusCode": {"301"}, "Active": {"on"}}},
		{"410 with new path", url.Values{"OldPath": {"/bad3"}, "NewPath": {"/nope"}, "StatusCode": {"410"}, "Active": {"on"}}},
		{"old path with query", url.Values{"OldPath": {"/bad4?a=1"}, "NewPath": {"/ok"}, "StatusCode": {"301"}, "Active": {"on"}}},
		{"301 empty new path", url.Values{"OldPath": {"/bad5"}, "NewPath": {""}, "StatusCode": {"301"}, "Active": {"on"}}},
	} {
		r := send(http.MethodPost, "/admin/redirects/new", tc.form)
		if r.Code != http.StatusUnprocessableEntity {
			t.Errorf("admin invalid %s: status=%d, want 422", tc.name, r.Code)
		}
	}

	// 5. Admin List: search, filters (Active & StatusCode), ordering.
	list := send(http.MethodGet, "/admin/redirects/?q=modern", nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "/legacy") || strings.Contains(list.Body.String(), "/dead-link") {
		t.Fatalf("search list: %d %s", list.Code, list.Body.String())
	}
	filtActive := send(http.MethodGet, "/admin/redirects/?Active=false", nil)
	if filtActive.Code != 200 || !strings.Contains(filtActive.Body.String(), "/draft-old") || strings.Contains(filtActive.Body.String(), "/legacy") {
		t.Fatalf("Active=false filter: %d %s", filtActive.Code, filtActive.Body.String())
	}
	filtStatus := send(http.MethodGet, "/admin/redirects/?StatusCode=410&o=-OldPath", nil)
	if filtStatus.Code != 200 || !strings.Contains(filtStatus.Body.String(), "/dead-link") || strings.Contains(filtStatus.Body.String(), "/legacy") {
		t.Fatalf("StatusCode=410 filter: %d %s", filtStatus.Code, filtStatus.Body.String())
	}

	// 6. Admin Edit page displays read-only ID, CreatedAt, UpdatedAt; Update renames OldPath and invalidates both keys.
	all, err := svc.List(ctx)
	if err != nil || len(all) != 3 {
		t.Fatalf("list = %d err=%v", len(all), err)
	}
	var legacyID, draftID, deadID int64
	for _, r := range all {
		switch r.OldPath {
		case "/legacy":
			legacyID = r.ID
		case "/draft-old":
			draftID = r.ID
		case "/dead-link":
			deadID = r.ID
		}
	}
	editPage := send(http.MethodGet, "/admin/redirects/"+strconv.FormatInt(legacyID, 10), nil)
	if editPage.Code != 200 ||
		!strings.Contains(editPage.Body.String(), `data-readonly="ID"`) ||
		!strings.Contains(editPage.Body.String(), `data-readonly="CreatedAt"`) ||
		!strings.Contains(editPage.Body.String(), `data-readonly="UpdatedAt"`) {
		t.Fatalf("edit page missing read-only fields: %d %s", editPage.Code, editPage.Body.String())
	}

	// Prime cache for /legacy-v2 as negative miss and /legacy as positive hit.
	if _, ok, _ := svc.Resolve(ctx, "/legacy"); !ok {
		t.Fatal("expected /legacy hit")
	}
	if _, ok, _ := svc.Resolve(ctx, "/legacy-v2"); ok {
		t.Fatal("expected /legacy-v2 miss")
	}

	upd := send(http.MethodPost, "/admin/redirects/"+strconv.FormatInt(legacyID, 10), url.Values{
		"OldPath":    {"/legacy-v2"},
		"NewPath":    {"https://docs.example.com/guide"},
		"StatusCode": {"308"},
		"Active":     {"on"},
	})
	if upd.Code != http.StatusSeeOther {
		t.Fatalf("admin update = %d: %s", upd.Code, upd.Body.String())
	}
	if _, ok, err := svc.Resolve(ctx, "/legacy"); err != nil || ok {
		t.Fatalf("old /legacy still cached after admin rename: ok=%v err=%v", ok, err)
	}
	if got, ok, err := svc.Resolve(ctx, "/legacy-v2"); err != nil || !ok || got.NewPath != "https://docs.example.com/guide" {
		t.Fatalf("new /legacy-v2 not resolved after admin rename: %+v ok=%v err=%v", got, ok, err)
	}

	// 7. Single-object admin Delete invalidates cache on commit.
	delSingle := send(http.MethodPost, "/admin/redirects/"+strconv.FormatInt(legacyID, 10)+"/delete", url.Values{})
	if delSingle.Code != http.StatusSeeOther {
		t.Fatalf("admin single delete = %d: %s", delSingle.Code, delSingle.Body.String())
	}
	if _, ok, err := svc.Resolve(ctx, "/legacy-v2"); err != nil || ok {
		t.Fatalf("/legacy-v2 still cached after admin single delete: ok=%v err=%v", ok, err)
	}

	// 8. Bulk DeleteSelected invalidates cache on commit.
	if _, ok, _ := svc.Resolve(ctx, "/dead-link"); !ok {
		t.Fatal("expected /dead-link hit before bulk delete")
	}
	bulk := send(http.MethodPost, "/admin/redirects/actions", url.Values{
		"action":    {"delete"},
		"_selected": {strconv.FormatInt(draftID, 10), strconv.FormatInt(deadID, 10)},
	})
	if bulk.Code != http.StatusSeeOther {
		t.Fatalf("admin bulk delete = %d: %s", bulk.Code, bulk.Body.String())
	}
	if _, ok, err := svc.Resolve(ctx, "/dead-link"); err != nil || ok {
		t.Fatalf("/dead-link still cached after bulk delete: ok=%v err=%v", ok, err)
	}
	remaining, err := svc.List(ctx)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("remaining after deletes = %d err=%v", len(remaining), err)
	}
}

func TestMiddlewarePreservesOuterVaryAndSetCookie(t *testing.T) {
	db := postgres.New(t).DB
	migrateRedirects(t, db)

	svc, err := redirects.New(db, redirects.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, r := range []redirects.Redirect{
		{OldPath: "/moved", NewPath: "/new-home", StatusCode: http.StatusMovedPermanently, Active: true},
		{OldPath: "/removed", NewPath: "", StatusCode: http.StatusGone, Active: true},
	} {
		if _, err := svc.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	outerMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response.AddVary(w, "Origin")
			response.AddVary(w, "Cookie")
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "outer-sess", Path: "/"})
			w.Header().Set("X-Replace-Me", "outer")
			next.ServeHTTP(w, r)
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "Accept", "HX-Request", "Cookie")
		http.SetCookie(w, &http.Cookie{Name: "csrf", Value: "inner-csrf", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /empty", func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "HX-Request")
		http.SetCookie(w, &http.Cookie{Name: "silent", Value: "1", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner-empty")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "Accept")
		http.SetCookie(w, &http.Cookie{Name: "flash", Value: "missing", Path: "/"})
		w.Header().Set("X-Replace-Me", "inner-404")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found"))
	})

	handler := outerMW(svc.Middleware(mux))

	splitVary := func(vals []string) []string {
		var out []string
		for _, v := range vals {
			for _, part := range strings.Split(v, ",") {
				if tok := strings.TrimSpace(part); tok != "" {
					out = append(out, tok)
				}
			}
		}
		return out
	}

	t.Run("Passthrough200MergesVaryAndAppendsSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("got %d %q", rec.Code, rec.Body.String())
		}
		wantVary := []string{"Origin", "Cookie", "Accept", "Hx-Request"}
		if got := splitVary(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v (raw=%v)", got, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "csrf=inner-csrf") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner csrf", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner" {
			t.Fatalf("X-Replace-Me = %q, want inner", got)
		}
	})

	t.Run("Unmatched404ReplayMergesVaryAndAppendsSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))
		if rec.Code != http.StatusNotFound || rec.Body.String() != "not found" {
			t.Fatalf("got %d %q", rec.Code, rec.Body.String())
		}
		wantVary := []string{"Origin", "Cookie", "Accept"}
		if got := splitVary(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v (raw=%v)", got, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "flash=missing") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner flash", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner-404" {
			t.Fatalf("X-Replace-Me = %q, want inner-404", got)
		}
	})

	t.Run("NoWriteHandlerMergesVaryAndAppendsSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/empty", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d, want 200", rec.Code)
		}
		wantVary := []string{"Origin", "Cookie", "Hx-Request"}
		if got := splitVary(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v (raw=%v)", got, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 2 || !strings.Contains(cookies[0], "session=outer-sess") || !strings.Contains(cookies[1], "silent=1") {
			t.Fatalf("Set-Cookie = %v, want outer session + inner silent", cookies)
		}
		if got := rec.Header().Get("X-Replace-Me"); got != "inner-empty" {
			t.Fatalf("X-Replace-Me = %q, want inner-empty", got)
		}
	})

	t.Run("MatchedRedirectPreservesOuterVaryAndSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/moved", nil))
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/new-home" {
			t.Fatalf("got %d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
		wantVary := []string{"Origin", "Cookie"}
		if got := splitVary(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v (raw=%v)", got, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 1 || !strings.Contains(cookies[0], "session=outer-sess") {
			t.Fatalf("Set-Cookie = %v, want outer session only", cookies)
		}
	})

	t.Run("MatchedGonePreservesOuterVaryAndSetCookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/removed", nil))
		if rec.Code != http.StatusGone {
			t.Fatalf("got %d, want 410", rec.Code)
		}
		wantVary := []string{"Origin", "Cookie"}
		if got := splitVary(rec.Header().Values("Vary")); !slices.Equal(got, wantVary) {
			t.Fatalf("Vary = %v, want %v (raw=%v)", got, wantVary, rec.Header().Values("Vary"))
		}
		cookies := rec.Header().Values("Set-Cookie")
		if len(cookies) != 1 || !strings.Contains(cookies[0], "session=outer-sess") {
			t.Fatalf("Set-Cookie = %v, want outer session only", cookies)
		}
	})
}
