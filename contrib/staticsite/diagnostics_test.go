package staticsite_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/staticsite"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

func diagCodes(diags []staticsite.Diagnostic) []string {
	codes := make([]string, 0, len(diags))
	for _, d := range diags {
		codes = append(codes, d.Code)
	}
	return codes
}

func hasCode(diags []staticsite.Diagnostic, code string) bool {
	return slices.Contains(diagCodes(diags), code)
}

func makeApp(t *testing.T, routes []urls.Route) *cicadel.Application {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{{Name: "site", Routes: routes}})
	if err != nil {
		t.Fatalf("cicadel.New: %v", err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	return app
}

func TestLayer1RouteDiagnostics(t *testing.T) {
	noop := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<h1>ok</h1>"))
	}

	app := makeApp(t, []urls.Route{
		urls.LoginNotRequired(urls.Path("GET", "/", "site:home", noop)),
		urls.LoginNotRequired(urls.Path("POST", "/contact", "site:contact_post", noop)),
		urls.Path("GET", "/account/", "site:account", noop), // missing LoginNotRequired
		urls.LoginNotRequired(urls.Path("GET", "/posts/{slug:slug}/", "site:post", noop)),
		urls.NoStatic(urls.Path("POST", "/internal/hook", "site:hook", noop)),
	})

	// 1. Default FailOnMutatingRoutes=false produces warning for POST;
	// RequireLoginNotRequired=true flags /account/; missing ParamProvider flags /posts/{slug:slug}/.
	cfg := staticsite.DefaultConfig()
	cfg.RequireLoginNotRequired = true
	site := staticsite.New(app, cfg)

	_, diags, err := site.Plan(t.Context())
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !hasCode(diags, staticsite.CodeRouteMutatingMethod) {
		t.Errorf("expected %s, got %v", staticsite.CodeRouteMutatingMethod, diagCodes(diags))
	}
	if !hasCode(diags, staticsite.CodeRouteAuthRequired) {
		t.Errorf("expected %s, got %v", staticsite.CodeRouteAuthRequired, diagCodes(diags))
	}
	if !hasCode(diags, staticsite.CodeRouteMissingParams) {
		t.Errorf("expected %s, got %v", staticsite.CodeRouteMissingParams, diagCodes(diags))
	}
	for _, d := range diags {
		if d.Code == staticsite.CodeRouteMutatingMethod && d.Severity != staticsite.SeverityWarning {
			t.Errorf("expected warning for mutating route by default, got %q", d.Severity)
		}
		if d.Route == "site:hook" {
			t.Errorf("NoStatic route site:hook should have been excluded cleanly")
		}
	}

	// 2. FailOnMutatingRoutes=true promotes POST route to error.
	cfg.FailOnMutatingRoutes = true
	siteStrict := staticsite.New(app, cfg)
	_, diagsStrict, err := siteStrict.Plan(t.Context())
	if err != nil {
		t.Fatalf("Plan strict: %v", err)
	}
	foundErr := false
	for _, d := range diagsStrict {
		if d.Code == staticsite.CodeRouteMutatingMethod && d.Severity == staticsite.SeverityError {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("expected error severity for mutating route with FailOnMutatingRoutes=true: %+v", diagsStrict)
	}
}

func TestLayer2RuntimeTraps(t *testing.T) {
	openDB := func(t *testing.T, usePostgres bool) *gorm.DB {
		t.Helper()
		s := settings.Defaults()
		s.Debug = true
		if usePostgres {
			dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
			if dsn == "" {
				t.Skip("set CICADEL_TEST_DATABASE_URL for PostgreSQL Layer 2 DB write test")
			}
			s.DatabaseURL = dsn
		} else {
			s.DatabaseURL = "sqlite://" + filepath.Join(t.TempDir(), "trap.sqlite")
		}
		db, err := database.Open(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close(db) })
		if usePostgres {
			_ = db.Exec("DROP TABLE IF EXISTS staticsite_trap_log").Error
			t.Cleanup(func() { _ = db.Exec("DROP TABLE IF EXISTS staticsite_trap_log").Error })
			if err := db.Exec("CREATE TABLE staticsite_trap_log (id BIGSERIAL PRIMARY KEY, msg TEXT NOT NULL)").Error; err != nil {
				t.Fatal(err)
			}
		} else {
			if err := db.Exec("CREATE TABLE staticsite_trap_log (id INTEGER PRIMARY KEY AUTOINCREMENT, msg TEXT NOT NULL) STRICT").Error; err != nil {
				t.Fatal(err)
			}
		}
		return db
	}

	t.Run("all runtime traps SQLite", func(t *testing.T) {
		db := openDB(t, false)
		type trapLog struct {
			ID  int64
			Msg string
		}

		app := makeApp(t, []urls.Route{
			urls.LoginNotRequired(urls.Path("GET", "/db-write/", "site:db_write", func(w http.ResponseWriter, r *http.Request) {
				if err := db.WithContext(r.Context()).Table("staticsite_trap_log").Create(&trapLog{Msg: "nope"}).Error; err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte("<h1>wrote</h1>"))
			})),
			urls.LoginNotRequired(urls.Path("GET", "/cookie/", "site:cookie", func(w http.ResponseWriter, r *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "123"})
				_, _ = w.Write([]byte("<h1>cookie</h1>"))
			})),
			urls.LoginNotRequired(urls.Path("GET", "/vary-cookie/", "site:vary_cookie", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Vary", "Cookie")
				_, _ = w.Write([]byte("<h1>vary</h1>"))
			})),
			urls.LoginNotRequired(urls.Path("GET", "/vary-htmx/", "site:vary_htmx", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Vary", "Accept-Encoding, HX-Request")
				_, _ = w.Write([]byte("<h1>htmx</h1>"))
			})),
			urls.LoginNotRequired(urls.Path("GET", "/no-store/", "site:no_store", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "private, no-store")
				_, _ = w.Write([]byte("<h1>nostore</h1>"))
			})),
			urls.LoginNotRequired(urls.Path("GET", "/unauth/", "site:unauth", func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/forbidden/", "site:forbidden", func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "forbidden", http.StatusForbidden)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/login-redir/", "site:login_redir", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/accounts/login?next=/dashboard", http.StatusFound)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/panic/", "site:panic", func(w http.ResponseWriter, r *http.Request) {
				panic("boom during render")
			})),
		})

		// Pre-populate OutputDir to verify failed build does NOT corrupt prior output!
		outDir := filepath.Join(t.TempDir(), "public")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sentinel := filepath.Join(outDir, "keep.txt")
		if err := os.WriteFile(sentinel, []byte("prior good build"), 0o644); err != nil {
			t.Fatal(err)
		}

		cfg := staticsite.DefaultConfig()
		cfg.OutputDir = outDir
		cfg.DB = db
		site := staticsite.New(app, cfg)

		report, err := site.Build(t.Context())
		if err == nil || report == nil || report.OK {
			t.Fatalf("expected failed build, got err=%v report=%+v", err, report)
		}

		// Verify prior output remained completely untouched.
		gotSentinel, readErr := os.ReadFile(sentinel)
		if readErr != nil || string(gotSentinel) != "prior good build" {
			t.Fatalf("failed build corrupted prior OutputDir: %q err=%v", gotSentinel, readErr)
		}

		wantCodes := []string{
			staticsite.CodeRuntimeDBWrite,
			staticsite.CodeRuntimeSetCookie,
			staticsite.CodeRuntimeDynamicVary,
			staticsite.CodeRuntimeNoStore,
			staticsite.CodeRuntimeUnexpectedStatus,
			staticsite.CodeRuntimePanic,
			staticsite.CodeRuntimeQueryInspect,
		}
		for _, code := range wantCodes {
			if !hasCode(report.Diagnostics, code) {
				t.Errorf("missing expected Layer 2 diagnostic %q; got %v", code, diagCodes(report.Diagnostics))
			}
		}

		// Verify DB write was actually blocked (0 rows inserted) and DB is writable again after Build cleanup.
		var count int64
		if err := db.Table("staticsite_trap_log").Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("expected 0 rows after blocked write, got count=%d err=%v", count, err)
		}
		if err := db.Table("staticsite_trap_log").Create(&trapLog{Msg: "after-build"}).Error; err != nil {
			t.Fatalf("DB should be writable again after Build cleanup: %v", err)
		}
	})

	t.Run("AllowNoStore opt-out", func(t *testing.T) {
		app := makeApp(t, []urls.Route{
			urls.LoginNotRequired(urls.Path("GET", "/", "site:home", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cache-Control", "no-store")
				_, _ = w.Write([]byte("<!doctype html><html><body>ok</body></html>"))
			})),
		})
		cfg := staticsite.DefaultConfig()
		cfg.AllowNoStore = true
		report, err := staticsite.New(app, cfg).Check(t.Context())
		if err != nil || !report.OK {
			t.Fatalf("AllowNoStore should permit no-store: err=%v diags=%+v", err, report.Diagnostics)
		}
	})

	t.Run("DB write trap PostgreSQL", func(t *testing.T) {
		db := openDB(t, true)
		app := makeApp(t, []urls.Route{
			urls.LoginNotRequired(urls.Path("GET", "/pg-write/", "site:pg_write", func(w http.ResponseWriter, r *http.Request) {
				if err := db.WithContext(r.Context()).Exec("INSERT INTO staticsite_trap_log(msg) VALUES('nope')").Error; err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte("<h1>ok</h1>"))
			})),
		})
		cfg := staticsite.DefaultConfig()
		cfg.DB = db
		report, err := staticsite.New(app, cfg).Check(t.Context())
		if err == nil || !hasCode(report.Diagnostics, staticsite.CodeRuntimeDBWrite) {
			t.Fatalf("expected runtime_db_write on PostgreSQL, got err=%v diags=%+v", err, report.Diagnostics)
		}
	})
}

