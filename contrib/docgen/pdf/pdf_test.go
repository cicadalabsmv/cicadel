package pdf

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
)

func TestParams(t *testing.T) {
	var p page.PrintToPDFParams
	Options{}.params(&p)
	if p.PaperWidth != A4.Width || p.PaperHeight != A4.Height || p.MarginTop != nil || *p.PrintBackground || p.DisplayHeaderFooter != nil {
		t.Fatalf("defaults %+v", p)
	}
	p = page.PrintToPDFParams{}
	Options{Paper: Letter, Margins: &Margins{Top: 1, Right: 0, Bottom: 0.5, Left: 0.25}, Landscape: true,
		PrintBackground: true, FooterTemplate: `<span class="pageNumber"></span>`}.params(&p)
	if p.PaperWidth != 8.5 || *p.MarginTop != 1 || *p.MarginRight != 0 || *p.MarginBottom != 0.5 || *p.MarginLeft != 0.25 ||
		!*p.Landscape || !*p.PrintBackground || !*p.DisplayHeaderFooter || p.HeaderTemplate != "<span></span>" ||
		!strings.Contains(p.FooterTemplate, "pageNumber") {
		t.Fatalf("options %+v", p)
	}
}

func TestChromePath(t *testing.T) {
	t.Setenv(EnvChromePath, "/nonexistent/chrome")
	if _, err := New(Config{}); err == nil || !strings.Contains(err.Error(), "/nonexistent/chrome") {
		t.Fatalf("env path not used: %v", err)
	}
	if _, err := New(Config{ChromePath: "/also/missing"}); err == nil || !strings.Contains(err.Error(), "/also/missing") {
		t.Fatalf("config path not preferred: %v", err)
	}
}

func chrome(t *testing.T) *Renderer {
	t.Helper()
	// Hosted CI runners restrict the user namespaces Chrome's sandbox needs.
	r, err := New(Config{NoSandbox: os.Getenv("GITHUB_ACTIONS") == "true"})
	if errors.Is(err, ErrNoChrome) {
		t.Skip("no Chrome or Chromium found; set " + EnvChromePath)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestRenderWithChrome(t *testing.T) {
	r := chrome(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/css")
		w.Write([]byte("body{color:red}"))
	}))
	defer srv.Close()
	html := []byte(`<!doctype html><html><head><title>Invoice</title>
<link rel="stylesheet" href="` + srv.URL + `/blocked.css">
<style>body{font-family:sans-serif}</style></head>
<body><h1>Invoice 42</h1><img src="file:///etc/passwd"><img src="` + srv.URL + `/img.png">
<script>document.title = "ran"</script></body></html>`)

	ctx := context.Background()
	var asked sync.Map
	refuse := func(u string) bool { asked.Store(u, true); return false }
	var wg sync.WaitGroup
	results := make([][]byte, 3)
	errs := make([]error, 3)
	for i := range results {
		wg.Go(func() {
			results[i], errs[i] = r.Render(ctx, html, Options{Paper: Letter, Margins: &Margins{}, PrintBackground: true, Timeout: 20 * time.Second, AllowURL: refuse})
		})
	}
	wg.Wait()
	for i, out := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !bytes.HasPrefix(out, []byte("%PDF-")) || len(out) < 500 {
			t.Fatalf("not a PDF: %q", out[:min(len(out), 20)])
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("browser fetched %d blocked URLs", hits.Load())
	}
	for _, u := range []string{srv.URL + "/blocked.css", srv.URL + "/img.png"} {
		if _, ok := asked.Load(u); !ok {
			t.Fatalf("request for %s was not intercepted", u)
		}
	}

	// Allowed requests continue to the network. (Chrome's own local-network
	// protection then refuses this loopback server, so only the decision is
	// checked here.)
	allowed, err := r.Render(ctx, html, Options{AllowURL: func(u string) bool { return strings.HasPrefix(u, srv.URL+"/") }})
	if err != nil || !bytes.HasPrefix(allowed, []byte("%PDF-")) {
		t.Fatal(err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Render(cctx, html, Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled render: %v", err)
	}
	r.Close()
	if _, err := r.Render(ctx, html, Options{}); err == nil {
		t.Fatal("render after Close succeeded")
	}
}
