package e2e

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// AssertPrivateNoStore verifies that Cache-Control includes "no-store"
// (case-insensitive) on an authenticated page or HTTP response/headers.
// target may be a *Page, *http.Response, or http.Header.
func AssertPrivateNoStore(t testing.TB, target any) {
	t.Helper()
	var hdr http.Header
	switch v := target.(type) {
	case *Page:
		if v == nil {
			t.Fatal("e2e: AssertPrivateNoStore received nil *Page")
		}
		hdr = v.ResponseHeaders()
	case *http.Response:
		if v == nil {
			t.Fatal("e2e: AssertPrivateNoStore received nil *http.Response")
		}
		hdr = v.Header
	case http.Header:
		hdr = v
	default:
		t.Fatalf("e2e: AssertPrivateNoStore expects *Page, *http.Response, or http.Header; got %T", target)
	}
	cc := hdr.Get("Cache-Control")
	if !strings.Contains(strings.ToLower(cc), "no-store") {
		t.Errorf("e2e: expected private response Cache-Control to include \"no-store\", got %q", cc)
	}
}

// AssertAnonymousRedirects sends an unauthenticated GET request to baseURL+path
// (without following redirects) and asserts that the server responds with a
// redirect whose Location starts with expectedLoginPrefix.
func AssertAnonymousRedirects(t testing.TB, baseURL, path, expectedLoginPrefix string) {
	t.Helper()
	target := strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(path, "/")
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("e2e: AssertAnonymousRedirects GET %s: %v", target, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		t.Errorf("e2e: expected anonymous GET %s to redirect (3xx), got HTTP %d", path, resp.StatusCode)
		return
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		t.Errorf("e2e: anonymous GET %s returned %d with empty Location header", path, resp.StatusCode)
		return
	}
	locPath := loc
	if u, parseErr := url.Parse(loc); parseErr == nil && u.Path != "" {
		locPath = u.Path
	}
	if !strings.HasPrefix(loc, expectedLoginPrefix) && !strings.HasPrefix(locPath, expectedLoginPrefix) {
		t.Errorf("e2e: expected anonymous GET %s redirect Location to start with %q, got %q", path, expectedLoginPrefix, loc)
	}
}

// AssertTenantIsolated navigates tenantBPage to tenantAPath and verifies that
// cross-tenant access is denied (HTTP 403/404 or redirected away) and that
// none of forbiddenSubstrings leak anywhere in the rendered DOM.
func AssertTenantIsolated(t testing.TB, tenantBPage *Page, tenantAPath string, forbiddenSubstrings ...string) {
	t.Helper()
	if tenantBPage == nil {
		t.Fatal("e2e: AssertTenantIsolated received nil *Page")
	}
	if tenantBPage.health != nil {
		tenantBPage.health.setExpectDeniedNav(true)
		defer tenantBPage.health.setExpectDeniedNav(false)
	}
	if err := tenantBPage.GotoErr(tenantAPath); err != nil {
		t.Fatalf("e2e: AssertTenantIsolated navigate %s: %v", tenantAPath, err)
	}

	status := tenantBPage.Status()
	curPath := sanitizeURLPath(tenantBPage.URL())
	wantPath := sanitizeURLPath(tenantAPath)

	denied := status == http.StatusForbidden || status == http.StatusNotFound || status == http.StatusUnauthorized || (curPath != "" && curPath != wantPath)
	if !denied {
		t.Errorf("e2e: tenant isolation violation: role %q accessed %s with HTTP %d (final path %q)", tenantBPage.Role(), tenantAPath, status, curPath)
	}

	html := tenantBPage.HTML()
	for _, secret := range forbiddenSubstrings {
		if secret == "" {
			continue
		}
		if strings.Contains(html, secret) {
			t.Errorf("e2e: tenant isolation leak: response for %s contained forbidden substring %q", tenantAPath, secret)
		}
	}
}

// AssertRoleDeniedRoute navigates rolePage to path and verifies that the server
// denies access (HTTP 401/403/404 or redirect away from path).
func AssertRoleDeniedRoute(t testing.TB, rolePage *Page, path string) {
	t.Helper()
	if rolePage == nil {
		t.Fatal("e2e: AssertRoleDeniedRoute received nil *Page")
	}
	if rolePage.health != nil {
		rolePage.health.setExpectDeniedNav(true)
		defer rolePage.health.setExpectDeniedNav(false)
	}
	if err := rolePage.GotoErr(path); err != nil {
		t.Fatalf("e2e: AssertRoleDeniedRoute navigate %s: %v", path, err)
	}

	status := rolePage.Status()
	curPath := sanitizeURLPath(rolePage.URL())
	wantPath := sanitizeURLPath(path)

	denied := status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound || (curPath != "" && curPath != wantPath)
	if !denied {
		t.Errorf("e2e: RBAC violation: role %q was allowed to access %s (HTTP %d, path %q)", rolePage.Role(), path, status, curPath)
	}
}
