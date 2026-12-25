package accounts_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/oidctest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type browserClient struct {
	t      *testing.T
	base   string
	client *http.Client
}

func (c *browserClient) do(method, target string, values url.Values) (int, string, http.Header) {
	c.t.Helper()
	if strings.HasPrefix(target, "/") {
		target = c.base + target
	}
	var body io.Reader
	if values != nil {
		body = strings.NewReader(values.Encode())
	}
	r, _ := http.NewRequest(method, target, body)
	if values != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.client.Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data), res.Header
}

// startOIDC posts to the provider start route, validates the same-origin
// 303 redirect to the /go handoff page, fetches the 200 HTML handoff page,
// verifies its security headers, and returns the authorization URL extracted
// from the meta-refresh tag along with the handoff path and response headers.
func (c *browserClient) startOIDC(page, action string, fields url.Values) (string, string, http.Header) {
	c.t.Helper()
	fields.Set("csrf_token", csrfToken(c.t, page))
	status, _, header := c.do("POST", action, fields)
	if status != http.StatusSeeOther {
		c.t.Fatalf("start %s: status=%d, want 303", action, status)
	}
	handoffPath := header.Get("Location")
	if handoffPath != action+"/go" {
		c.t.Fatalf("start %s redirect = %q, want %q", action, handoffPath, action+"/go")
	}
	status, body, handoffHeader := c.do("GET", handoffPath, nil)
	if status != http.StatusOK {
		c.t.Fatalf("handoff %s: status=%d, want 200", handoffPath, status)
	}
	if got := handoffHeader.Get("Cache-Control"); got != "no-store" {
		c.t.Fatalf("handoff Cache-Control = %q, want %q", got, "no-store")
	}
	if got := handoffHeader.Get("Referrer-Policy"); got != "no-referrer" {
		c.t.Fatalf("handoff Referrer-Policy = %q, want %q", got, "no-referrer")
	}
	if got := handoffHeader.Get("Content-Security-Policy"); got != "default-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'" {
		c.t.Fatalf("handoff Content-Security-Policy = %q", got)
	}
	target := metaRefreshURL(c.t, body)
	if !strings.Contains(body, `href="`+html.EscapeString(target)+`"`) {
		c.t.Fatalf("handoff fallback link missing escaped target in %s", body)
	}
	return target, handoffPath, handoffHeader
}

// signIn presses the provider button on page, follows the same-origin handoff
// page to the provider, and follows the provider's redirect back to the
// callback, returning the callback response.
func (c *browserClient) signIn(page, action string, fields url.Values) (int, string, http.Header) {
	c.t.Helper()
	authorizeURL, _, _ := c.startOIDC(page, action, fields)
	status, _, header := c.do("GET", authorizeURL, nil) // provider
	if status != http.StatusFound {
		c.t.Fatal("authorize", status)
	}
	return c.do("GET", header.Get("Location"), nil) // callback
}

func metaRefreshURL(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`<meta http-equiv="refresh" content="0;url=([^"]+)">`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("no meta-refresh URL in %s", body)
	}
	return html.UnescapeString(m[1])
}

func csrfToken(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatal("no CSRF token in", body)
	}
	return m[1]
}

func newHost(t *testing.T, options accounts.Options, idp *oidctest.Provider) (*accounts.Service, *browserClient) {
	t.Helper()
	return newHostWithProviders(t, options, []accounts.OIDCProvider{idp.Provider("acme")})
}

