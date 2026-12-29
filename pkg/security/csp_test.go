package security

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testDefaultCSP = "default-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

func TestValidateFormActionOrigin(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"https://checkout.stripe.com", "https://checkout.stripe.com"},
		{"HTTPS://Client.Example.COM", "https://client.example.com"},
		{"https://client.example.com:8443", "https://client.example.com:8443"},
		{"http://localhost:3000", "http://localhost:3000"},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"http://[::1]:3000", "http://[::1]:3000"},
		{"'self'", "'self'"},
	}
	for _, tc := range valid {
		got, err := ValidateFormActionOrigin(tc.in)
		if err != nil {
			t.Errorf("ValidateFormActionOrigin(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ValidateFormActionOrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		" ",
		"javascript:alert(1)",
		"data:text/html,<script>",
		"ftp://files.example.com",
		"https:",
		"http:",
		"*",
		"https://*.example.com",
		"'unsafe-inline'",
		"'none'",
		"https://example.com/path",
		"https://example.com/",
		"https://example.com?a=1",
		"https://example.com#frag",
		"https://user:pass@example.com",
		"https://example.com; script-src 'unsafe-inline'",
		"https://example.com\r\nX-Injected: 1",
		"https://example.com\x00",
		"https://example.com https://evil.com",
		"//example.com",
		"/local/path",
		"https://example.com:99999",
		"https://example.com:0",
		"https://example.com:abc",
	}
	for _, raw := range invalid {
		if got, err := ValidateFormActionOrigin(raw); err == nil {
			t.Errorf("ValidateFormActionOrigin(%q) = %q, want error", raw, got)
		}
	}
}

func TestUpdateCSPFormActionPreservesOtherDirectives(t *testing.T) {
	base := testDefaultCSP + "; frame-src https://www.youtube-nocookie.com"
	got, err := UpdateCSPFormAction(base, "https://checkout.stripe.com", "https://client.example:8443", "https://checkout.stripe.com", "'self'")
	if err != nil {
		t.Fatalf("UpdateCSPFormAction: %v", err)
	}
	want := "default-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self' https://checkout.stripe.com https://client.example:8443; frame-ancestors 'none'; frame-src https://www.youtube-nocookie.com"
	if got != want {
		t.Fatalf("UpdateCSPFormAction =\n  %q\nwant:\n  %q", got, want)
	}

	// Appends form-action when policy has none.
	appended, err := UpdateCSPFormAction("default-src 'self'; frame-ancestors 'none'", "https://idp.example.com")
	if err != nil {
		t.Fatalf("UpdateCSPFormAction append: %v", err)
	}
	if wantAppend := "default-src 'self'; frame-ancestors 'none'; form-action 'self' https://idp.example.com"; appended != wantAppend {
		t.Fatalf("append = %q, want %q", appended, wantAppend)
	}

	// Empty policy creates minimal form-action directive.
	empty, err := UpdateCSPFormAction("", "https://idp.example.com")
	if err != nil {
		t.Fatalf("UpdateCSPFormAction empty: %v", err)
	}
	if empty != "form-action 'self' https://idp.example.com" {
		t.Fatalf("empty = %q", empty)
	}

	// Empty origins fail closed.
	if _, err := UpdateCSPFormAction(base); err == nil {
		t.Fatal("expected error for empty origins")
	}
	// Injection attempt fails closed.
	if _, err := UpdateCSPFormAction(base, "https://ok.example.com", "https://evil.example.com; script-src 'unsafe-inline'"); err == nil {
		t.Fatal("expected error for injection attempt")
	}
}

func TestSetFormActionAndAllowFormRedirect(t *testing.T) {
	t.Run("AllowFormRedirect extracts origin without leaking query or path", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Security-Policy", testDefaultCSP)

		target := "https://Client.Example.com:8443/oauth/callback?code=secret-auth-code&state=xyz"
		if err := AllowFormRedirect(rec, target); err != nil {
			t.Fatalf("AllowFormRedirect: %v", err)
		}
		got := rec.Header().Get("Content-Security-Policy")
		want := "default-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self' https://client.example.com:8443; frame-ancestors 'none'"
		if got != want {
			t.Fatalf("CSP = %q, want %q", got, want)
		}
		if strings.Contains(got, "secret-auth-code") || strings.Contains(got, "/oauth/callback") {
			t.Fatalf("CSP leaked path or query params: %q", got)
		}
	})

	t.Run("AllowFormRedirect keeps local paths strictly self", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Security-Policy", testDefaultCSP)

		if err := AllowFormRedirect(rec, "/dashboard?tab=billing"); err != nil {
			t.Fatalf("AllowFormRedirect local: %v", err)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != testDefaultCSP {
			t.Fatalf("local path modified CSP: %q", got)
		}
	})

	t.Run("AllowFormRedirect fails closed on unsafe targets", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"//evil.example.com/callback",
			"/\\evil.example.com",
			"javascript:alert(1)",
			"data:text/html,hi",
			"https://user:pass@evil.example.com/cb",
			"https://evil.example.com/cb; script-src 'unsafe-inline'",
			"https://evil.example.com/cb\r\nSet-Cookie: a=b",
		} {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Security-Policy", testDefaultCSP)
			if err := AllowFormRedirect(rec, bad); err == nil {
				t.Errorf("AllowFormRedirect(%q) succeeded, want error", bad)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != testDefaultCSP {
				t.Errorf("AllowFormRedirect(%q) mutated CSP on error: %q", bad, got)
			}
		}
	})

	t.Run("nil ResponseWriter returns error", func(t *testing.T) {
		if err := SetFormAction(nil, "https://checkout.stripe.com"); err == nil {
			t.Fatal("expected error for nil ResponseWriter")
		}
		if err := AllowFormRedirect(nil, "https://checkout.stripe.com/pay"); err == nil {
			t.Fatal("expected error for nil ResponseWriter")
		}
	})
}

func TestAllowCrossOriginFormActionAndWithFormActionMiddleware(t *testing.T) {
	baseHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://checkout.stripe.com/c/pay/cs_123", http.StatusSeeOther)
	})

	t.Run("valid origins update only form-action", func(t *testing.T) {
		mw := AllowCrossOriginFormAction("https://checkout.stripe.com")
		h := mw(baseHandler)
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Security-Policy", testDefaultCSP)
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/checkout", nil))

		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303", rec.Code)
		}
		want := "default-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self' https://checkout.stripe.com; frame-ancestors 'none'"
		if got := rec.Header().Get("Content-Security-Policy"); got != want {
			t.Fatalf("CSP = %q, want %q", got, want)
		}
	})

	t.Run("WithFormAction and WithFormActionFunc work identically", func(t *testing.T) {
		for name, h := range map[string]http.Handler{
			"WithFormAction":     WithFormAction(baseHandler, "https://checkout.stripe.com"),
			"WithFormActionFunc": WithFormActionFunc(baseHandler, "https://checkout.stripe.com"),
		} {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Security-Policy", testDefaultCSP)
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/checkout", nil))
			if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "form-action 'self' https://checkout.stripe.com;") {
				t.Errorf("%s did not update form-action: %q", name, rec.Header().Get("Content-Security-Policy"))
			}
		}
	})

	t.Run("invalid origin fails closed and leaves strict CSP intact", func(t *testing.T) {
		h := WithFormAction(baseHandler, "https://checkout.stripe.com", "javascript:alert(1)")
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Security-Policy", testDefaultCSP)
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/checkout", nil))
		if got := rec.Header().Get("Content-Security-Policy"); got != testDefaultCSP {
			t.Fatalf("invalid origin mutated CSP: %q", got)
		}
	})
}
