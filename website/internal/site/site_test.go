package site_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/website/internal/site"
)

func TestDynamicServingAndStaticExport(t *testing.T) {
	ctx := t.Context()
	websiteDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Dir(websiteDir)
	outDir := filepath.Join(t.TempDir(), "public")

	inst, err := site.Build(ctx, site.Options{
		RepoRoot:   repoRoot,
		WebsiteDir: websiteDir,
		OutputDir:  outDir,
		UseTempDB:  true,
	})
	if err != nil {
		t.Fatalf("site.Build: %v", err)
	}
	defer func() { _ = inst.Close() }()

	if err := inst.App.Start(ctx); err != nil {
		t.Fatalf("app.Start: %v", err)
	}

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "cicadel.dev"
		w := httptest.NewRecorder()
		inst.App.ServeHTTP(w, req)
		return w
	}

	// 1. Dynamic HTML, JSON, XML, Markdown, LLM, 404, and static asset routes.
	cases := []struct {
		path       string
		wantStatus int
		contains   []string
	}{
		{
			path:       "/en/dev/",
			wantStatus: http.StatusOK,
			contains:   []string{`id="headline"`, `id="workflow-review"`, `/en/dev/topics/workflows-and-e2e/`, `11,218`, `8.0×`, `id="tab-structure"`, `class="sidebar"`, `text/markdown`, `describedby`},
		},
		{
			path:       "/en/dev/intro/tutorial/",
			wantStatus: http.StatusOK,
			contains:   []string{`<h1 id="page-title">`, `text/markdown`, `describedby`, `View source on GitHub`},
		},
		{
			path:       "/en/dev/howto/static-sites/",
			wantStatus: http.StatusOK,
			contains:   []string{`Static site generation`, `contrib/staticsite`, `urls.NoStatic`},
		},
		{
			path:       "/en/dev/howto/benchmarks/",
			wantStatus: http.StatusOK,
			contains:   []string{`id="speed-benchmark"`, `benchmark-table`, `metric-label`},
		},
		{
			path:       "/index.json",
			wantStatus: http.StatusOK,
			contains:   []string{`/en/dev/intro/tutorial/`, `/en/dev/howto/static-sites/`},
		},
		{
			path:       "/sitemap.xml",
			wantStatus: http.StatusOK,
			contains:   []string{`<urlset`, `https://cicadel.dev/en/dev/`, `https://cicadel.dev/en/dev/howto/static-sites/`},
		},
		{
			path:       "/404.html",
			wantStatus: http.StatusNotFound,
			contains:   []string{`This page went dark.`},
		},
		{
			path:       "/does-not-exist",
			wantStatus: http.StatusNotFound,
			contains:   []string{`This page went dark.`},
		},
		{
			path:       "/style.css",
			wantStatus: http.StatusOK,
			contains:   []string{`--code-bg`},
		},
		{
			path:       "/en/dev/llms.txt",
			wantStatus: http.StatusOK,
			contains:   []string{`# Cicadel dev application documentation`, `/en/dev/howto/static-sites/index.md`},
		},
		{
			path:       "/en/dev/sources/README.md",
			wantStatus: http.StatusOK,
			contains:   []string{`Cicadel`},
		},
		{
			path:       "/en/dev/sources/docs/reference/forms.md",
			wantStatus: http.StatusOK,
			contains:   []string{`#`},
		},
	}

	for _, tc := range cases {
		w := get(tc.path)
		if w.Code != tc.wantStatus {
			t.Errorf("GET %s: status = %d, want %d", tc.path, w.Code, tc.wantStatus)
			continue
		}
		body := w.Body.String()
		for _, want := range tc.contains {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s: missing %q", tc.path, want)
			}
		}
	}

	// Verify /index.json parses cleanly.
	var searchEntries []map[string]string
	if err := json.Unmarshal(get("/index.json").Body.Bytes(), &searchEntries); err != nil {
		t.Fatalf("parse /index.json: %v", err)
	}
	if len(searchEntries) == 0 {
		t.Fatal("expected non-empty /index.json")
	}

	// 2. Static export via staticsite.Build and dry-run staticsite.Check.
	buildReport, err := inst.StaticSite.Build(ctx)
	if err != nil {
		t.Fatalf("StaticSite.Build: %v (diagnostics=%+v)", err, buildReport.Diagnostics)
	}
	if !buildReport.OK || len(buildReport.Errors()) != 0 {
		t.Fatalf("unexpected build report errors: %+v", buildReport.Diagnostics)
	}

	checkReport, err := inst.StaticSite.Check(ctx)
	if err != nil {
		t.Fatalf("StaticSite.Check: %v (diagnostics=%+v)", err, checkReport.Diagnostics)
	}
	if !checkReport.OK || len(checkReport.Errors()) != 0 {
		t.Fatalf("unexpected check report errors: %+v", checkReport.Diagnostics)
	}

	for _, rel := range []string{
		"index.html",
		"404.html",
		"index.json",
		"sitemap.xml",
		"_headers",
		"_redirects",
		"llms.txt",
		"llms-full.txt",
		"en/dev/index.html",
		"en/dev/index.md",
		"en/dev/llms.txt",
		"en/dev/llms-full.txt",
		"en/dev/llms-manifest.json",
		"en/dev/framework/llms.txt",
		"en/dev/howto/static-sites/index.html",
		"en/dev/howto/static-sites/index.md",
		"en/dev/sources/README.md",
		"en/dev/sources/docs/reference/forms.md",
	} {
		info, statErr := os.Stat(filepath.Join(outDir, filepath.FromSlash(rel)))
		if statErr != nil || info.Size() == 0 {
			t.Errorf("expected non-empty static file %s (err=%v)", rel, statErr)
		}
	}
}
