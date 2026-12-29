package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func TestStaticCLIDispatchAndHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := runStatic(context.Background(), []string{"help"}, &out, &errOut); err != nil {
		t.Fatalf("static help: %v", err)
	}
	if !strings.Contains(out.String(), "cicadel static") || !strings.Contains(out.String(), "build") || !strings.Contains(out.String(), "check") || !strings.Contains(out.String(), "serve") {
		t.Fatalf("unexpected static help output: %s", out.String())
	}

	if err := runStatic(context.Background(), nil, &out, &errOut); management.ExitCode(err) != 2 {
		t.Fatalf("static with no args exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := runStatic(context.Background(), []string{"unknown"}, &out, &errOut); management.ExitCode(err) != 2 {
		t.Fatalf("static unknown exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := runStatic(context.Background(), []string{"build", "unexpected-arg"}, &out, &errOut); management.ExitCode(err) != 2 {
		t.Fatalf("static build extra arg exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := runStatic(context.Background(), []string{"check", "--unknown-flag"}, &out, &errOut); management.ExitCode(err) != 2 {
		t.Fatalf("static check unknown flag exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := runStatic(context.Background(), []string{"serve", "--dir", filepath.Join(t.TempDir(), "missing")}, &out, &errOut); err == nil {
		t.Fatal("static serve on missing dir should fail")
	}
}

func TestStaticBuildAndCheckForwardToManageGo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/staticcli\n\ngo 1.26.12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manageSrc := `package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	fmt.Println("ARGS:" + strings.Join(os.Args[1:], "|"))
}
`
	if err := os.WriteFile(filepath.Join(dir, "manage.go"), []byte(manageSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")

	var out, errOut bytes.Buffer
	err := runStatic(t.Context(), []string{"build", "--dir", dir, "--out", "dist", "--base-url", "https://example.com/docs/", "--skip-ui", "--json"}, &out, &errOut)
	if err != nil {
		t.Fatalf("static build: %v\nstderr: %s", err, errOut.String())
	}
	got := strings.TrimSpace(out.String())
	want := "ARGS:staticsite:build|--out|dist|--base-url|https://example.com/docs/|--json"
	if got != want {
		t.Fatalf("static build forwarded %q, want %q", got, want)
	}

	out.Reset()
	errOut.Reset()
	err = runStatic(t.Context(), []string{"check", "--dir", dir, "--out", "dist", "--base-url", "https://example.com/", "--json"}, &out, &errOut)
	if err != nil {
		t.Fatalf("static check: %v\nstderr: %s", err, errOut.String())
	}
	got = strings.TrimSpace(out.String())
	want = "ARGS:staticsite:check|--out|dist|--base-url|https://example.com/|--json"
	if got != want {
		t.Fatalf("static check forwarded %q, want %q", got, want)
	}
}

func TestStaticServeHandler(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"index.html":            "<h1>Home</h1>",
		"docs/guide/index.html": "<h1>Guide</h1>",
		"docs/guide/index.md":   "# Guide\n\nMarkdown body.\n",
		"llms.txt":              "Cicadel docs\n",
		"404.html":              "<h1>Custom 404</h1>",
		"_redirects":            "/old /docs/guide/ 301\n/legacy/* /docs/:splat 302\n",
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

	h := newStaticFileHandler(dir)

	// Pretty directory index.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/docs/guide/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Guide") {
		t.Fatalf("GET /docs/guide/: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Markdown MIME type.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/docs/guide/index.md", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") {
		t.Fatalf("GET .md: status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// Plain text MIME type.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/llms.txt", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("GET .txt: status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// Exact redirect rule.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/old", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/docs/guide/" {
		t.Fatalf("GET /old: status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Wildcard splat redirect rule.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/legacy/guide/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/docs/guide/" {
		t.Fatalf("GET /legacy/guide/: status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Custom 404.html.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Custom 404") {
		t.Fatalf("GET /does-not-exist: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// POST rejected with 405.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /: status=%d, want 405", rec.Code)
	}
}