func TestLayer3HTMLAndLinkAudit(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"index.html": `<!doctype html>
<html>
<body>
  <h1 id="welcome">Welcome</h1>
  <!-- Valid links & forms -->
  <a href="/about/#team">Team</a>
  <a href="#welcome">Top</a>
  <a href="https://example.org/ext">External</a>
  <a href="mailto:hello@example.com">Mail</a>
  <form method="post" action="https://forms.example.org/submit"><button>External OK</button></form>
  <form method="post" action="/client-only" data-static-allow><input type="hidden" name="csrf_token" value="ignored"><button>Allowed</button></form>
  <div hx-get="/about/">Static HTMX GET OK</div>

  <!-- Invalid constructs that Layer 3 MUST catch -->
  <form method="post" action="/submit"><input type="hidden" name="csrf_token" value="secret"><button>Bad POST</button></form>
  <button hx-post="/like">Like</button>
  <button hx-delete="/item/1">Delete</button>
  <div hx-get="/api/search?q=go">Dynamic Query HTMX</div>
  <div hx-get="/unexported/partial">Unexported HTMX</div>
  <a href="/missing-page/">Broken link</a>
  <img src="/missing-image.png" alt="broken">
  <a href="/about/#nonexistent">Broken cross-page fragment</a>
  <a href="#missing-local">Broken local fragment</a>
  <a href="/admin/">Dev-only admin link</a>
</body>
</html>`,
		"about/index.html": `<!doctype html><html><body><h1 id="team">Team</h1></body></html>`,
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	opts := staticsite.DefaultAuditOptions()
	opts.BaseURL = "https://cicadel.dev/"
	opts.CheckFragments = true
	opts.ExcludedPrefixes = []string{"/admin/"}

	diags, err := staticsite.AuditDir(dir, opts)
	if err != nil {
		t.Fatalf("AuditDir: %v", err)
	}

	counts := map[string]int{}
	for _, d := range diags {
		counts[d.Code]++
	}

	wantCounts := map[string]int{
		staticsite.CodeHTMLPostForm:       1, // only internal non-allowed POST form
		staticsite.CodeHTMLCSRFToken:      1, // only non-allowed hidden csrf_token
		staticsite.CodeHTMLHTMXMutation:   2, // hx-post and hx-delete
		staticsite.CodeHTMLHTMXDynamic:    2, // query hx-get and unexported hx-get
		staticsite.CodeHTMLBrokenLink:     2, // /missing-page/ and /missing-image.png
		staticsite.CodeHTMLBrokenFragment: 2, // /about/#nonexistent and #missing-local
		staticsite.CodeHTMLDevRouteLink:   1, // /admin/
	}
	for code, want := range wantCounts {
		if counts[code] != want {
			t.Errorf("code %q count = %d, want %d (all diags: %+v)", code, counts[code], want, diags)
		}
	}
}
