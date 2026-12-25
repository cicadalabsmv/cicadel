package devserver

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/tailwind"
)

func TestCSSAndStaticFastPaths(t *testing.T) {
	root := project(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("CICADEL_STATIC_URL", "/assets/")
	for _, dir := range []string{"project/static", "project/styles", "apps/shop/static/icons", "docs"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	input := filepath.Join(root, "project/styles/input.css")
	icon := filepath.Join(root, "apps/shop/static/icons/star.svg")
	write(t, input, "old")
	write(t, icon, "old")
	write(t, filepath.Join(root, "ui.css.json"), "{}")
	log := &events{changed: make(chan struct{}, 1)}
	p := pipeline{root: root, temp: t.TempDir(), out: log, timeout: time.Second, proxy: newProxy(root, 15*time.Second), watch: newTreeHasher()}
	builds := 0
	p.buildCSS = func(ctx context.Context, dir string, check bool) (tailwind.Report, error) {
		builds++
		b, err := os.ReadFile(input)
		if err != nil {
			return tailwind.Report{}, err
		}
		report := tailwind.Report{Output: "project/static/theme.css", Changed: true}
		return report, os.WriteFile(filepath.Join(dir, report.Output), append([]byte("compiled "), b...), 0600)
	}
	srv := httptest.NewServer(p.proxy)
	t.Cleanup(srv.Close)
	next := stream(t, srv.URL)
	next("connected")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.run(ctx, 10*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if builds != 2 || p.generation != 1 || strings.Count(log.data.String(), "Application started.") != 1 {
			t.Errorf("CSS builds=%d, Go builds=%d: %s", builds, p.generation, log.data.String())
		}
	})
	next("reload")
	next("ready")
	original, _ := fetch(t, srv.URL, "", 200)
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ignored_test.go", "README.md", "docs/page.templ", ".git/index"} {
		write(t, filepath.Join(root, name), "ignored")
	}
	time.Sleep(60 * time.Millisecond)
	write(t, input, "new")
	next("rebuilding")
	next("css-update")
	next("ready")
	for _, path := range []string{"theme.css", "theme.deadbeef1234.css?v=1"} {
		body, h := fetch(t, srv.URL+"/assets/project/"+path, "", 200)
		if body != "compiled new" || h.Get("Cache-Control") != "no-store" {
			t.Fatal(body, h)
		}
	}
	write(t, icon, "fresh")
	next("rebuilding")
	next("reload")
	next("ready")
	body, h := fetch(t, srv.URL+"/assets/shop/icons/star.0123456789ab.svg", "", 200)
	if body != "fresh" || h.Get("Cache-Control") != "no-store" {
		t.Fatal(body, h)
	}
	if err := os.Remove(icon); err != nil {
		t.Fatal(err)
	}
	next("rebuilding")
	next("reload")
	next("ready")
	fetch(t, srv.URL+"/assets/shop/icons/star.0123456789ab.svg", "", 404)
	if got, _ := fetch(t, srv.URL, "", 200); got != original {
		t.Fatalf("child changed: %s => %s", original, got)
	}
}

func TestClassify(t *testing.T) {
	for path, want := range map[string]steps{
		"card.templ": full, "card.tsx": full, "go.mod": full, "view.go": css | compile | reload,
		".env": compile | reload, "migrations/0001.sql": compile | reload,
		"static/img.svg": reload, "project/styles/input.css": css, "palette.css": css,
	} {
		if got := classify(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}
