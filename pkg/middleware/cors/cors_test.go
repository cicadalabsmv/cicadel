package cors

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewValidation(t *testing.T) {
	valid := []Config{
		{},
		{AllowedOrigins: []string{"*"}},
		{AllowedOrigins: []string{"https://app.example.com", "http://localhost:3000"}, AllowCredentials: true, AllowedHeaders: []string{"Authorization", "Content-Type"}, ExposedHeaders: []string{"X-Request-Id"}, MaxAge: 10 * time.Minute},
		{AllowedOrigins: []string{"https://[::1]:8443"}},
	}
	for _, cfg := range valid {
		if _, err := New(cfg); err != nil {
			t.Fatalf("valid config %+v rejected: %v", cfg, err)
		}
	}

	invalid := []struct {
		name string
		cfg  Config
	}{
		{"wildcard origin with credentials", Config{AllowedOrigins: []string{"*"}, AllowCredentials: true}},
		{"wildcard header with credentials", Config{AllowedOrigins: []string{"https://a.test"}, AllowedHeaders: []string{"*"}, AllowCredentials: true}},
		{"wildcard exposed header with credentials", Config{AllowedOrigins: []string{"https://a.test"}, ExposedHeaders: []string{"*"}, AllowCredentials: true}},
		{"wildcard method with credentials", Config{AllowedOrigins: []string{"https://a.test"}, AllowedMethods: []string{"*"}, AllowCredentials: true}},
		{"origin with path", Config{AllowedOrigins: []string{"https://a.test/"}}},
		{"origin with subpath", Config{AllowedOrigins: []string{"https://a.test/app"}}},
		{"origin with query", Config{AllowedOrigins: []string{"https://a.test?x=1"}}},
		{"origin with fragment", Config{AllowedOrigins: []string{"https://a.test#frag"}}},
		{"origin with userinfo", Config{AllowedOrigins: []string{"https://user@a.test"}}},
		{"origin with whitespace", Config{AllowedOrigins: []string{" https://a.test"}}},
		{"origin with CRLF", Config{AllowedOrigins: []string{"https://a.test\r\nX-Evil: 1"}}},
		{"non-http scheme", Config{AllowedOrigins: []string{"javascript://a.test"}}},
		{"file scheme", Config{AllowedOrigins: []string{"file:///etc/passwd"}}},
		{"null origin", Config{AllowedOrigins: []string{"null"}}},
		{"empty origin", Config{AllowedOrigins: []string{""}}},
		{"invalid port", Config{AllowedOrigins: []string{"https://a.test:99999"}}},
		{"empty port", Config{AllowedOrigins: []string{"https://a.test:"}}},
		{"percent in origin", Config{AllowedOrigins: []string{"https://a.test%2f"}}},
		{"invalid method CRLF", Config{AllowedOrigins: []string{"https://a.test"}, AllowedMethods: []string{"GET\r\n"}}},
		{"invalid method space", Config{AllowedOrigins: []string{"https://a.test"}, AllowedMethods: []string{"GET POST"}}},
		{"invalid allowed header CRLF", Config{AllowedOrigins: []string{"https://a.test"}, AllowedHeaders: []string{"X-A\r\nB"}}},
		{"invalid exposed header comma", Config{AllowedOrigins: []string{"https://a.test"}, ExposedHeaders: []string{"X-A, X-B"}}},
		{"negative MaxAge", Config{AllowedOrigins: []string{"https://a.test"}, MaxAge: -time.Second}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg); err == nil {
				t.Fatalf("expected error for %s (%+v)", tc.name, tc.cfg)
			}
		})
	}
}

