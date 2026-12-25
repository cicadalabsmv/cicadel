package accounts

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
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
	"github.com/cicadalabsmv/cicadel/pkg/forms/upload"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// TestLoginRequiredRedirectsAndReturns covers DX-02 and DX-03 against real
// PostgreSQL: anonymous visitors are sent to the sign-in page with a safe
// next, signing in returns them there, and Browser.Middleware no longer caps
// application bodies at 8 KiB while the account forms keep their own bound.
func TestLoginRequiredRedirectsAndReturns(t *testing.T) {
	fixture := postgres.New(t)
	service, err := New(Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	browser, err := service.Browser(security.NewSessions(memstore.New(), false))
	if err != nil {
		t.Fatal(err)
	}
	auth, err := browser.HTMLApp(Pages{})
	if err != nil {
		t.Fatal(err)
	}
	var received int
	note := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			received = len(r.PostForm.Get("body"))
		}
		u, _ := UserFromContext(r.Context())
		_, _ = io.WriteString(w, "note for "+u.Username)
	}
	var attached int64
	attach := upload.Middleware(func(*http.Request) (upload.Config, error) {
		return upload.Config{MaxBytes: 4 << 20, Fields: []upload.Field{{Name: "file", MaxBytes: 3 << 20}}}, nil
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batch, _ := upload.FromRequest(r)
		_ = batch.ValidateContent("file", func(r io.Reader, _ upload.Stored) error {
			attached, _ = io.Copy(io.Discard, r)
			return nil
		})
		w.WriteHeader(http.StatusNoContent)
	}))
	notes := cicadel.App{Name: "notes", Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")}, Routes: []urls.Route{
		urls.Path("GET", "/notes/{id}", "notes:detail", note),
		urls.Path("POST", "/notes/{id}", "notes:update", note),
		{Method: "POST", Path: "/notes/{id}/attachments", Name: "notes:attach", Handler: attach},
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
	if _, err = service.Create(t.Context(), "alice@example.com", "initial-password"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(host)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	do := func(method, path string, values url.Values, header map[string]string) (int, string, http.Header) {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		r, _ := http.NewRequest(method, server.URL+path, body)
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for k, v := range header {
			r.Header.Set(k, v)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data), res.Header
	}
	csrf := func(body string) string {
		t.Helper()
		m := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatal(body)
		}
		return m[1]
	}

	status, _, header := do("GET", "/notes/42?tab=history", nil, nil)
	if status != http.StatusSeeOther || header.Get("Location") != "/accounts/login?next=%2Fnotes%2F42%3Ftab%3Dhistory" {
		t.Fatal("anonymous GET", status, header.Get("Location"))
	}
	status, body, _ := do("GET", "/accounts/login?next=%2Fnotes%2F42%3Ftab%3Dhistory", nil, nil)
	if status != 200 || !strings.Contains(body, `name="next" value="/notes/42?tab=history"`) {
		t.Fatal("next not carried by the sign-in form", status, body)
	}
	token := csrf(body)

	// Unsafe anonymous requests never get a next that would repeat them.
	status, _, header = do("POST", "/notes/42", url.Values{"csrf_token": {token}}, nil)
	if status != http.StatusSeeOther || header.Get("Location") != "/accounts/login" {
		t.Fatal("anonymous POST", status, header.Get("Location"))
	}
	// htmx navigates the whole page and returns to the page it came from.
	status, _, header = do("GET", "/notes/42", nil, map[string]string{"HX-Request": "true", "HX-Current-URL": server.URL + "/notes/7?page=2"})
	if status != 200 || header.Get("HX-Redirect") != "/accounts/login?next=%2Fnotes%2F7%3Fpage%3D2" || header.Get("Location") != "" {
		t.Fatal("htmx", status, header)
	}
	status, _, header = do("GET", "/notes/42", nil, map[string]string{"HX-Request": "true", "HX-Current-URL": "https://evil.test/phish"})
	if status != 200 || header.Get("HX-Redirect") != "/accounts/login?next=%2Fnotes%2F42" {
		t.Fatal("htmx foreign current URL", status, header)
	}

	// A wrong password keeps next in the re-rendered form.
	status, body, _ = do("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"alice@example.com"}, "password": {"wrong-password"}, "next": {"/notes/42?tab=history"}}, nil)
	if status != 422 || !strings.Contains(body, `name="next" value="/notes/42?tab=history"`) {
		t.Fatal("failed login lost next", status)
	}
	// Signing in returns to next.
	status, _, header = do("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"alice@example.com"}, "password": {"initial-password"}, "next": {"/notes/42?tab=history"}}, nil)
	if status != http.StatusSeeOther || header.Get("Location") != "/notes/42?tab=history" {
		t.Fatal("login next", status, header.Get("Location"))
	}
	status, body, _ = do("GET", "/notes/42", nil, nil)
	if status != 200 || body != "note for alice@example.com" {
		t.Fatal("signed-in GET", status, body)
	}

	// DX-03: a 64 KiB form reaches an application route under
	// Browser.Middleware; account forms stay bounded to 8 KiB.
	_, accountPage, _ := do("GET", "/accounts", nil, nil)
	token = csrf(accountPage)
	large := strings.Repeat("x", 64<<10)
	status, body, _ = do("POST", "/notes/42", url.Values{"csrf_token": {token}, "body": {large}}, nil)
	if status != 200 || received != len(large) {
		t.Fatal("large form rejected", status, received, body)
	}
	status, _, _ = do("POST", "/accounts/change-password", url.Values{"csrf_token": {token}, "old_password": {large}}, nil)
	if status != http.StatusBadRequest {
		t.Fatal("oversized account form accepted", status)
	}

	// A plain multipart form with a csrf_token field passes Browser.Middleware,
	// and the upload route still parses a file above settings.MaxBodyBytes.
	multipartPost := func(fields ...string) int {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for i := 0; i < len(fields); i += 2 {
			_ = mw.WriteField(fields[i], fields[i+1])
		}
		part, _ := mw.CreateFormFile("file", "scan.pdf")
		_, _ = part.Write(bytes.Repeat([]byte("%"), 2<<20))
		_ = mw.Close()
		res, err := client.Post(server.URL+"/notes/42/attachments", mw.FormDataContentType(), &buf)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if status = multipartPost("csrf_token", token, "title", "Scan"); status != http.StatusNoContent || attached != 2<<20 {
		t.Fatal("multipart form with token", status, attached)
	}
	attached = 0
	if status = multipartPost("title", "Scan"); status != http.StatusForbidden || attached != 0 {
		t.Fatal("multipart form without token", status)
	}

	// Hostile next values fall back to the account page.
	for _, next := range []string{"//evil.test", "/\t/evil.test", "https://evil.test", "/\\evil.test", "javascript:alert(1)"} {
		_, _, _ = do("POST", "/accounts/logout", url.Values{"csrf_token": {token}}, nil)
		_, body, _ = do("GET", "/accounts/login?next="+url.QueryEscape(next), nil, nil)
		if strings.Contains(body, `name="next"`) {
			t.Fatalf("hostile next %q rendered", next)
		}
		token = csrf(body)
		status, _, header = do("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"alice@example.com"}, "password": {"initial-password"}, "next": {next}}, nil)
		if status != http.StatusSeeOther || header.Get("Location") != "/accounts" {
			t.Fatalf("hostile next %q: %d %s", next, status, header.Get("Location"))
		}
		_, accountPage, _ = do("GET", "/accounts", nil, nil)
		token = csrf(accountPage)
	}

	// The account page itself asks for sign-in with a next.
	_, _, _ = do("POST", "/accounts/logout", url.Values{"csrf_token": {token}}, nil)
	status, _, header = do("GET", "/accounts/change-password", nil, nil)
	if status != http.StatusSeeOther || header.Get("Location") != "/accounts/login?next=%2Faccounts%2Fchange-password" {
		t.Fatal("account page next", status, header.Get("Location"))
	}
}

func TestLoginRequiredRejectsNonLocalLoginURL(t *testing.T) {
	for _, bad := range []string{"", "accounts/login", "//evil.test/login", "https://evil.test/login", "/\t/x"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("accepted %q", bad)
				}
			}()
			(&Browser{}).LoginRequired(bad)
		}()
	}
	if got := loginURLWithNext("/login?lang=dv", "/a?b=c"); got != "/login?lang=dv&next=%2Fa%3Fb%3Dc" {
		t.Fatal(got)
	}
	if got := loginURLWithNext("/login", "/"); got != "/login" {
		t.Fatal(got)
	}
}

func TestBrowserRotateKeepsIdentityAndInvalidatesOldCookie(t *testing.T) {
	fixture := postgres.New(t)
	if err := fixture.DB.Exec(schemaSQL(t)).Error; err != nil {
		t.Fatal(err)
	}
	service, err := New(Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Create(t.Context(), "alice@example.com", "initial-password"); err != nil {
		t.Fatal(err)
	}
	browser, err := service.Browser(security.NewSessions(memstore.NewWithCleanupInterval(0), false))
	if err != nil {
		t.Fatal(err)
	}
	handler := browser.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if err := browser.Login(r.Context(), "alice@example.com", "initial-password"); err != nil {
				t.Error(err)
				w.WriteHeader(500)
			}
		case "/rotate":
			if err := browser.Rotate(r.Context()); err != nil {
				t.Error(err)
				w.WriteHeader(500)
			}
		case "/who":
			if _, ok := UserFromContext(r.Context()); !ok {
				w.WriteHeader(401)
			}
		}
	}))
	server := httptest.NewServer(handler)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	get := func(path string) int {
		t.Helper()
		res, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if get("/login") != 200 {
		t.Fatal("login failed")
	}
	u, _ := url.Parse(server.URL)
	old := *jar.Cookies(u)[0]
	if get("/who") != 200 || get("/rotate") != 200 {
		t.Fatal("rotation failed")
	}
	if jar.Cookies(u)[0].Value == old.Value || get("/who") != 200 {
		t.Fatal("new cookie invalid")
	}
	req, _ := http.NewRequest("GET", server.URL+"/who", nil)
	req.AddCookie(&old)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal("old cookie retained access", res.StatusCode)
	}
}

func TestCVEAccountRedirect(t *testing.T) {
	t.Run("CVE-2021-32052", func(t *testing.T) {
		for _, next := range []string{"//evil.com", "///evil.com", "/\\evil.com", "/\t/evil.com", "/\u00a0/evil.com", "/\u009f", "/\xff"} {
			if localPath(next) || loginURLWithNext("/login", next) != "/login" {
				t.Errorf("accepted next %q", next)
			}
		}
		if !localPath("/ދިވެހި?q=one%20two") {
			t.Fatal("rejected a local Unicode path")
		}
	})
}
