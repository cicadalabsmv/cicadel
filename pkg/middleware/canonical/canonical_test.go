package canonical

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func TestHostValidation(t *testing.T) {
	for _, good := range []HostConfig{
		{Host: "example.com"},
		{Host: "example.com:8443", Status: http.StatusMovedPermanently},
		{Host: "sub.example.com", Status: http.StatusFound},
		{Host: "[::1]:8080", Status: http.StatusTemporaryRedirect},
		{Host: "127.0.0.1:8080", Status: http.StatusPermanentRedirect},
	} {
		if _, err := Host(good); err != nil {
			t.Fatalf("valid HostConfig %+v rejected: %v", good, err)
		}
	}

	for _, bad := range []HostConfig{
		{Host: ""},
		{Host: "https://example.com"},
		{Host: "example.com/path"},
		{Host: "user@example.com"},
		{Host: "example.com?q=1"},
		{Host: "example.com#frag"},
		{Host: "example.com\r\nX-Evil: 1"},
		{Host: "example.com evil.test"},
		{Host: "example.com\\evil"},
		{Host: "example.com%2f"},
		{Host: "example.com:"},
		{Host: "example.com:99999"},
		{Host: "example.com:0"},
		{Host: "example.com", Status: http.StatusSeeOther},
		{Host: "example.com", Status: http.StatusOK},
	} {
		if _, err := Host(bad); err == nil {
			t.Fatalf("invalid HostConfig %+v accepted", bad)
		}
	}
}

func TestHostRedirectsAndScheme(t *testing.T) {
	mw, err := Host(HostConfig{
		Host:        "example.com",
		ExemptPaths: []string{"/healthz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	// Matching host (case-insensitive) passes through.
	req := httptest.NewRequest("GET", "http://EXAMPLE.COM/posts?page=2", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !called || w.Code != http.StatusOK {
		t.Fatalf("matching host did not pass through: called=%v code=%d", called, w.Code)
	}

	// Exempt path bypasses redirect even with wrong host.
	called = false
	req = httptest.NewRequest("GET", "http://internal.local/healthz", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !called || w.Code != http.StatusOK {
		t.Fatalf("exempt path did not pass through: called=%v code=%d", called, w.Code)
	}

	// Mismatched HTTP host redirects with default 308 preserving path & query.
	called = false
	req = httptest.NewRequest("GET", "http://www.example.com/posts/42?sort=asc&a=1", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if called || w.Code != http.StatusPermanentRedirect {
		t.Fatalf("expected 308 redirect, called=%v code=%d", called, w.Code)
	}
	if got := w.Header().Get("Location"); got != "http://example.com/posts/42?sort=asc&a=1" {
		t.Fatalf("unexpected Location: %q", got)
	}

	// Direct TLS preserves https.
	req = httptest.NewRequest("GET", "https://www.example.com/secure?x=1", nil)
	req.TLS = &tls.ConnectionState{}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got := w.Header().Get("Location"); got != "https://example.com/secure?x=1" {
		t.Fatalf("TLS Location: %q", got)
	}

	// security.MarkHTTPS (trusted proxy) preserves https.
	req = httptest.NewRequest("GET", "http://www.example.com/proxied", nil)
	req = security.MarkHTTPS(req)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got := w.Header().Get("Location"); got != "https://example.com/proxied" {
		t.Fatalf("MarkHTTPS Location: %q", got)
	}

	// Raw untrusted X-Forwarded-Proto is ignored by default.
	req = httptest.NewRequest("GET", "http://www.example.com/untrusted", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got := w.Header().Get("Location"); got != "http://example.com/untrusted" {
		t.Fatalf("untrusted X-Forwarded-Proto should not upgrade scheme: %q", got)
	}

	// Opt-in TrustForwardedProto honors X-Forwarded-Proto: https.
	mwTrust, err := Host(HostConfig{Host: "example.com", Status: http.StatusMovedPermanently, TrustForwardedProto: true})
	if err != nil {
		t.Fatal(err)
	}
	hTrust := mwTrust(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req = httptest.NewRequest("GET", "http://www.example.com/behind-proxy", nil)
	req.Header.Set("X-Forwarded-Proto", "https, http")
	w = httptest.NewRecorder()
	hTrust.ServeHTTP(w, req)
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "https://example.com/behind-proxy" {
		t.Fatalf("TrustForwardedProto: code=%d loc=%q", w.Code, w.Header().Get("Location"))
	}
}

func TestSlashValidation(t *testing.T) {
	if _, err := Slash(SlashConfig{}); err == nil {
		t.Fatal("zero SlashMode accepted")
	}
	if _, err := Slash(SlashConfig{Mode: SlashMode(99)}); err == nil {
		t.Fatal("unknown SlashMode accepted")
	}
	if _, err := Slash(SlashConfig{Mode: AddTrailingSlash, Status: 303}); err == nil {
		t.Fatal("unsupported status 303 accepted")
	}
}

func TestSlashAddAndStrip(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	t.Run("AddTrailingSlash", func(t *testing.T) {
		mw, err := Slash(SlashConfig{
			Mode:           AddTrailingSlash,
			SkipExtensions: true,
			ExemptPrefixes: []string{"/api/"},
		})
		if err != nil {
			t.Fatal(err)
		}
		h := mw(okHandler)

		// Root never redirects.
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("root redirected: %d", w.Code)
		}

		// Adds trailing slash and preserves query string on GET and HEAD.
		for _, method := range []string{"GET", "HEAD"} {
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, "/docs/guide?v=1&lang=en", nil))
			if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/docs/guide/?v=1&lang=en" {
				t.Fatalf("%s: code=%d loc=%q", method, w.Code, w.Header().Get("Location"))
			}
		}

		// Non-GET/HEAD passes through.
		for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			w = httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, "/docs/guide", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("%s redirected: %d", method, w.Code)
			}
		}

		// Already has trailing slash.
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/docs/guide/", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("already-slashed path redirected: %d", w.Code)
		}

		// Skips file extensions when SkipExtensions is true.
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/static/app.css", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("extension path redirected: %d", w.Code)
		}

		// Exempt prefix bypasses redirect.
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/users", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("exempt prefix redirected: %d", w.Code)
		}
	})

	t.Run("StripTrailingSlash", func(t *testing.T) {
		mw, err := Slash(SlashConfig{
			Mode:   StripTrailingSlash,
			Status: http.StatusMovedPermanently,
		})
		if err != nil {
			t.Fatal(err)
		}
		h := mw(okHandler)

		// Root never redirects.
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("root redirected: %d", w.Code)
		}

		// Strips single and multiple trailing slashes, preserves query.
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/docs/guide/?q=search", nil))
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/docs/guide?q=search" {
			t.Fatalf("code=%d loc=%q", w.Code, w.Header().Get("Location"))
		}

		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/docs/guide///", nil))
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/docs/guide" {
			t.Fatalf("multiple trailing slashes: code=%d loc=%q", w.Code, w.Header().Get("Location"))
		}

		// Path without trailing slash passes through.
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/docs/guide", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("non-slashed path redirected: %d", w.Code)
		}
	})
}