func newHostWithProviders(t *testing.T, options accounts.Options, providers []accounts.OIDCProvider) (*accounts.Service, *browserClient) {
	t.Helper()
	fixture := postgres.New(t)
	options.DB, options.Cost = fixture.DB, 10
	service, err := accounts.New(options)
	if err != nil {
		t.Fatal(err)
	}
	browser, err := service.Browser(security.NewSessions(memstore.New(), false))
	if err != nil {
		t.Fatal(err)
	}
	var server *httptest.Server
	handler := http.NewServeMux()
	server = httptest.NewServer(handler)
	t.Cleanup(server.Close)
	auth, err := browser.HTMLApp(accounts.Pages{PublicURL: server.URL, Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	notes := cicadel.App{Name: "notes", Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")}, Routes: []urls.Route{
		urls.Path("GET", "/notes", "notes:list", func(w http.ResponseWriter, r *http.Request) {
			u, _ := accounts.UserFromContext(r.Context())
			_, _ = io.WriteString(w, "notes for "+u.Username)
		}),
	}}
	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(s, []cicadel.App{auth, notes})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: host, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err = host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	handler.Handle("/", host)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return service, &browserClient{t: t, base: server.URL, client: client}
}

// TestOIDCSignInOverHTTP runs the browser flow end to end against a local
// OpenID Connect provider and real PostgreSQL: button, PKCE authorization,
// code exchange, ID-token verification, signup, next, and rejection of
// replayed, forged and cancelled callbacks.
func TestOIDCSignInOverHTTP(t *testing.T) {
	idp := oidctest.New(t)
	_, c := newHost(t, accounts.Options{SocialSignup: true}, idp)

	status, page, header := c.do("GET", "/accounts/login?next=%2Fnotes", nil)
	if status != 200 || !strings.Contains(page, `action="/accounts/oidc/acme"`) || !strings.Contains(page, ">Continue with acme</button>") {
		t.Fatal("no provider button", status, page)
	}
	if csp := header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") || strings.Contains(csp, idp.Issuer()) {
		t.Fatal("form-action should stay strictly 'self':", csp)
	}

	// Starting requires the CSRF token.
	if status, _, _ := c.do("POST", "/accounts/oidc/acme", url.Values{"next": {"/notes"}}); status != http.StatusForbidden {
		t.Fatal("start without CSRF", status)
	}
	authorizeURL, handoffPath, _ := c.startOIDC(page, "/accounts/oidc/acme", url.Values{"next": {"/notes"}})
	authorize, _ := url.Parse(authorizeURL)
	q := authorize.Query()
	if !strings.HasPrefix(authorizeURL, idp.Issuer()+"/authorize?") ||
		q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" ||
		q.Get("redirect_uri") != c.base+"/accounts/oidc/acme/callback" || q.Get("scope") != "openid email profile" {
		t.Fatal("authorization request", authorizeURL)
	}
	// The handoff URL is single-use: re-requesting /go fails with 400.
	if replayStatus, replayBody, replayHeader := c.do("GET", handoffPath, nil); replayStatus != http.StatusBadRequest || !strings.Contains(replayBody, "Unable to sign in. Start again from this page.") || replayHeader.Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("replayed handoff = (%d, %q, Referrer-Policy=%q)", replayStatus, replayBody, replayHeader.Get("Referrer-Policy"))
	}

	// The user declines at the provider. The callback renders the HTML login
	// form, so it must send Referrer-Policy: same-origin for subsequent form POSTs.
	idp.Deny()
	_, _, header = c.do("GET", authorizeURL, nil)
	status, page, header = c.do("GET", header.Get("Location"), nil)
	if status != http.StatusForbidden || !strings.Contains(page, "Sign-in was cancelled.") {
		t.Fatal("cancelled", status, page)
	}
	if got := header.Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("cancelled callback login page Referrer-Policy = %q, want %q", got, "same-origin")
	}

	// Signing in creates the account and returns to next. The 303 redirect
	// keeps Referrer-Policy: no-referrer so callback query params do not leak.
	idp.SignInAs(oidctest.User{Subject: "42", Email: "ada@example.com", EmailVerified: true, Name: "Ada"})
	_, page, _ = c.do("GET", "/accounts/login", nil)
	status, _, header = c.signIn(page, "/accounts/oidc/acme", url.Values{"next": {"/notes"}})
	if status != http.StatusSeeOther || header.Get("Location") != "/notes" {
		t.Fatal("callback", status, header.Get("Location"))
	}
	if got := header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("callback redirect Referrer-Policy = %q, want %q", got, "no-referrer")
	}
	if status, body, _ := c.do("GET", "/notes", nil); status != 200 || body != "notes for ada@example.com" {
		t.Fatal("signed in", status, body)
	}
	// The account page shows the link and offers no password change.
	_, page, _ = c.do("GET", "/accounts", nil)
	if !strings.Contains(page, "Signs in with acme · ada@example.com") || strings.Contains(page, "Change password") || !strings.Contains(page, "Disconnect acme") {
		t.Fatal("account page", page)
	}
	// The only sign-in method cannot be disconnected.
	if status, _, _ := c.do("POST", "/accounts/oidc/acme/unlink", url.Values{"csrf_token": {csrfToken(t, page)}, "subject": {"42"}}); status != http.StatusConflict {
		t.Fatal("unlinked the last credential", status)
	}

	// Sign out, then try the hostile callbacks.
	_, _, _ = c.do("POST", "/accounts/logout", url.Values{"csrf_token": {csrfToken(t, page)}})
	_, page, _ = c.do("GET", "/accounts/login", nil)
	authorizeURL, _, _ = c.startOIDC(page, "/accounts/oidc/acme", url.Values{})
	_, _, header = c.do("GET", authorizeURL, nil)
	callback := header.Get("Location")
	forged, _ := url.Parse(callback)
	fq := forged.Query()
	fq.Set("state", "forged")
	forged.RawQuery = fq.Encode()
	if status, page, _ := c.do("GET", forged.String(), nil); status != http.StatusBadRequest || !strings.Contains(page, "Unable to sign in") {
		t.Fatal("state mismatch accepted", status)
	}
	// The flow was consumed by the failed attempt: the genuine callback is
	// now a replay.
	if status, _, _ := c.do("GET", callback, nil); status != http.StatusBadRequest {
		t.Fatal("replayed callback accepted", status)
	}
	if status, _, _ := c.do("GET", "/notes", nil); status != http.StatusSeeOther {
		t.Fatal("hostile callbacks signed in", status)
	}

	// A token for another audience or with the wrong nonce is rejected.
	for name, tamper := range map[string]func(map[string]any){
		"audience": func(c map[string]any) { c["aud"] = "someone-else" },
		"nonce":    func(c map[string]any) { c["nonce"] = "replayed" },
		"issuer":   func(c map[string]any) { c["iss"] = "https://evil.test" },
	} {
		idp.Tamper(tamper)
		_, page, _ = c.do("GET", "/accounts/login", nil)
		if status, _, _ := c.signIn(page, "/accounts/oidc/acme", url.Values{}); status != http.StatusBadRequest {
			t.Fatal(name, "accepted", status)
		}
	}
	idp.Tamper(nil)
	_, page, _ = c.do("GET", "/accounts/login", nil)
	if status, _, _ := c.signIn(page, "/accounts/oidc/acme", url.Values{"next": {"//evil.test"}}); status != http.StatusSeeOther {
		t.Fatal("valid sign-in after tampering", status)
	}
	if status, _, _ := c.do("GET", "/notes", nil); status != 200 {
		t.Fatal("not signed in", status)
	}
	if unknown, _, _ := c.do("GET", "/accounts/oidc/nope/go", nil); unknown != http.StatusNotFound {
		t.Fatal("unknown provider handoff", unknown)
	}
	if unknown, _, _ := c.do("GET", "/accounts/oidc/nope/callback", nil); unknown != http.StatusNotFound {
		t.Fatal("unknown provider", unknown)
	}
}