func TestMiddlewareActualRequests(t *testing.T) {
	p, err := New(Config{
		AllowedOrigins:   []string{"https://app.example.com"},
		ExposedHeaders:   []string{"X-Request-Id", "ETag"},
		AllowCredentials: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// No Origin header: Vary: Origin still set, no ACAO.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api", nil))
	if w.Code != http.StatusOK || w.Header().Get("Vary") != "Origin" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("no origin: code=%d hdr=%v", w.Code, w.Header())
	}

	// Allowed origin (case-insensitive match returns canonical configured origin).
	req := httptest.NewRequest("GET", "/api", nil)
	req.Header.Set("Origin", "https://APP.EXAMPLE.COM")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK ||
		w.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		w.Header().Get("Access-Control-Allow-Credentials") != "true" ||
		w.Header().Get("Access-Control-Expose-Headers") != "X-Request-Id, ETag" ||
		w.Header().Get("Vary") != "Origin" {
		t.Fatalf("allowed origin: code=%d hdr=%v", w.Code, w.Header())
	}

	// Disallowed origin: never reflected, no ACAO, Vary: Origin still set.
	for _, evil := range []string{"https://evil.test", "https://app.example.com.evil.test", "null", "https://evil.test\r\nX-Injected: 1"} {
		req := httptest.NewRequest("GET", "/api", nil)
		req.Header.Set("Origin", evil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("disallowed origin %q received CORS headers: %v", evil, w.Header())
		}
		if w.Header().Get("Vary") != "Origin" {
			t.Fatalf("disallowed origin %q missing Vary: Origin", evil)
		}
	}
}

func TestMiddlewarePreflight(t *testing.T) {
	p, err := New(Config{
		AllowedOrigins:   []string{"https://app.example.com"},
		AllowedMethods:   []string{"GET", "POST", "DELETE"},
		AllowedHeaders:   []string{"Authorization", "Content-Type"},
		AllowCredentials: true,
		MaxAge:           5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	downstreamCalled := false
	h := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downstreamCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	// Valid preflight -> 204, downstream not invoked.
	req := httptest.NewRequest("OPTIONS", "/api/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "DELETE")
	req.Header.Set("Access-Control-Request-Headers", "content-type, AUTHORIZATION")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if downstreamCalled {
		t.Fatal("downstream invoked on preflight")
	}
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", w.Code)
	}
	if w.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		w.Header().Get("Access-Control-Allow-Credentials") != "true" ||
		w.Header().Get("Access-Control-Allow-Methods") != "GET, POST, DELETE" ||
		w.Header().Get("Access-Control-Allow-Headers") != "Authorization, Content-Type" ||
		w.Header().Get("Access-Control-Max-Age") != "300" {
		t.Fatalf("preflight headers: %v", w.Header())
	}
	vary := w.Header().Get("Vary")
	for _, want := range []string{"Origin", "Access-Control-Request-Method", "Access-Control-Request-Headers"} {
		if !strings.Contains(vary, want) {
			t.Fatalf("preflight Vary missing %q: %q", want, vary)
		}
	}

	// Rejected preflight: disallowed origin -> 403, no ACAO, downstream not invoked.
	req = httptest.NewRequest("OPTIONS", "/api/items", nil)
	req.Header.Set("Origin", "https://evil.test")
	req.Header.Set("Access-Control-Request-Method", "GET")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if downstreamCalled || w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed origin preflight: called=%v code=%d hdr=%v", downstreamCalled, w.Code, w.Header())
	}

	// Rejected preflight: disallowed method -> 403, no ACAO.
	req = httptest.NewRequest("OPTIONS", "/api/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "PUT")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if downstreamCalled || w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed method preflight: called=%v code=%d hdr=%v", downstreamCalled, w.Code, w.Header())
	}

	// Rejected preflight: disallowed header -> 403, no ACAO.
	req = httptest.NewRequest("OPTIONS", "/api/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "X-Forbidden")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if downstreamCalled || w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("disallowed header preflight: called=%v code=%d hdr=%v", downstreamCalled, w.Code, w.Header())
	}

	// Non-preflight OPTIONS (no Access-Control-Request-Method) passes to downstream.
	req = httptest.NewRequest("OPTIONS", "/api/items", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !downstreamCalled || w.Code != http.StatusOK {
		t.Fatalf("plain OPTIONS should reach downstream: called=%v code=%d", downstreamCalled, w.Code)
	}
}

func TestWildcardAndDefaultMethods(t *testing.T) {
	p, err := New(Config{AllowedOrigins: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	h := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Actual request gets literal "*", never reflects the origin.
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Origin", "https://any.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("wildcard response: %v", w.Header())
	}

	// Default AllowedMethods are GET, HEAD, POST.
	req = httptest.NewRequest("OPTIONS", "/", nil)
	req.Header.Set("Origin", "https://any.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Methods") != "GET, HEAD, POST" {
		t.Fatalf("default methods preflight: code=%d hdr=%v", w.Code, w.Header())
	}

	req = httptest.NewRequest("OPTIONS", "/", nil)
	req.Header.Set("Origin", "https://any.example")
	req.Header.Set("Access-Control-Request-Method", "DELETE")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("DELETE should fail with default methods, got %d", w.Code)
	}
}

func TestCORSConcurrent(t *testing.T) {
	p, err := New(Config{
		AllowedOrigins: []string{"https://app.example.com"},
		AllowedMethods: []string{"GET", "POST"},
		AllowedHeaders: []string{"X-Token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/", nil)
			if i%2 == 0 {
				req.Header.Set("Origin", "https://app.example.com")
			} else {
				req.Header.Set("Origin", "https://evil.test")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			acao := w.Header().Get("Access-Control-Allow-Origin")
			if i%2 == 0 && acao != "https://app.example.com" {
				t.Errorf("allowed origin failed: %q", acao)
			}
			if i%2 == 1 && acao != "" {
				t.Errorf("disallowed origin got ACAO: %q", acao)
			}
		}(i)
	}
	wg.Wait()
}

func FuzzCORSOrigin(f *testing.F) {
	for _, s := range []string{
		"https://app.example.com",
		"http://localhost:8080",
		"https://evil.test",
		"https://app.example.com/",
		"https://app.example.com?a=1",
		"https://app.example.com#x",
		"https://user@app.example.com",
		"https://app.example.com\r\nX-Evil: 1",
		"null",
		"*",
		"javascript:alert(1)",
		"https://[::1]:443",
		"",
	} {
		f.Add(s)
	}

	strictPolicy, err := New(Config{
		AllowedOrigins:   []string{"https://app.example.com"},
		AllowCredentials: true,
	})
	if err != nil {
		f.Fatal(err)
	}
	h := strictPolicy.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	f.Fuzz(func(t *testing.T, origin string) {
		// Config validation invariants.
		if _, err := New(Config{AllowedOrigins: []string{origin}}); err == nil && origin != "*" {
			if strings.ContainsAny(origin, " \t\r\n?#@\\") {
				t.Fatalf("New accepted malformed origin %q", origin)
			}
			lower := strings.ToLower(origin)
			if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
				t.Fatalf("New accepted non-http(s) origin %q", origin)
			}
		}

		// Runtime reflection invariants: strict policy must NEVER emit anything
		// other than "" or its exact configured origin.
		req := httptest.NewRequest("GET", "/api", nil)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		acao := w.Header().Get("Access-Control-Allow-Origin")
		if acao != "" && acao != "https://app.example.com" {
			t.Fatalf("reflected unexpected origin %q for input %q", acao, origin)
		}
	})
}
