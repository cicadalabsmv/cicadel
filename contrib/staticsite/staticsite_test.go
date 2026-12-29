package staticsite_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/contrib/staticsite"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type blogArticle struct {
	ID    int64  `gorm:"primaryKey"`
	Slug  string `gorm:"uniqueIndex;not null"`
	Title string `gorm:"not null"`
	Body  string `gorm:"not null"`
}

func (blogArticle) TableName() string { return "staticsite_articles" }

func openMigratedTestDB(t *testing.T, usePostgres bool) *gorm.DB {
	t.Helper()
	ctx := t.Context()

	s := settings.Defaults()
	s.Debug = true
	if usePostgres {
		dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
		if dsn == "" {
			t.Skip("set CICADEL_TEST_DATABASE_URL to run PostgreSQL static export integration test")
		}
		s.DatabaseURL = dsn
	} else {
		s.DatabaseURL = "sqlite://" + filepath.Join(t.TempDir(), "site.sqlite")
	}

	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close(db) })

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if usePostgres {
		_, _ = sqlDB.Exec("DROP TABLE IF EXISTS staticsite_articles, cicadel_migrations CASCADE")
		t.Cleanup(func() {
			_, _ = sqlDB.Exec("DROP TABLE IF EXISTS staticsite_articles, cicadel_migrations CASCADE")
		})
	}

	// Record and apply a real contrib/migrations schema migration.
	provider := "sqlite"
	if usePostgres {
		provider = "postgres"
	}
	def := migrations.Definition{
		Name:      "blog",
		Directory: t.TempDir(),
		Provider:  provider,
	}
	state := migrations.State{
		Tables: []migrations.Table{
			{
				Name: "staticsite_articles",
				Columns: []migrations.Column{
					{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
					{Name: "slug", Type: "text", NotNull: true},
					{Name: "title", Type: "text", NotNull: true},
					{Name: "body", Type: "text", NotNull: true},
				},
				Indexes: []migrations.Index{
					{Name: "staticsite_articles_slug_uidx", Unique: true, Columns: []string{"slug"}},
				},
			},
		},
	}
	if _, err := migrations.Record(def, state, migrations.Options{Name: "initial"}); err != nil {
		t.Fatalf("migrations.Record: %v", err)
	}
	catalog, err := migrations.Load(def)
	if err != nil {
		t.Fatalf("migrations.Load: %v", err)
	}
	runner := migrations.Runner{Catalog: catalog, DB: sqlDB}
	if err := runner.Apply(ctx, migrations.ApplyOptions{}); err != nil {
		t.Fatalf("migrations.Apply: %v", err)
	}

	seed := []blogArticle{
		{Slug: "getting-started", Title: "Getting Started", Body: "Welcome to Cicadel static export."},
		{Slug: "deployments", Title: "Deployments", Body: "Deploy anywhere as static HTML."},
	}
	for _, a := range seed {
		if err := db.Create(&a).Error; err != nil {
			t.Fatalf("seed article %q: %v", a.Slug, err)
		}
	}
	return db
}