// TestOIDCSplitOriginColdStart proves that an IdP whose authorization_endpoint
// lives on a different origin from its issuer (like AWS Cognito) completes
// cold-start sign-in under strict form-action 'self' via the same-origin /go
// handoff page.
func TestOIDCSplitOriginColdStart(t *testing.T) {
	idp := oidctest.New(t)
	var issuerSrv *httptest.Server
	issuerSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                issuerSrv.URL,
			"authorization_endpoint":                idp.Issuer() + "/authorize",
			"token_endpoint":                        idp.Issuer() + "/token",
			"jwks_uri":                              idp.Issuer() + "/keys",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		})
	}))
	t.Cleanup(issuerSrv.Close)
	if issuerSrv.URL == idp.Issuer() {
		t.Fatal("expected distinct origins for issuer and authorization endpoint")
	}
	idp.Tamper(func(claims map[string]any) {
		claims["iss"] = issuerSrv.URL
	})
	idp.SignInAs(oidctest.User{Subject: "split-1", Email: "cognito@example.com", EmailVerified: true, Name: "Split Origin"})

	provider := accounts.OIDCProvider{
		Name:         "cognito",
		Label:        "Continue with Cognito",
		Issuer:       issuerSrv.URL,
		ClientID:     idp.ClientID,
		ClientSecret: idp.ClientSecret,
		HTTPClient:   issuerSrv.Client(),
	}
	_, c := newHostWithProviders(t, accounts.Options{SocialSignup: true}, []accounts.OIDCProvider{provider})

	// Cold start: discovery has not happened yet, and login CSP stays form-action 'self'.
	status, page, header := c.do("GET", "/accounts/login?next=%2Fnotes", nil)
	if status != http.StatusOK {
		t.Fatalf("login status = %d", status)
	}
	if csp := header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") || strings.Contains(csp, issuerSrv.URL) || strings.Contains(csp, idp.Issuer()) {
		t.Fatalf("unexpected login CSP: %q", csp)
	}

	// POST redirects 303 to same-origin /go; GET /go returns 200 HTML meta-refresh to the split authorization origin.
	authorizeURL, handoffPath, _ := c.startOIDC(page, "/accounts/oidc/cognito", url.Values{"next": {"/notes"}})
	if !strings.HasPrefix(authorizeURL, idp.Issuer()+"/authorize?") {
		t.Fatalf("split-origin authorize URL = %q, want prefix %q", authorizeURL, idp.Issuer()+"/authorize?")
	}
	// Single-use handoff cannot be replayed.
	if replayStatus, _, _ := c.do("GET", handoffPath, nil); replayStatus != http.StatusBadRequest {
		t.Fatalf("replayed handoff status = %d, want 400", replayStatus)
	}
	status, _, header = c.do("GET", authorizeURL, nil)
	if status != http.StatusFound {
		t.Fatalf("provider authorize status = %d", status)
	}
	status, _, header = c.do("GET", header.Get("Location"), nil)
	if status != http.StatusSeeOther || header.Get("Location") != "/notes" {
		t.Fatalf("callback = (%d, %q), want (303, /notes)", status, header.Get("Location"))
	}
	if status, body, _ := c.do("GET", "/notes", nil); status != http.StatusOK || body != "notes for cognito@example.com" {
		t.Fatalf("signed in state = (%d, %q)", status, body)
	}
}

