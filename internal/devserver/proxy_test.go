package devserver

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func strict(t *testing.T, body string, h http.Header) {
	t.Helper()
	if h.Get("Content-Security-Policy") != settings.DefaultContentSecurityPolicy || strings.Count(body, clientScript) != 1 || strings.Count(body, "<script") != 1 || strings.Contains(body, "<style") || strings.Contains(body, "style=") {
		t.Fatalf("CSP: %s %v", body, h)
	}
}

func TestReversePreservesHeadersAndStrictCSP(t *testing.T) {
	const document = "<html><body>İstanbul</body></html>"
	child := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name, want := range map[string]string{"Origin": "https://app.test", "HX-Current-URL": "https://app.test/form", "X-Forwarded-For": "192.0.2.1", "X-Forwarded-Proto": "https", "Accept-Encoding": "identity"} {
			if r.Header.Get(name) != want {
				t.Errorf("%s: %s", name, r.Header.Get(name))
			}
		}
		if r.Host != "app.test" {
			t.Errorf("host: %s", r.Host)
		}
		w.Header().Set("Content-Security-Policy", settings.DefaultContentSecurityPolicy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("ETag", `"old"`)
		switch r.URL.Path {
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			gz.Write([]byte(document))
			gz.Close()
		case "/duplicate":
			io.WriteString(w, document+clientScript)
		default:
			io.WriteString(w, document)
		}
	}))
	defer child.Close()
	p := newProxy(t.TempDir(), time.Second)
	p.publish(child.Listener.Addr().String(), assets{}, true)
	for _, route := range []string{"/", "/gzip", "/duplicate", "/htmx"} {
		r := httptest.NewRequest("GET", "http://app.test"+route, nil)
		r.Header.Set("Origin", "https://app.test")
		r.Header.Set("HX-Current-URL", "https://app.test/form")
		r.Header.Set("X-Forwarded-For", "192.0.2.1")
		r.Header.Set("X-Forwarded-Proto", "https")
		if route == "/htmx" {
			r.Header.Set("HX-Request", "TrUe")
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		body, h := w.Body.String(), w.Header()
		if route == "/htmx" {
			if body != document {
				t.Fatal(body)
			}
			continue
		}
		strict(t, body, h)
		if route != "/duplicate" && !strings.Contains(body, "İstanbul"+clientScript+"</body>") {
			t.Fatal(body)
		}
		if strings.ReplaceAll(body, clientScript, "") != document || h.Get("Content-Length") != strconv.Itoa(len(body)) || h.Get("Content-Encoding") != "" || h.Get("ETag") != "" {
			t.Fatal(body, h)
		}
	}
}

func TestGateTimeoutCancellationAndAssets(t *testing.T) {
	p := newProxy(t.TempDir(), 10*time.Millisecond)
	r := httptest.NewRequest("GET", "http://localhost/", nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	strict(t, w.Body.String(), w.Header())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r.WithContext(ctx))
	if w.Body.Len() != 0 {
		t.Fatal("canceled request wrote a response")
	}
	for _, file := range []string{"client.js", "client.css"} {
		w = httptest.NewRecorder()
		req := httptest.NewRequest("GET", "http://localhost"+devPath+file, nil)
		req.RemoteAddr = "127.0.0.1:44321"
		p.ServeHTTP(w, req)
		body := w.Body.String()
		if w.Code != 200 || body == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w)
		}
		for _, bad := range []string{"<script", "<style", "style=", ".style.", "innerHTML", "unsafe-inline"} {
			if strings.Contains(body, bad) {
				t.Fatal(file, bad)
			}
		}
		if file == "client.js" {
			for _, want := range []string{"attachShadow", "client.css", "EventSource", "css-update", "next.onload", "location.reload()", "startup-error", "build-error"} {
				if !strings.Contains(body, want) {
					t.Fatal(want)
				}
			}
		}
	}
	p.fail(&problem{State: buildError, Message: "<script>bad()</script>"})
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	strict(t, w.Body.String(), w.Header())
	r.Host = "external.invalid"
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal("untrusted Host received project diagnostics")
	}
}

func TestLiveStylesheetSurvivesDiskReplacement(t *testing.T) {
	t.Setenv("CICADEL_STATIC_URL", "")
	const name = "project/static/app.css"
	a := newAssets(t.TempDir(), map[string]fileCacheEntry{name: {}}, stylesheet{name, []byte("body{}")})
	for _, url := range []string{"/static/project/app.css", "/static/project/app.012345abcdef.css"} {
		w := httptest.NewRecorder()
		if !a.serve(w, httptest.NewRequest("GET", url, nil)) || w.Body.String() != "body{}" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(url, w)
		}
	}
}

func TestDiagnosticExcerptBoundaries(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".env"), "BAD LINE\nOTHER='sensitive value'\n")
	write(t, filepath.Join(root, "view.go"), "outside\nfirst\n3\n4\n5\n6\nproblem\npassword := \"private\"\n9\n10\n11\nlast\noutside\n")
	e := diagnose(root, buildError, errors.New("compile failed"), "view.go:7:1: sensitive value")
	if strings.Contains(e.Message, "sensitive value") || strings.Contains(e.Excerpt, "private") || strings.Contains(e.Excerpt, "outside") ||
		!strings.Contains(e.Excerpt, "first") || !strings.Contains(e.Excerpt, "last") || strings.Count(e.Excerpt, "\n") != 11 {
		t.Fatal(e)
	}
}