func buildFullIntegrationApp(t *testing.T, db *gorm.DB, cfg staticsite.Config) (*cicadel.Application, *staticsite.Site) {
	t.Helper()

	staticAssets := fstest.MapFS{
		"site.css": &fstest.MapFile{Data: []byte("body { font-family: system-ui; }\n")},
	}

	var site *staticsite.Site
	cfg.DB = db
	cfg.Params = map[string]staticsite.ParamProvider{
		"blog:article": staticsite.ParamsFromDB[blogArticle](
			db,
			func(q *gorm.DB) *gorm.DB { return q.Order("slug ASC") },
			func(a blogArticle) map[string]string { return map[string]string{"slug": a.Slug} },
		),
		"blog:article_md": staticsite.ParamsFromDB[blogArticle](
			db,
			func(q *gorm.DB) *gorm.DB { return q.Order("slug ASC") },
			func(a blogArticle) map[string]string { return map[string]string{"slug": a.Slug} },
		),
	}
	site = staticsite.New(nil, cfg)

	blogApp := cicadel.App{
		Name:   "blog",
		Static: staticAssets,
		Routes: []urls.Route{
			urls.LoginNotRequired(urls.Path("GET", "/", "blog:home", func(w http.ResponseWriter, r *http.Request) {
				cssURL, err := static.URL(r.Context(), "blog", "site.css")
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				var articles []blogArticle
				if err := db.WithContext(r.Context()).Order("slug ASC").Find(&articles).Error; err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><html><head><link rel="stylesheet" href="%s"></head><body><h1 id="top">Blog</h1><ul>`, cssURL)
				for _, a := range articles {
					link, _ := urls.Reverse(r.Context(), "blog:article", "slug", a.Slug)
					fmt.Fprintf(w, `<li><a href="%s#overview">%s</a></li>`, link, a.Title)
				}
				fmt.Fprint(w, `</ul><a href="/assets/logo.svg">Logo</a><a href="/llms.txt">LLMs</a><a href="/old-home">Legacy</a></body></html>`)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/articles/{slug:slug}/", "blog:article", func(w http.ResponseWriter, r *http.Request) {
				slug := urls.Param(r, "slug")
				var a blogArticle
				if err := db.WithContext(r.Context()).Where("slug = ?", slug).First(&a).Error; err != nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><html><body><h1 id="overview">%s</h1><p>%s</p><a href="/">Home</a><a href="/articles/%s/index.md">Markdown</a></body></html>`, a.Title, a.Body, a.Slug)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/articles/{slug:slug}/index.md", "blog:article_md", func(w http.ResponseWriter, r *http.Request) {
				slug := urls.Param(r, "slug")
				var a blogArticle
				if err := db.WithContext(r.Context()).Where("slug = ?", slug).First(&a).Error; err != nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
				fmt.Fprintf(w, "# %s\n\n%s\n", a.Title, a.Body)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/index.json", "blog:search_json", func(w http.ResponseWriter, r *http.Request) {
				var articles []blogArticle
				_ = db.WithContext(r.Context()).Order("slug ASC").Find(&articles).Error
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				_ = json.NewEncoder(w).Encode(articles)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/sitemap.xml", "blog:sitemap", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><urlset></urlset>`)
			})),
			urls.LoginNotRequired(urls.Path("GET", "/llms.txt", "blog:llms", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				fmt.Fprint(w, "# Blog LLMs Index\n")
			})),
			urls.LoginNotRequired(urls.Path("GET", "/404.html", "blog:notfound", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `<!doctype html><html><body><h1>Not Found</h1><a href="/">Back home</a></body></html>`)
			})),
			urls.NoStatic(urls.Path("GET", "/preview", "blog:preview", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "dynamic preview only")
			})),
		},
	}

	adminApp := cicadel.App{
		Name: "admin",
		Routes: []urls.Route{
			urls.Path("GET", "/admin/", "admin:index", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, "admin panel")
			}),
		},
	}

	s := settings.Defaults()
	s.Debug = false
	s.AllowedHosts = []string{"user.github.io", "cicadel.dev", "localhost"}
	s.SecretKey = "test-secret-key-at-least-32-bytes-long-123456"
	s.SecureCookies = true
	s.SecureRedirect = true

	app, err := cicadel.New(s, []cicadel.App{blogApp, adminApp, site.App()})
	if err != nil {
		t.Fatalf("cicadel.New: %v", err)
	}
	site.SetApp(app)
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	return app, site
}

