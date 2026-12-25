package errorpages_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type result struct {
	status int
	header http.Header
	body   string
}

func serve(t *testing.T, h http.Handler, method, path string, header map[string]string) result {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return result{w.Code, w.Header(), w.Body.String()}
}

var browser = map[string]string{"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"}

func TestPlainTextErrorsBecomePages(t *testing.T) {
	h := errorpages.Middleware(errorpages.Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			http.NotFound(w, r)
		case "/secret":
			http.Error(w, "pq: relation users does not exist", http.StatusInternalServerError)
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "<p>custom</p>")
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"bad"}`)
		case "/method":
			w.Header().Set("Allow", "GET")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		default:
			_, _ = io.WriteString(w, "fine")
		}
	}))
	res := serve(t, h, "GET", "/missing", browser)
	if res.status != 404 || !strings.HasPrefix(res.header.Get("Content-Type"), "text/html") || !strings.Contains(res.body, "<h1>Page not found</h1>") || !strings.Contains(res.body, "<!doctype html>") {
		t.Fatal(res)
	}
	res = serve(t, h, "GET", "/secret", browser)
	if res.status != 500 || strings.Contains(res.body, "relation users") || !strings.Contains(res.body, "Server error") {
		t.Fatal("handler message leaked or no page", res)
	}
	if res = serve(t, h, "GET", "/html", browser); res.status != 404 || res.body != "<p>custom</p>" {
		t.Fatal("handler HTML replaced", res)
	}
	if res = serve(t, h, "GET", "/json", browser); res.status != 400 || res.body != `{"error":"bad"}` {
		t.Fatal("JSON replaced", res)
	}
	if res = serve(t, h, "GET", "/missing", map[string]string{"Accept": "application/json"}); res.status != 404 || res.body != "404 page not found\n" {
		t.Fatal("API client got a page", res)
	}
	for _, accept := range []string{"", "*/*", "text/*"} {
		if res = serve(t, h, "GET", "/missing", map[string]string{"Accept": accept}); res.status != 404 || res.body != "404 page not found\n" {
			t.Fatalf("Accept %q got a page: %v", accept, res)
		}
	}
	if res = serve(t, h, "GET", "/missing", map[string]string{"Accept": "text/html;q=0, application/json"}); res.body != "404 page not found\n" {
		t.Fatal("q=0 ignored", res)
	}
	if res = serve(t, h, "POST", "/method", browser); res.status != 405 || res.header.Get("Allow") != "GET" || !strings.Contains(res.body, "Method not allowed") {
		t.Fatal(res)
	}
	if res = serve(t, h, "GET", "/ok", browser); res.status != 200 || res.body != "fine" {
		t.Fatal(res)
	}
}

func TestPanicsRenderServerErrorAndReport(t *testing.T) {
	var logs bytes.Buffer
	var reported any
	var stack []byte
	h := errorpages.Middleware(errorpages.Options{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		Report: func(_ *http.Request, v any, s []byte) { reported, stack = v, s },
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", "attachment")
		panic("boom")
	}))
	h = observability.Middleware(slog.New(slog.NewJSONHandler(io.Discard, nil)), nil)(h)
	res := serve(t, h, "GET", "/", browser)
	if res.status != 500 || !strings.Contains(res.body, "Server error") || res.header.Get("Content-Disposition") != "" || !strings.HasPrefix(res.header.Get("Content-Type"), "text/html") {
		t.Fatal(res)
	}
	if id := res.header.Get("X-Request-ID"); id == "" || !strings.Contains(res.body, id) || !strings.Contains(logs.String(), id) {
		t.Fatal("request ID missing", res.body, logs.String())
	}
	if reported != "boom" || !bytes.Contains(stack, []byte("errorpages_test")) || !strings.Contains(logs.String(), "request panic") {
		t.Fatal(reported, logs.String())
	}
}

func TestPanicAfterCommitAbortsConnection(t *testing.T) {
	h := errorpages.Middleware(errorpages.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "partial")
		panic("late")
	}))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v", v)
		}
	}()
	serve(t, h, "GET", "/", browser)
	t.Fatal("no abort")
}

func TestAbortHandlerPassesThrough(t *testing.T) {
	h := errorpages.Middleware(errorpages.Options{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v", v)
		}
	}()
	serve(t, h, "GET", "/", browser)
}

func TestCSRFFailurePage(t *testing.T) {
	sessions := security.NewSessions(memstore.New(), false)
	h := sessions.LoadAndSave(errorpages.Middleware(errorpages.Options{})(sessions.CSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))))
	r := httptest.NewRequest("POST", "/", strings.NewReader("csrf_token=bad"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Form expired") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Body.String(), w.Header())
	}
	plain := errorpages.Middleware(errorpages.Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "Forbidden", 403) }))
	if res := serve(t, plain, "GET", "/", browser); !strings.Contains(res.body, "Access denied") {
		t.Fatal(res)
	}
}

func TestHTMXPartialRequestsGetAnEventNotAPage(t *testing.T) {
	h := errorpages.Middleware(errorpages.Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("HX-Trigger", "saved")
		http.Error(w, "Forbidden", http.StatusForbidden)
	}))
	res := serve(t, h, "POST", "/", map[string]string{"HX-Request": "true", "HX-Request-Type": "partial"})
	if res.status != 403 || res.header.Get("HX-Reswap") != "none" || strings.Contains(res.body, "<html") {
		t.Fatal(res)
	}
	var trigger map[string]map[string]any
	if err := json.Unmarshal([]byte(res.header.Get("HX-Trigger")), &trigger); err != nil || trigger[errorpages.Event]["status"] != float64(403) || trigger[errorpages.Event]["title"] != "Access denied" {
		t.Fatal(res.header.Get("HX-Trigger"), err)
	}
	// A full-page htmx navigation (boost, history restore) gets the page.
	res = serve(t, h, "GET", "/", map[string]string{"HX-Request": "true", "HX-Request-Type": "full", "Accept": "text/html"})
	if res.status != 403 || !strings.Contains(res.body, "<h1>Access denied</h1>") {
		t.Fatal(res)
	}
}

func TestCustomPageAndRenderFailure(t *testing.T) {
	page := func(r *http.Request, e errorpages.Error) ui.Content {
		return ui.Fragment(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
			_, err := io.WriteString(w, "<main data-code=\""+e.Code()+"\">"+templ.EscapeString(e.Title)+" at "+templ.EscapeString(r.URL.Path)+"</main>")
			return err
		}))
	}
	h := errorpages.Middleware(errorpages.Options{Page: page})(http.NotFoundHandler())
	if res := serve(t, h, "GET", "/gone", browser); res.status != 404 || res.body != `<main data-code="404">Page not found at /gone</main>` {
		t.Fatal(res)
	}
	var logs bytes.Buffer
	broken := func(*http.Request, errorpages.Error) ui.Content {
		return ui.Fragment(templ.ComponentFunc(func(context.Context, io.Writer) error { return io.ErrUnexpectedEOF }))
	}
	h = errorpages.Middleware(errorpages.Options{Page: broken, Logger: slog.New(slog.NewTextHandler(&logs, nil))})(http.NotFoundHandler())
	if res := serve(t, h, "GET", "/gone", browser); res.status != 404 || res.body != "Page not found\n" || !strings.Contains(logs.String(), "error page render failed") {
		t.Fatal(res, logs.String())
	}
}

func TestStreamingAndFlushPassThrough(t *testing.T) {
	h := errorpages.Middleware(errorpages.Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "chunk")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !w.Flushed || w.Body.String() != "chunk" {
		t.Fatal(w.Flushed, w.Body.String())
	}
}

func TestApplicationRouterErrorsRenderPages(t *testing.T) {
	routes := []urls.Route{urls.Path("GET", "/notes/", "notes:list", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "notes") })}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "notes", Routes: routes}}, errorpages.Middleware(errorpages.Options{}))
	client := apptest.NewClient(app)
	client.Request(t, "GET", "/missing/", nil, http.Header{"Accept": {"text/html"}}).Status(t, 404).Contains(t, "<h1>Page not found</h1>")
	client.Get(t, "/notes/").Status(t, 200).Contains(t, "notes")
}

func TestNewCopy(t *testing.T) {
	for status, title := range map[int]string{400: "Bad request", 413: "Request too large", 429: "Too many requests", 418: "I'm a teapot", 503: "Service unavailable", 507: "Server error", 499: "Error"} {
		if e := errorpages.New(status, ""); e.Title != title || e.Description == "" {
			t.Fatal(status, e)
		}
	}
}

func TestHijackPassesThrough(t *testing.T) {
	hijacked := make(chan error, 1)
	h := errorpages.Middleware(errorpages.Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: close\r\n\r\n")
			_ = rw.Flush()
			_ = conn.Close()
		}
		hijacked <- err
	}))
	server := httptest.NewServer(h)
	defer server.Close()
	res, err := server.Client().Get(server.URL)
	if err == nil {
		res.Body.Close()
	}
	if err := <-hijacked; err != nil {
		t.Fatal(err)
	}
}
