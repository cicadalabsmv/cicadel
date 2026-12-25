package security_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func TestCSRFOriginAndFetchMetadata(t *testing.T) {
	t.Parallel()
	sessions := security.NewSessions(memstore.New(), true)
	var token string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		token = sessions.CSRFToken(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /submit", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /webhook", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})

	handler := sessions.LoadAndSave(sessions.CSRFWithOptions(security.CSRFOptions{
		TrustedOrigins: []string{"https://trusted.example.com", "https://*.partner.example.com"},
		Exempt: func(r *http.Request) bool {
			return r.URL.Path == "/webhook"
		},
	})(mux))

	// Fetch session cookie + CSRF token.
	getReq := httptest.NewRequest(http.MethodGet, "https://app.example.com/token", nil)
	getReq.TLS = &tls.ConnectionState{HandshakeComplete: true}
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	cookies := getRec.Result().Cookies()
	if len(cookies) == 0 || len(token) != 64 {
		t.Fatalf("failed to bootstrap session: cookies=%d tokenLen=%d", len(cookies), len(token))
	}

	post := func(origin, fetchSite, path string, https bool, withToken bool) int {
		req := httptest.NewRequest(http.MethodPost, "https://app.example.com"+path, strings.NewReader("a=1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if https {
			req.TLS = &tls.ConnectionState{HandshakeComplete: true}
		} else {
			req.TLS = nil
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if withToken {
			req.Header.Set("X-CSRF-Token", token)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	cases := []struct {
		name      string
		origin    string
		fetchSite string
		path      string
		https     bool
		withToken bool
		want      int
	}{
		{"same_origin_explicit_port", "https://app.example.com:443", "same-origin", "/submit", true, true, 204},
		{"same_origin_no_fetch_header", "https://app.example.com", "", "/submit", true, true, 204},
		{"no_origin_legacy_client", "", "", "/submit", true, true, 204},
		{"scheme_downgrade_rejected", "http://app.example.com", "same-origin", "/submit", true, true, 403},
		{"null_origin_rejected", "null", "cross-site", "/submit", true, true, 403},
		{"null_origin_same_origin_fetch_site_rejected", "null", "same-origin", "/submit", true, true, 403},
		{"untrusted_origin_rejected", "https://evil.example.com", "cross-site", "/submit", true, true, 403},
		{"cross_site_without_origin_rejected", "", "cross-site", "/submit", true, true, 403},
		{"trusted_exact_origin_allowed", "https://trusted.example.com", "cross-site", "/submit", true, true, 204},
		{"trusted_wildcard_subdomain_allowed", "https://sub.partner.example.com", "cross-site", "/submit", true, true, 204},
		{"trusted_wildcard_apex_rejected", "https://partner.example.com", "cross-site", "/submit", true, true, 403},
		{"trusted_origin_still_requires_token", "https://trusted.example.com", "cross-site", "/submit", true, false, 403},
		{"unknown_fetch_site_rejected", "https://app.example.com", "weird", "/submit", true, true, 403},
		{"exempt_webhook_skips_csrf", "https://evil.example.com", "cross-site", "/webhook", true, false, 202},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := post(tc.origin, tc.fetchSite, tc.path, tc.https, tc.withToken); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestSessionOptionsCSRFTrustedOrigins(t *testing.T) {
	t.Parallel()
	sessions := security.NewSessionsWithOptions(memstore.New(), security.SessionOptions{
		Secure:             true,
		CSRFTrustedOrigins: []string{"https://trusted.example.com", "https://*.partner.example.com"},
	})

	var token string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) {
		token = sessions.CSRFToken(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /submit", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	runCases := func(t *testing.T, h http.Handler, cases []struct {
		name      string
		origin    string
		fetchSite string
		withToken bool
		want      int
	}) {
		t.Helper()
		token = ""
		getReq := httptest.NewRequest(http.MethodGet, "https://app.example.com/token", nil)
		getReq.TLS = &tls.ConnectionState{HandshakeComplete: true}
		getRec := httptest.NewRecorder()
		h.ServeHTTP(getRec, getReq)
		cookies := getRec.Result().Cookies()
		if len(cookies) == 0 || len(token) != 64 {
			t.Fatalf("failed to bootstrap session: cookies=%d tokenLen=%d", len(cookies), len(token))
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "https://app.example.com/submit", strings.NewReader("a=1"))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.TLS = &tls.ConnectionState{HandshakeComplete: true}
				for _, c := range cookies {
					req.AddCookie(c)
				}
				if tc.withToken {
					req.Header.Set("X-CSRF-Token", token)
				}
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				if tc.fetchSite != "" {
					req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != tc.want {
					t.Fatalf("got %d, want %d", rec.Code, tc.want)
				}
			})
		}
	}

	defaultCases := []struct {
		name      string
		origin    string
		fetchSite string
		withToken bool
		want      int
	}{
		{"same_origin_allowed", "https://app.example.com", "same-origin", true, 204},
		{"trusted_exact_origin_allowed", "https://trusted.example.com", "cross-site", true, 204},
		{"trusted_wildcard_subdomain_allowed", "https://sub.partner.example.com", "cross-site", true, 204},
		{"untrusted_origin_rejected", "https://evil.example.com", "cross-site", true, 403},
		{"null_origin_rejected", "null", "cross-site", true, 403},
		{"trusted_origin_missing_token_rejected", "https://trusted.example.com", "cross-site", false, 403},
	}

	t.Run("Sessions.CSRF", func(t *testing.T) {
		runCases(t, sessions.LoadAndSave(sessions.CSRF(mux)), defaultCases)
	})
	t.Run("Sessions.CSRFWithOptions_nil_inherits_defaults", func(t *testing.T) {
		runCases(t, sessions.LoadAndSave(sessions.CSRFWithOptions(security.CSRFOptions{})(mux)), defaultCases)
	})
	t.Run("Sessions.CSRFWithOptions_non_nil_empty_overrides_defaults", func(t *testing.T) {
		runCases(t, sessions.LoadAndSave(sessions.CSRFWithOptions(security.CSRFOptions{
			TrustedOrigins: []string{},
		})(mux)), []struct {
			name      string
			origin    string
			fetchSite string
			withToken bool
			want      int
		}{
			{"same_origin_allowed", "https://app.example.com", "same-origin", true, 204},
			{"session_default_origin_rejected_when_overridden_empty", "https://trusted.example.com", "cross-site", true, 403},
		})
	})
	t.Run("Sessions.CSRFWithOptions_non_nil_replaces_defaults", func(t *testing.T) {
		runCases(t, sessions.LoadAndSave(sessions.CSRFWithOptions(security.CSRFOptions{
			TrustedOrigins: []string{"https://override.example.com"},
		})(mux)), []struct {
			name      string
			origin    string
			fetchSite string
			withToken bool
			want      int
		}{
			{"override_origin_allowed", "https://override.example.com", "cross-site", true, 204},
			{"session_default_origin_rejected_when_replaced", "https://trusted.example.com", "cross-site", true, 403},
		})
	})
}

func TestValidateTrustedOrigin(t *testing.T) {
	t.Parallel()
	valid := []struct {
		raw       string
		allowHTTP bool
	}{
		{"https://example.com", false},
		{"https://example.com:8443", false},
		{"https://*.example.com", false},
		{"http://localhost:8000", true},
	}
	for _, tc := range valid {
		if err := security.ValidateTrustedOrigin(tc.raw, tc.allowHTTP); err != nil {
			t.Fatalf("expected %q valid (allowHTTP=%v): %v", tc.raw, tc.allowHTTP, err)
		}
	}
	invalid := []struct {
		raw       string
		allowHTTP bool
	}{
		{"", true},
		{"http://example.com", false},
		{"https://example.com/", true},
		{"https://example.com/path", true},
		{"https://user@example.com", true},
		{"https://*", true},
		{"https://*.*.example.com", true},
		{"https://*.127.0.0.1", true},
		{"https://EXAMPLE.com", true},
		{"javascript://example.com", true},
	}
	for _, tc := range invalid {
		if err := security.ValidateTrustedOrigin(tc.raw, tc.allowHTTP); err == nil {
			t.Fatalf("expected %q invalid (allowHTTP=%v)", tc.raw, tc.allowHTTP)
		}
	}
}

func FuzzValidateTrustedOrigin(f *testing.F) {
	f.Add("https://example.com", false)
	f.Add("https://*.example.com:8443", false)
	f.Add("http://localhost:3000", true)
	f.Add("null", true)
	f.Add("https://a.com/path?x=1", true)
	f.Fuzz(func(t *testing.T, raw string, allowHTTP bool) {
		err := security.ValidateTrustedOrigin(raw, allowHTTP)
		if err == nil {
			if !strings.HasPrefix(raw, "https://") && (!allowHTTP || !strings.HasPrefix(raw, "http://")) {
				t.Fatalf("accepted invalid scheme %q (allowHTTP=%v)", raw, allowHTTP)
			}
			if strings.ContainsAny(raw, " \t\r\n\x00?#") || strings.HasSuffix(raw, "/") {
				t.Fatalf("accepted unsafe origin %q", raw)
			}
		}
	})
}