func hashDirectory(t *testing.T, dir string) map[string]string {
	t.Helper()
	hashes := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		hashes[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hashes
}

func TestDynamicAndStaticParityExport(t *testing.T) {
	runSuite := func(t *testing.T, usePostgres bool) {
		db := openMigratedTestDB(t, usePostgres)

		assetSrc := t.TempDir()
		if err := os.WriteFile(filepath.Join(assetSrc, "logo.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644); err != nil {
			t.Fatal(err)
		}

		out1 := filepath.Join(t.TempDir(), "public1")
		cfg := staticsite.DefaultConfig()
		cfg.OutputDir = out1
		cfg.BaseURL = "https://user.github.io/my-docs/"
		cfg.ExcludeApps = []string{"admin"}
		cfg.RequireLoginNotRequired = true
		cfg.CheckFragments = true
		cfg.NoJekyll = true
		cfg.CNAME = "docs.example.com"
		cfg.AssetDirs = []staticsite.AssetDir{{Dir: assetSrc, Prefix: "assets"}}
		cfg.ErrorPages = []staticsite.ErrorPage{{Status: 404, SourcePath: "/404.html", OutputPath: "404.html"}}
		cfg.Redirects = []staticsite.Redirect{
			{From: "/old-home", To: "/", Status: 301},
			{From: "/docs/*", To: "/articles/:splat", Status: 302},
		}
		cfg.WriteRedirectsFile = true
		cfg.WriteHTMLRedirects = true

		app, site := buildFullIntegrationApp(t, db, cfg)

		// 1. Verify dynamic HTTP serving via httptest works identically.
		req := httptest.NewRequest(http.MethodGet, "https://user.github.io/articles/getting-started/", nil)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Getting Started") {
			t.Fatalf("dynamic GET failed: status=%d body=%q", rec.Code, rec.Body.String())
		}

		// 2. Verify Check runs cleanly without creating OutputDir.
		checkReport, err := site.Check(t.Context())
		if err != nil || !checkReport.OK {
			t.Fatalf("site.Check failed: err=%v report=%+v", err, checkReport)
		}
		if _, statErr := os.Stat(out1); !os.IsNotExist(statErr) {
			t.Fatalf("site.Check should not create OutputDir %q", out1)
		}

		// 3. Build static output.
		report, err := site.Build(t.Context())
		if err != nil || !report.OK {
			t.Fatalf("site.Build failed: err=%v diags=%+v", err, report.Diagnostics)
		}

		// Verify exported HTML, JSON, XML, TXT, MD, 404, redirects, assets, .nojekyll, CNAME.
		expectedFiles := []string{
			"index.html",
			"articles/getting-started/index.html",
			"articles/getting-started/index.md",
			"articles/deployments/index.html",
			"articles/deployments/index.md",
			"index.json",
			"sitemap.xml",
			"llms.txt",
			"404.html",
			"_redirects",
			"old-home/index.html",
			"assets/logo.svg",
			"static/manifest.json",
			".nojekyll",
			"CNAME",
		}
		for _, rel := range expectedFiles {
			if _, statErr := os.Stat(filepath.Join(out1, filepath.FromSlash(rel))); statErr != nil {
				t.Errorf("missing expected output file %q: %v", rel, statErr)
			}
		}

		// Verify excluded / NoStatic routes were NOT exported.
		for _, absent := range []string{"preview/index.html", "admin/index.html"} {
			if _, statErr := os.Stat(filepath.Join(out1, filepath.FromSlash(absent))); !os.IsNotExist(statErr) {
				t.Errorf("excluded route %q should not have been exported", absent)
			}
		}

		// Verify subpath BaseURL rewriting in index.html.
		indexBytes, err := os.ReadFile(filepath.Join(out1, "index.html"))
		if err != nil {
			t.Fatal(err)
		}
		indexHTML := string(indexBytes)
		if !strings.Contains(indexHTML, `href="/my-docs/articles/getting-started/#overview"`) {
			t.Errorf("expected subpath-rewritten article link in index.html, got:\n%s", indexHTML)
		}
		if !strings.Contains(indexHTML, `href="/my-docs/static/blog/site.`) {
			t.Errorf("expected subpath-rewritten hashed static CSS link in index.html, got:\n%s", indexHTML)
		}
		if !strings.Contains(indexHTML, `href="/my-docs/assets/logo.svg"`) {
			t.Errorf("expected subpath-rewritten asset link in index.html, got:\n%s", indexHTML)
		}

		// Verify _redirects and HTML redirect page.
		redirectsData, err := os.ReadFile(filepath.Join(out1, "_redirects"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(redirectsData), "/my-docs/old-home /my-docs/ 301") {
			t.Errorf("unexpected _redirects:\n%s", redirectsData)
		}
		htmlRedir, err := os.ReadFile(filepath.Join(out1, "old-home/index.html"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(htmlRedir), `http-equiv="refresh"`) || !strings.Contains(string(htmlRedir), `/my-docs/`) {
			t.Errorf("unexpected HTML redirect:\n%s", htmlRedir)
		}

		// Verify CNAME contents.
		cname, err := os.ReadFile(filepath.Join(out1, "CNAME"))
		if err != nil || string(cname) != "docs.example.com\n" {
			t.Fatalf("unexpected CNAME: %q err=%v", cname, err)
		}

		// 4. Verify byte-for-byte determinism across repeated builds.
		out2 := filepath.Join(t.TempDir(), "public2")
		cfg2 := cfg
		cfg2.OutputDir = out2
		_, site2 := buildFullIntegrationApp(t, db, cfg2)
		if _, err := site2.Build(t.Context()); err != nil {
			t.Fatalf("second build failed: %v", err)
		}
		h1 := hashDirectory(t, out1)
		h2 := hashDirectory(t, out2)
		if len(h1) != len(h2) {
			t.Fatalf("file count mismatch across repeated builds: %d vs %d", len(h1), len(h2))
		}
		for k, v1 := range h1 {
			if v2, ok := h2[k]; !ok || v1 != v2 {
				t.Errorf("non-deterministic file %q: %s vs %s", k, v1, v2)
			}
		}

		// 5. Verify management commands via Application.Command.
		out3 := filepath.Join(t.TempDir(), "public3")
		buildCmd, ok := app.Command("staticsite:build")
		if !ok {
			t.Fatal("staticsite:build command not registered")
		}
		if err := buildCmd(t.Context(), []string{"--out", out3, "--base-url", "https://cicadel.dev/"}); err != nil {
			t.Fatalf("staticsite:build command: %v", err)
		}
		if _, err := os.Stat(filepath.Join(out3, "index.html")); err != nil {
			t.Fatalf("staticsite:build did not write index.html: %v", err)
		}
		checkCmd, ok := app.Command("staticsite:check")
		if !ok {
			t.Fatal("staticsite:check command not registered")
		}
		if err := checkCmd(t.Context(), []string{"--base-url", "https://cicadel.dev/"}); err != nil {
			t.Fatalf("staticsite:check command: %v", err)
		}
	}

	t.Run("SQLite", func(t *testing.T) { runSuite(t, false) })
	t.Run("PostgreSQL", func(t *testing.T) { runSuite(t, true) })
}

func TestFileServerPreview(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"index.html":            "<h1>Home</h1>",
		"en/dev/intro/index.html": "<h1>Intro</h1>",
		"en/dev/intro/index.md": "# Intro\n\nBody.\n",
		"llms.txt":              "LLMs index\n",
		"404.html":              "<h1>Missing Page</h1>",
		"_redirects":            "/start /en/dev/intro/ 301\n/v0/* /en/dev/:splat 302\n",
	}
	for rel, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	srv := staticsite.NewFileServer(dir)

	cases := []struct {
		path           string
		wantStatus     int
		wantLocation   string
		wantCTPrefix   string
		wantBodySubstr string
	}{
		{"/", http.StatusOK, "", "text/html", "Home"},
		{"/en/dev/intro/", http.StatusOK, "", "text/html", "Intro"},
		{"/en/dev/intro/index.md", http.StatusOK, "", "text/markdown", "# Intro"},
		{"/llms.txt", http.StatusOK, "", "text/plain", "LLMs index"},
		{"/start", http.StatusMovedPermanently, "/en/dev/intro/", "", ""},
		{"/v0/intro/", http.StatusFound, "/en/dev/intro/", "", ""},
		{"/nonexistent", http.StatusNotFound, "", "text/html", "Missing Page"},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.wantStatus {
			t.Errorf("GET %s: status=%d, want %d", tc.path, rec.Code, tc.wantStatus)
		}
		if tc.wantLocation != "" && rec.Header().Get("Location") != tc.wantLocation {
			t.Errorf("GET %s: Location=%q, want %q", tc.path, rec.Header().Get("Location"), tc.wantLocation)
		}
		if tc.wantCTPrefix != "" && !strings.HasPrefix(rec.Header().Get("Content-Type"), tc.wantCTPrefix) {
			t.Errorf("GET %s: Content-Type=%q, want prefix %q", tc.path, rec.Header().Get("Content-Type"), tc.wantCTPrefix)
		}
		if tc.wantBodySubstr != "" && !bytes.Contains(rec.Body.Bytes(), []byte(tc.wantBodySubstr)) {
			t.Errorf("GET %s: body %q missing %q", tc.path, rec.Body.String(), tc.wantBodySubstr)
		}
	}
}
