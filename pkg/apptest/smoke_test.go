package apptest_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type smokeSpy struct {
	testing.TB
	errors []string
	fatals []string
}

func (s *smokeSpy) Helper() {}
func (s *smokeSpy) Errorf(format string, args ...any) {
	s.errors = append(s.errors, fmt.Sprintf(format, args...))
}
func (s *smokeSpy) Fatalf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.fatals = append(s.fatals, msg)
	panic(msg)
}

func TestAssertSiteSmokeHealthyAndBounds(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{
		Name: "site",
		Routes: []urls.Route{
			urls.Path("GET", "/", "home", func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<!doctype html>
<html>
<head><title>Home &amp; Index</title></head>
<body>
  <!-- <a href="/broken-comment">ignore comment</a> -->
  <script>var html = '<a href="/broken-script">ignore</a><form method="post"></form>';</script>
  <a href="/about">About</a>
  <a href=/contact>Contact</a>
  <a href="/old-page">Redirect</a>
  <a href="/api/health">Health JSON</a>
  <a href="/ignored/broken">Ignored</a>
  <a href="https://external.example/404">External</a>
  <a href="mailto:test@example.com">Mail</a>
  <a href="#top">Fragment</a>
  <form method="get" action="/about"><input type="search" name="q"></form>
  <form method="post" action="/submit"><input type="hidden" name="csrf_token" value="0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"></form>
</body>
</html>`))
			}),
			urls.Path("GET", "/about", "about", func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><head><title>About</title></head><body><a href="/deep">Deep</a></body></html>`))
			}),
			urls.Path("GET", "/contact", "contact", func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><head><title>Contact</title></head><body><form method="POST"><input name='csrf_token' value='tok'></form></body></html>`))
			}),
			urls.Path("GET", "/old-page", "old", func(w http.ResponseWriter, r *http.Request) {
				_ = response.Redirect(w, r, "/about")
			}),
			urls.Path("GET", "/deep", "deep", func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><head><title>Deep</title></head><body><a href="/too-deep">Too Deep</a></body></html>`))
			}),
			urls.Path("GET", "/too-deep", "toodeep", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			}),
			urls.Path("GET", "/api/health", "health", func(w http.ResponseWriter, r *http.Request) {
				_ = response.JSON(w, http.StatusOK, map[string]bool{"ok": true})
			}),
		},
	}})

	client := apptest.NewClient(app)
	opts := apptest.DefaultSmokeOptions()
	opts.MaxDepth = 2 // visits / (0), /about (1), /deep (2), stops before /too-deep (3)
	opts.IgnorePrefixes = []string{"/ignored/"}
	apptest.AssertSiteSmokeWithOptions(t, client, opts, "/")

	// MaxPages bounds crawl even if more links exist.
	hits.Store(0)
	opts.MaxPages = 1
	opts.MaxDepth = 3
	apptest.AssertSiteSmokeWithOptions(t, client, opts, "/")
	if got := hits.Load(); got != 1 {
		t.Fatalf("MaxPages=1 visited %d pages, want 1", got)
	}
}

func TestAssertSiteSmokeDetectsFailures(t *testing.T) {
	t.Parallel()
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{
		Name: "badsite",
		Routes: []urls.Route{
			urls.Path("GET", "/broken-link", "broken_link", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<html><head><title>Start</title></head><body><a href="/does-not-exist">Missing</a></body></html>`))
			}),
			urls.Path("GET", "/server-error", "server_err", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<html><head><title>Start</title></head><body><a href="/boom">Boom</a></body></html>`))
			}),
			urls.Path("GET", "/boom", "boom", func(w http.ResponseWriter, r *http.Request) {
				response.Error(w, http.StatusInternalServerError)
			}),
			urls.Path("GET", "/no-title", "no_title", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<html><head><title>   </title></head><body><p>hi</p></body></html>`))
			}),
			urls.Path("GET", "/no-csrf", "no_csrf", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<html><head><title>Form</title></head><body><form method="post" action="/save"><input type="text" name="title"></form></body></html>`))
			}),
			urls.Path("GET", "/loop-a", "loop_a", func(w http.ResponseWriter, r *http.Request) {
				_ = response.Redirect(w, r, "/loop-b")
			}),
			urls.Path("GET", "/loop-b", "loop_b", func(w http.ResponseWriter, r *http.Request) {
				_ = response.Redirect(w, r, "/loop-a")
			}),
		},
	}})

	client := apptest.NewClient(app)
	cases := []struct {
		path string
		want string
	}{
		{"/broken-link", "status = 404"},
		{"/server-error", "status = 500"},
		{"/no-title", "missing or empty <title>"},
		{"/no-csrf", "missing csrf_token input"},
		{"/loop-a", "redirect loop"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			spy := &smokeSpy{TB: t}
			apptest.AssertSiteSmoke(spy, client, tc.path)
			joined := strings.Join(spy.errors, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("path %s errors = %q, want substring %q", tc.path, joined, tc.want)
			}
		})
	}
}