// TestOIDCConnectFromAccountPage covers the invitation-only default: an
// unlinked identity cannot sign in or create an account, and a signed-in
// user connects it from the account page.
func TestOIDCConnectFromAccountPage(t *testing.T) {
	idp := oidctest.New(t)
	service, c := newHost(t, accounts.Options{}, idp)
	if _, err := service.Create(t.Context(), "grace@example.com", "initial-password"); err != nil {
		t.Fatal(err)
	}
	idp.SignInAs(oidctest.User{Subject: "7", Email: "grace@example.com", EmailVerified: true})
	_, page, _ := c.do("GET", "/accounts/login", nil)
	status, page, _ := c.signIn(page, "/accounts/oidc/acme", url.Values{})
	if status != http.StatusForbidden || !strings.Contains(page, "No account is connected to this acme account") {
		t.Fatal("unlinked identity", status, page)
	}

	status, _, _ = c.do("POST", "/accounts/login", url.Values{"csrf_token": {csrfToken(t, page)}, "username": {"grace@example.com"}, "password": {"initial-password"}})
	if status != http.StatusSeeOther {
		t.Fatal("password sign-in", status)
	}
	_, page, _ = c.do("GET", "/accounts", nil)
	if !strings.Contains(page, "Connect acme") || !strings.Contains(page, "Change password") {
		t.Fatal("account page", page)
	}
	status, _, header := c.signIn(page, "/accounts/oidc/acme", url.Values{"intent": {"link"}})
	if status != http.StatusSeeOther || header.Get("Location") != "/accounts" {
		t.Fatal("connect", status, header.Get("Location"))
	}
	_, page, _ = c.do("GET", "/accounts", nil)
	if !strings.Contains(page, "Signs in with acme · grace@example.com") {
		t.Fatal("not connected", page)
	}

	// Now the identity signs in on its own.
	_, _, _ = c.do("POST", "/accounts/logout", url.Values{"csrf_token": {csrfToken(t, page)}})
	_, page, _ = c.do("GET", "/accounts/login", nil)
	if status, _, _ := c.signIn(page, "/accounts/oidc/acme", url.Values{}); status != http.StatusSeeOther {
		t.Fatal("linked sign-in", status)
	}
	_, page, _ = c.do("GET", "/accounts", nil)
	if !strings.Contains(page, "grace@example.com") {
		t.Fatal(page)
	}
	// With a password, the identity can be disconnected.
	if status, _, _ := c.do("POST", "/accounts/oidc/acme/unlink", url.Values{"csrf_token": {csrfToken(t, page)}, "subject": {"7"}}); status != http.StatusSeeOther {
		t.Fatal("disconnect", status)
	}
	if ids, err := service.Identities(t.Context(), 1); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
}