func TestSlashOpenRedirectProtection(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	for _, mode := range []SlashMode{AddTrailingSlash, StripTrailingSlash} {
		mw, err := Slash(SlashConfig{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		h := mw(okHandler)
		for _, path := range []string{
			"//evil.test",
			"//evil.test/",
			"///evil.test/",
			"/\\evil.test",
			"/\\evil.test/",
		} {
			req := httptest.NewRequest("GET", "http://example.com/", nil)
			req.URL.Path = path
			req.URL.RawPath = ""
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if loc := w.Header().Get("Location"); loc != "" {
				t.Fatalf("mode=%d path=%q emitted unsafe redirect Location=%q", mode, path, loc)
			}
		}
	}
}

func TestCanonicalConcurrent(t *testing.T) {
	hostMW, err := Host(HostConfig{Host: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	slashMW, err := Slash(SlashConfig{Mode: StripTrailingSlash})
	if err != nil {
		t.Fatal(err)
	}
	h := hostMW(slashMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			if i%2 == 0 {
				h.ServeHTTP(w, httptest.NewRequest("GET", "http://www.example.com/a/", nil))
				if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "http://example.com/a/" {
					t.Errorf("host redirect failed: %d %q", w.Code, w.Header().Get("Location"))
				}
			} else {
				h.ServeHTTP(w, httptest.NewRequest("GET", "http://example.com/a/", nil))
				if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/a" {
					t.Errorf("slash redirect failed: %d %q", w.Code, w.Header().Get("Location"))
				}
			}
		}(i)
	}
	wg.Wait()
}
