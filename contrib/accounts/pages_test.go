package accounts

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountui"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func TestBrowserPagesWorkflow(t *testing.T) {
	fixture := postgres.New(t)
	var recovery string
	service, err := New(Options{DB: fixture.DB, Cost: 10, DeliverRecovery: func(_ context.Context, _ User, token string) error { recovery = token; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	app, err := browser.HTMLApp(Pages{})
	if err != nil {
		t.Fatal(err)
	}
	// Apply recorded package migrations before starting its manifest app.
	settings := apptest.Settings()
	settings.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(settings, []cicadel.App{app})
	if err != nil {
		t.Fatal(err)
	}
	manager := management.Manager{App: host, DB: fixture.DB}
	if err = manager.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err = host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	user, err := service.Create(t.Context(), "alice@example.com", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(host)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path string, values url.Values) (int, string, http.Header) {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		r, _ := http.NewRequest(method, server.URL+path, body)
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data), res.Header
	}
	csrf := func(path string) string {
		t.Helper()
		status, body, headers := request("GET", path, nil)
		if status != 200 {
			t.Fatalf("%s: %d %s", path, status, body)
		}
		if headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "same-origin" {
			t.Fatal(headers)
		}
		m := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatal(body)
		}
		return m[1]
	}
	token := csrf("/accounts/login")
	status, _, _ := request("POST", "/accounts/login", url.Values{"username": {"alice@example.com"}, "password": {"initial-password"}})
	if status != 403 {
		t.Fatalf("missing CSRF: %d", status)
	}
	status, body, _ := request("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"<script>"}, "password": {"incorrect"}})
	if status != 422 || strings.Contains(body, "<script>") {
		t.Fatalf("invalid login %d %s", status, body)
	}
	origin, _ := url.Parse(server.URL)
	before := jar.Cookies(origin)[0].Value
	status, _, header := request("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"alice@example.com"}, "password": {"initial-password"}})
	if status != 303 || header.Get("Location") != "/accounts" {
		t.Fatal(status, header)
	}
	if jar.Cookies(origin)[0].Value == before {
		t.Fatal("session not rotated")
	}
	status, _, _ = request("POST", "/accounts/logout", url.Values{"csrf_token": {token}})
	if status != 403 {
		t.Fatal("old CSRF accepted", status)
	}
	current := csrf("/accounts")
	status, _, _ = request("POST", "/accounts/logout", url.Values{"csrf_token": {current}})
	if status != 303 {
		t.Fatal(status)
	}
	status, _, _ = request("GET", "/accounts", nil)
	if status != 303 {
		t.Fatal("logout failed", status)
	}
	token = csrf("/accounts/recover")
	status, body, _ = request("POST", "/accounts/recover", url.Values{"csrf_token": {token}, "username": {"alice@example.com"}})
	if status != 200 || recovery == "" {
		t.Fatal(status, body)
	}
	_, unknown, _ := request("POST", "/accounts/recover", url.Values{"csrf_token": {token}, "username": {"unknown"}})
	if body != unknown {
		t.Fatal("recovery reveals account existence")
	}
	token = csrf("/accounts/reset?token=" + url.QueryEscape(recovery))
	// Password confirmation mismatch must preserve the hidden reset token on the 422 page.
	status, body, _ = request("POST", "/accounts/reset", url.Values{"csrf_token": {token}, "token": {recovery}, "password": {"changed-password"}, "confirm_password": {"wrong-confirmation"}})
	if status != 422 || !strings.Contains(body, "Passwords do not match.") {
		t.Fatalf("reset mismatch: %d %s", status, body)
	}
	tokenMatch := regexp.MustCompile(`name="token" value="([^"]*)"`).FindStringSubmatch(body)
	if len(tokenMatch) != 2 || html.UnescapeString(tokenMatch[1]) != recovery {
		t.Fatalf("reset mismatch wiped hidden token: got=%v want=%q\n%s", tokenMatch, recovery, body)
	}
	csrfMatch := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(body)
	if len(csrfMatch) != 2 {
		t.Fatalf("missing csrf_token in reset mismatch response: %s", body)
	}
	status, _, _ = request("POST", "/accounts/reset", url.Values{"csrf_token": {csrfMatch[1]}, "token": {html.UnescapeString(tokenMatch[1])}, "password": {"changed-password"}, "confirm_password": {"changed-password"}})
	if status != 303 {
		t.Fatal(status)
	}
	token = csrf("/accounts/reset?token=" + url.QueryEscape(recovery))
	status, _, _ = request("POST", "/accounts/reset", url.Values{"csrf_token": {token}, "token": {recovery}, "password": {"another-password"}, "confirm_password": {"another-password"}})
	if status != 422 {
		t.Fatal("reset replay", status)
	}
	token = csrf("/accounts/login")
	status, _, _ = request("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"alice@example.com"}, "password": {"changed-password"}})
	if status != 303 {
		t.Fatal(status)
	}
	if err := service.SetActive(t.Context(), user.ID, false); err != nil {
		t.Fatal(err)
	}
	status, _, _ = request("GET", "/accounts", nil)
	if status != 303 {
		t.Fatal("disabled account retained access", status)
	}
	status, body, _ = request("GET", "/accounts/login", nil)
	stylesheet, err := host.Static().URL("accounts", accountui.Stylesheet)
	if status != 200 || err != nil || !strings.Contains(body, `href="`+stylesheet+`"`) || !strings.HasPrefix(stylesheet, "/static/accounts/app.") {
		t.Fatal(status, stylesheet, err)
	}
	status, body, headers := request("GET", stylesheet, nil)
	if status != 200 || !strings.Contains(body, ".light-column") || headers.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatal(status, headers)
	}
	if status, _, _ = request("GET", "/accounts/style.css", nil); status != 404 {
		t.Fatal("legacy stylesheet route remains", status)
	}
}

func TestAccountComponentEscaping(t *testing.T) {
	data, err := (ui.Renderer{}).Render(t.Context(), accountui.Page.Call(accountui.Props{Title: "<script>", Username: `"><script>`, Stylesheet: "/static/accounts/app.css", Error: "<bad>"}, accountui.Slots{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "<script>") || !strings.Contains(string(data), "&lt;script&gt;") {
		t.Fatal(string(data))
	}
	browser, _ := (&Service{}).Browser(security.NewSessions(memstore.New(), false))
	for _, prefix := range []string{"//external", "/a?token=x", "/a/{id}", "relative", "/a\\b", "/a/../b", "/a//b"} {
		if _, err := browser.HTMLApp(Pages{Prefix: prefix}); err == nil {
			t.Fatal(prefix)
		}
	}
	if _, err := (&Service{}).Browser(nil); err == nil {
		t.Fatal("nil sessions accepted")
	}
}

func TestStyleSourceAllowsStaticOrigin(t *testing.T) {
	for stylesheet, want := range map[string]string{"/static/accounts/app.1.css": "'self'", "https://cdn.example.com/s/accounts/app.1.css": "'self' https://cdn.example.com"} {
		if got := styleSource(stylesheet); got != want {
			t.Fatal(stylesheet, got)
		}
		wantCSP := "default-src 'none'; style-src " + want + "; img-src " + want + "; font-src " + want + "; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
		if got := accountPageCSP(stylesheet); got != wantCSP {
			t.Fatalf("accountPageCSP(%q) = %q, want %q", stylesheet, got, wantCSP)
		}
	}
}

func TestBrowserAccountPagesReferrerPolicyAndOriginCSRF(t *testing.T) {
	fixture := postgres.New(t)
	service, err := New(Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	app, err := browser.HTMLApp(Pages{})
	if err != nil {
		t.Fatal(err)
	}
	settings := apptest.Settings()
	settings.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(settings, []cicadel.App{app})
	if err != nil {
		t.Fatal(err)
	}
	manager := management.Manager{App: host, DB: fixture.DB}
	if err = manager.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err = host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	if _, err := service.Create(t.Context(), "bob@example.com", "initial-password"); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(host)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	doReq := func(method, path string, values url.Values, extraHeaders map[string]string) (int, string, http.Header) {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		req, err := http.NewRequest(method, server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if values != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data), res.Header
	}
	extractCSRF := func(body string) string {
		t.Helper()
		m := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("missing csrf_token in %s", body)
		}
		return m[1]
	}

	// GET /accounts/login must serve Referrer-Policy: same-origin so browsers send
	// Origin: <same-origin> instead of Origin: null on form POSTs.
	status, body, headers := doReq("GET", "/accounts/login", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /accounts/login: status=%d", status)
	}
	if got := headers.Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("GET /accounts/login Referrer-Policy = %q, want %q", got, "same-origin")
	}
	if got := headers.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET /accounts/login Cache-Control = %q, want %q", got, "no-store")
	}
	wantCSP := "default-src 'none'; style-src 'self'; img-src 'self'; font-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	if got := headers.Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("GET /accounts/login Content-Security-Policy = %q, want %q", got, wantCSP)
	}
	token := extractCSRF(body)

	// Origin: null must still fail closed with 403 even with a valid session cookie,
	// valid CSRF token, and Sec-Fetch-Site: same-origin.
	status, _, _ = doReq("POST", "/accounts/login", url.Values{
		"csrf_token": {token},
		"username":   {"bob@example.com"},
		"password":   {"initial-password"},
	}, map[string]string{
		"Origin":         "null",
		"Sec-Fetch-Site": "same-origin",
	})
	if status != http.StatusForbidden {
		t.Fatalf("POST /accounts/login with Origin: null = %d, want 403", status)
	}

	// Browser same-origin POST with concrete Origin and Sec-Fetch-Site: same-origin succeeds.
	status, _, headers = doReq("POST", "/accounts/login", url.Values{
		"csrf_token": {token},
		"username":   {"bob@example.com"},
		"password":   {"initial-password"},
	}, map[string]string{
		"Origin":         server.URL,
		"Sec-Fetch-Site": "same-origin",
	})
	if status != http.StatusSeeOther || headers.Get("Location") != "/accounts" {
		t.Fatalf("POST /accounts/login same-origin = (%d, %q), want (303, /accounts)", status, headers.Get("Location"))
	}

	// GET /accounts/api-tokens must also serve Referrer-Policy: same-origin.
	status, body, headers = doReq("GET", "/accounts/api-tokens", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /accounts/api-tokens: status=%d", status)
	}
	if got := headers.Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("GET /accounts/api-tokens Referrer-Policy = %q, want %q", got, "same-origin")
	}
	if got := headers.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET /accounts/api-tokens Cache-Control = %q, want %q", got, "no-store")
	}
	if got := headers.Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("GET /accounts/api-tokens Content-Security-Policy = %q, want %q", got, wantCSP)
	}
	apiTokenCSRF := extractCSRF(body)

	// Origin: null on /accounts/api-tokens must fail closed with 403.
	status, _, _ = doReq("POST", "/accounts/api-tokens", url.Values{
		"csrf_token": {apiTokenCSRF},
		"name":       {"null-origin-token"},
		"scopes":     {"notes.read"},
	}, map[string]string{
		"Origin":         "null",
		"Sec-Fetch-Site": "same-origin",
	})
	if status != http.StatusForbidden {
		t.Fatalf("POST /accounts/api-tokens with Origin: null = %d, want 403", status)
	}

	// Same-origin POST on /accounts/api-tokens succeeds.
	status, body, headers = doReq("POST", "/accounts/api-tokens", url.Values{
		"csrf_token": {apiTokenCSRF},
		"name":       {"browser-token"},
		"scopes":     {"notes.read"},
	}, map[string]string{
		"Origin":         server.URL,
		"Sec-Fetch-Site": "same-origin",
	})
	if status != http.StatusOK || !strings.Contains(body, "Copy this secret now") {
		t.Fatalf("POST /accounts/api-tokens same-origin = %d %s", status, body)
	}
	if got := headers.Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("POST /accounts/api-tokens Referrer-Policy = %q, want %q", got, "same-origin")
	}
}