func TestHTMLAppValidatesProviders(t *testing.T) {
	fixture := postgres.New(t)
	service, err := accounts.New(accounts.Options{DB: fixture.DB, GoogleClientID: "id", GoogleClientSecret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	browser, _ := service.Browser(security.NewSessions(memstore.New(), false))
	for name, pages := range map[string]accounts.Pages{
		"missing public URL": {},
		"plain http":         {PublicURL: "http://example.com"},
		"path":               {PublicURL: "https://example.com/app"},
		"duplicate":          {PublicURL: "https://example.com", Providers: []accounts.OIDCProvider{accounts.Google("a", "b")}},
		"bad name":           {PublicURL: "https://example.com", Providers: []accounts.OIDCProvider{{Name: "Bad Name", Issuer: "https://idp.example", ClientID: "a", ClientSecret: "b"}}},
		"http issuer":        {PublicURL: "https://example.com", Providers: []accounts.OIDCProvider{{Name: "idp", Issuer: "http://idp.example", ClientID: "a", ClientSecret: "b"}}},
	} {
		if _, err := browser.HTMLApp(pages); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	app, err := browser.HTMLApp(accounts.Pages{PublicURL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var hasHandoff, hasCallback bool
	for _, r := range app.Routes {
		hasHandoff = hasHandoff || r.Name == "accounts:oidc-handoff"
		hasCallback = hasCallback || r.Name == "accounts:oidc-callback"
	}
	if !hasHandoff || !hasCallback {
		t.Fatalf("Google settings missing provider routes: handoff=%v callback=%v", hasHandoff, hasCallback)
	}

	// SameSite=Strict session cookies are rejected when OIDC providers are configured,
	// because browsers withhold Strict cookies on cross-site OIDC callbacks.
	strictSessions := security.NewSessionsWithOptions(memstore.New(), security.SessionOptions{
		SameSite: http.SameSiteStrictMode,
	})
	strictBrowser, err := service.Browser(strictSessions)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := strictBrowser.HTMLApp(accounts.Pages{PublicURL: "https://example.com"}); err == nil || !strings.Contains(err.Error(), "SameSite") {
		t.Fatalf("SameSite=Strict with OIDC provider error = %v, want SameSite error", err)
	}
	// SameSite=Lax is accepted with OIDC providers.
	laxSessions := security.NewSessionsWithOptions(memstore.New(), security.SessionOptions{
		SameSite: http.SameSiteLaxMode,
	})
	laxBrowser, err := service.Browser(laxSessions)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := laxBrowser.HTMLApp(accounts.Pages{PublicURL: "https://example.com"}); err != nil {
		t.Fatalf("SameSite=Lax with OIDC provider failed: %v", err)
	}
	// SameSite=Strict remains allowed when no OIDC providers are configured.
	noOIDCService, err := accounts.New(accounts.Options{DB: fixture.DB})
	if err != nil {
		t.Fatal(err)
	}
	noOIDCStrictBrowser, err := noOIDCService.Browser(strictSessions)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noOIDCStrictBrowser.HTMLApp(accounts.Pages{}); err != nil {
		t.Fatalf("SameSite=Strict without OIDC providers failed: %v", err)
	}
}

func newOIDCHostWithoutDB(t *testing.T, providers []accounts.OIDCProvider) *browserClient {
	t.Helper()
	service := &accounts.Service{}
	browser, err := service.Browser(security.NewSessions(memstore.New(), false))
	if err != nil {
		t.Fatal(err)
	}
	handler := http.NewServeMux()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	auth, err := browser.HTMLApp(accounts.Pages{PublicURL: server.URL, Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(s, []cicadel.App{auth})
	if err != nil {
		t.Fatal(err)
	}
	if err = host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	handler.Handle("/", host)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &browserClient{t: t, base: server.URL, client: client}
}

func TestOIDCDefaultHTTPClientUsesTLS13(t *testing.T) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want *http.Transport", http.DefaultTransport)
	}
	var origMin uint16
	if base.TLSClientConfig != nil {
		origMin = base.TLSClientConfig.MinVersion
	}

	var (
		mu       sync.Mutex
		versions []uint16
	)
	tls12Srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	tls12Srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
		GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
			mu.Lock()
			versions = append([]uint16(nil), chi.SupportedVersions...)
			mu.Unlock()
			return nil, nil
		},
	}
	tls12Srv.StartTLS()
	defer tls12Srv.Close()

	c := newOIDCHostWithoutDB(t, []accounts.OIDCProvider{{
		Name:         "tls12",
		Label:        "Continue with tls12",
		Issuer:       tls12Srv.URL,
		ClientID:     "client-id",
		ClientSecret: "client-secret",
	}})

	_, page, _ := c.do("GET", "/accounts/login", nil)
	status, _, _ := c.do("POST", "/accounts/oidc/tls12", url.Values{"csrf_token": {csrfToken(t, page)}})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("TLS 1.2-only OIDC issuer status = %d, want 503", status)
	}

	mu.Lock()
	gotVersions := append([]uint16(nil), versions...)
	mu.Unlock()
	if !slices.Contains(gotVersions, tls.VersionTLS13) || slices.Contains(gotVersions, tls.VersionTLS12) {
		t.Fatalf("default OIDC HTTP client offered TLS versions %#x, want TLS 1.3 only", gotVersions)
	}
	if base.TLSClientConfig != nil && base.TLSClientConfig.MinVersion != origMin {
		t.Fatalf("http.DefaultTransport.TLSClientConfig.MinVersion mutated to %#x", base.TLSClientConfig.MinVersion)
	}
}

func TestOIDCSupportedSigningAlgs(t *testing.T) {
	t.Run("verifier", func(t *testing.T) {
		idp := oidctest.New(t)
		// Subject > 255 bytes fails Identity.validate() in LoginIdentity before
		// any database access, so the callback returns 503 when ID-token
		// verification succeeds vs 400 when verifier.Verify rejects the alg.
		idp.SignInAs(oidctest.User{Subject: strings.Repeat("s", 256), Email: "linus@example.com", EmailVerified: true, Name: "Linus"})

		rs256Provider := idp.Provider("pinned-rs256")
		rs256Provider.SupportedSigningAlgs = []string{"RS256"}
		es256Provider := idp.Provider("pinned-es256")
		es256Provider.SupportedSigningAlgs = []string{"ES256"}

		c := newOIDCHostWithoutDB(t, []accounts.OIDCProvider{rs256Provider, es256Provider})

		// Pinning ES256 rejects oidctest's RS256-signed ID token at verification.
		_, page, _ := c.do("GET", "/accounts/login", nil)
		status, body, _ := c.signIn(page, "/accounts/oidc/pinned-es256", url.Values{})
		if status != http.StatusBadRequest || !strings.Contains(body, "Unable to sign in. Start again from this page.") {
			t.Fatalf("ES256-pinned provider accepted RS256 token: status=%d body=%q", status, body)
		}

		// Pinning RS256 passes ID-token verification and proceeds to LoginIdentity.
		_, page, _ = c.do("GET", "/accounts/login", nil)
		status, body, _ = c.signIn(page, "/accounts/oidc/pinned-rs256", url.Values{})
		if status != http.StatusServiceUnavailable || !strings.Contains(body, "Unable to sign in. Try again later.") {
			t.Fatalf("RS256-pinned provider failed ID-token verification: status=%d body=%q", status, body)
		}
	})

	t.Run("end-to-end", func(t *testing.T) {
		if os.Getenv("CICADEL_TEST_DATABASE_URL") == "" {
			t.Skip("integration prerequisite missing: set CICADEL_TEST_DATABASE_URL")
		}
		idp := oidctest.New(t)
		idp.SignInAs(oidctest.User{Subject: "99", Email: "linus@example.com", EmailVerified: true, Name: "Linus"})

		rs256Provider := idp.Provider("pinned-rs256")
		rs256Provider.SupportedSigningAlgs = []string{"RS256"}
		es256Provider := idp.Provider("pinned-es256")
		es256Provider.SupportedSigningAlgs = []string{"ES256"}

		_, c := newHostWithProviders(t, accounts.Options{SocialSignup: true}, []accounts.OIDCProvider{rs256Provider, es256Provider})

		// Pinning ES256 rejects oidctest's RS256-signed ID token.
		_, page, _ := c.do("GET", "/accounts/login", nil)
		status, body, _ := c.signIn(page, "/accounts/oidc/pinned-es256", url.Values{"next": {"/notes"}})
		if status != http.StatusBadRequest || !strings.Contains(body, "Unable to sign in") {
			t.Fatalf("ES256-pinned provider accepted RS256 token: status=%d body=%q", status, body)
		}
		if status, _, _ := c.do("GET", "/notes", nil); status != http.StatusSeeOther {
			t.Fatalf("rejected ES256 sign-in created a session: status=%d", status)
		}

		// Pinning RS256 accepts oidctest's RS256-signed ID token.
		_, page, _ = c.do("GET", "/accounts/login", nil)
		status, _, header := c.signIn(page, "/accounts/oidc/pinned-rs256", url.Values{"next": {"/notes"}})
		if status != http.StatusSeeOther || header.Get("Location") != "/notes" {
			t.Fatalf("RS256-pinned provider failed: status=%d location=%q", status, header.Get("Location"))
		}
		if status, body, _ := c.do("GET", "/notes", nil); status != http.StatusOK || body != "notes for linus@example.com" {
			t.Fatalf("signed in state = (%d, %q)", status, body)
		}
	})
}

func TestOIDCLoginDuringDiscovery(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, "offline", http.StatusServiceUnavailable)
	}))
	defer issuer.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c := newOIDCHostWithoutDB(t, []accounts.OIDCProvider{{Name: "slow", Issuer: issuer.URL, ClientID: "client", ClientSecret: "secret"}})
	_, page, _ := c.do("GET", "/accounts/login", nil)
	fields := url.Values{"csrf_token": {csrfToken(t, page)}}
	done := make(chan error, 1)
	go func() {
		resp, err := c.client.PostForm(c.base+"/accounts/oidc/slow", fields)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("start returned before discovery: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("discovery did not start")
	}
	// A different browser must be able to load the password form while the
	// first browser's provider is still blocked.
	client := &http.Client{Timeout: time.Second}
	start := time.Now()
	resp, err := client.Get(c.base + "/accounts/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err = io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	t.Logf("login GET during blocked discovery: %s", time.Since(start))
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self';") {
		t.Fatalf("login: %d %v", resp.StatusCode, resp.Header)
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
