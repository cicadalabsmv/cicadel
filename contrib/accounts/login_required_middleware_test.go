package accounts

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type sessionQueryCounter struct {
	gormlogger.Interface
	count int
}

func (c *sessionQueryCounter) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	sql, _ := fc()
	if strings.Contains(sql, "accounts_sessions") {
		c.count++
	}
	if c.Interface != nil {
		c.Interface.Trace(ctx, begin, fc, err)
	}
}

func TestLoginRequiredMiddlewareValidation(t *testing.T) {
	for _, bad := range []string{"", "accounts/login", "//evil.test/login", "https://evil.test/login", "/\t/x"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("accepted non-local loginURL %q", bad)
				}
			}()
			b := &Browser{sessions: security.NewSessions(memstore.NewWithCleanupInterval(0), false)}
			b.LoginRequiredMiddleware(bad)
		}()
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("accepted nil Browser")
			}
		}()
		var b *Browser
		b.LoginRequiredMiddleware("/accounts/login")
	}()
}

func TestHTMLAppAndHTTPAppLoginNotRequiredRoutes(t *testing.T) {
	db := apptest.MigratedDB(t, Descriptor())
	keyring, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	verifySigner, err := keyring.Signer("verify")
	if err != nil {
		t.Fatal(err)
	}
	noopDeliver := func(context.Context, User, string) error { return nil }
	noopNotify := func(context.Context, User) error { return nil }
	noopEmailChange := func(context.Context, User, string, string) error { return nil }
	noopOldEmail := func(context.Context, User, string) error { return nil }

	service, err := New(Options{
		DB:                    db,
		Cost:                  10,
		RegistrationEnabled:   true,
		VerificationSigner:    verifySigner,
		DeliverVerification:   noopDeliver,
		NotifyExistingAccount: noopNotify,
		DeliverEmailChange:    noopEmailChange,
		NotifyOldEmail:        noopOldEmail,
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}

	htmlApp, err := browser.HTMLApp(Pages{
		Brand:     "Test",
		PublicURL: "https://example.test",
		Providers: []OIDCProvider{{
			Name:         "idp",
			Label:        "Continue with IdP",
			Issuer:       "https://idp.example.test",
			ClientID:     "cid",
			ClientSecret: "csec",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	wantHTML := map[string]bool{
		"accounts:login":                      true,
		"accounts:login-submit":               true,
		"accounts:recover":                    true,
		"accounts:recover-submit":             true,
		"accounts:reset":                      true,
		"accounts:reset-submit":               true,
		"accounts:register":                   true,
		"accounts:register-submit":            true,
		"accounts:verify":                     true,
		"accounts:verify-submit":              true,
		"accounts:resend-verification":        true,
		"accounts:resend-verification-submit": true,
		"accounts:confirm-email":              true,
		"accounts:confirm-email-submit":       true,
		"accounts:oidc-start":                 true,
		"accounts:oidc-handoff":               true,
		"accounts:oidc-callback":              true,

		"accounts:account":                false,
		"accounts:change-password":        false,
		"accounts:change-password-submit": false,
		"accounts:logout-submit":          false,
		"accounts:revoke-submit":          false,
		"accounts:revoke-session-submit":  false,
		"accounts:change-email":           false,
		"accounts:change-email-submit":    false,
		"accounts:api-tokens-page":        false,
		"accounts:api-tokens-create":      false,
		"accounts:api-tokens-revoke":      false,
		"accounts:impersonate-stop":       false,
		"accounts:oidc-unlink":            false,
	}
	if len(htmlApp.Routes) != len(wantHTML) {
		t.Fatalf("HTMLApp route count = %d, want %d", len(htmlApp.Routes), len(wantHTML))
	}
	for _, r := range htmlApp.Routes {
		want, ok := wantHTML[r.Name]
		if !ok {
			t.Fatalf("unexpected HTMLApp route %q (%s %s)", r.Name, r.Method, r.Path)
		}
		if r.LoginNotRequired != want {
			t.Errorf("HTMLApp route %q (%s %s) LoginNotRequired = %v, want %v", r.Name, r.Method, r.Path, r.LoginNotRequired, want)
		}
	}

	httpApp := service.HTTPApp("/api/accounts")
	wantJSON := map[string]bool{
		"accounts:login":               true,
		"accounts:request-recovery":    true,
		"accounts:reset-password":      true,
		"accounts:register":            true,
		"accounts:verify":              true,
		"accounts:resend-verification": true,
		"accounts:confirm-email":       true,

		"accounts:logout":           false,
		"accounts:change-password":  false,
		"accounts:revoke":           false,
		"accounts:api-tokens":       false,
		"accounts:create-api-token": false,
		"accounts:revoke-api-token": false,
		"accounts:sessions":         false,
		"accounts:revoke-session":   false,
		"accounts:change-email":     false,
	}
	if len(httpApp.Routes) != len(wantJSON) {
		t.Fatalf("HTTPApp route count = %d, want %d", len(httpApp.Routes), len(wantJSON))
	}
	for _, r := range httpApp.Routes {
		want, ok := wantJSON[r.Name]
		if !ok {
			t.Fatalf("unexpected HTTPApp route %q (%s %s)", r.Name, r.Method, r.Path)
		}
		if r.LoginNotRequired != want {
			t.Errorf("HTTPApp route %q (%s %s) LoginNotRequired = %v, want %v", r.Name, r.Method, r.Path, r.LoginNotRequired, want)
		}
	}
}

func TestLoginRequiredMiddlewareEndToEnd(t *testing.T) {
	db := apptest.MigratedDB(t, Descriptor(), admin.Descriptor())
	service, err := New(Options{DB: db, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	user, err := service.Create(t.Context(), "alice@example.com", "strong-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SyncPermissions(t.Context(), "items", []string{"items_item"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.GrantUser(t.Context(), user.ID, "items_item.view"); err != nil {
		t.Fatal(err)
	}
	if err := service.GrantUser(t.Context(), user.ID, "items_item.add"); err != nil {
		t.Fatal(err)
	}
	_, bearerToken, err := service.CreateAPIToken(t.Context(), user.ID, "cli", []string{"items_item.view", "items_item.add"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	messages := flash.New(sessions)
	authApp, err := browser.HTMLApp(Pages{Brand: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	site, err := admin.NewSite(admin.SiteConfig{
		DB:         db,
		Staff:      AdminStaff(service),
		CSRFToken:  sessions.CSRFToken,
		Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Build a minimal API registry with protected and public endpoints.
	registry := api.NewRegistry()
	if err := registry.SetAuthenticators(service.APIBearer(), browser.APICookie()); err != nil {
		t.Fatal(err)
	}
	if err := registry.Action(api.Route{
		Name:       "api:items:list",
		Method:     http.MethodGet,
		Path:       "/api/v1/items/",
		Permission: "items_item.view",
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := CurrentUser(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"user":"`+u.Username+`"}`)
	})); err != nil {
		t.Fatal(err)
	}
	if err := registry.Action(api.Route{
		Name:       "api:items:create",
		Method:     http.MethodPost,
		Path:       "/api/v1/items/",
		Permission: "items_item.add",
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"created":true}`)
	})); err != nil {
		t.Fatal(err)
	}
	if err := registry.Action(api.Route{
		Name:   "api:status",
		Method: http.MethodGet,
		Path:   "/api/v1/status",
		Public: true,
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})); err != nil {
		t.Fatal(err)
	}

	// Count DB queries to accounts_sessions to prove Browser.Middleware +
	// LoginRequiredMiddleware resolves the user only once per request.
	counter := &sessionQueryCounter{Interface: db.Logger}
	countedDB := db.Session(&gorm.Session{Logger: counter})
	service.options.DB = countedDB

	routes := []urls.Route{
		urls.Path("GET", "/", "home", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "home:"+CurrentUser(r.Context()).Username)
		}),
		urls.Path("GET", "/private/{id:int}", "private:item", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "item:"+r.PathValue("id")+":"+CurrentUser(r.Context()).Username)
		}),
		urls.Path("POST", "/private/action", "private:action", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
		urls.LoginNotRequired(urls.Path("GET", "/public", "public:page", func(w http.ResponseWriter, r *http.Request) {
			if u, ok := UserFromContext(r.Context()); ok {
				_, _ = io.WriteString(w, "public:"+u.Username)
				return
			}
			_, _ = io.WriteString(w, "public:anon")
		})),
	}
	routes = append(routes, registry.AppRoutes()...)
	routes = append(routes, api.ErrorRoutes("/api/v1/", "api")...)

	// App with its own Browser.Middleware to verify idempotent composition and CSRF.
	formsApp := cicadel.App{
		Name:       "forms",
		Middleware: []cicadel.Middleware{browser.Middleware},
		Routes: []urls.Route{
			urls.Path("GET", "/forms/submit", "forms:page", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, browser.CSRFToken(r.Context()))
			}),
			urls.Path("POST", "/forms/submit", "forms:submit", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "submitted:"+CurrentUser(r.Context()).Username)
			}),
		},
	}
	projectApp := cicadel.App{
		Name:   "project",
		Routes: routes,
		Static: fstest.MapFS{"app.css": &fstest.MapFile{Data: []byte("body{color:#fff}")}},
	}

	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	app, err := cicadel.New(
		s,
		[]cicadel.App{projectApp, authApp, site.App(), formsApp},
		errorpages.Middleware(errorpages.Options{Debug: true}),
		messages.Middleware,
		browser.LoginRequiredMiddleware("/accounts/login"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	server := httptest.NewServer(app)
	defer server.Close()

	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		c := server.Client()
		c.Jar = jar
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}
	do := func(c *http.Client, method, path string, form url.Values, hdr map[string]string) (int, string, http.Header) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := c.Do(req)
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
			t.Fatalf("missing csrf_token in body: %s", body)
		}
		return m[1]
	}

	anon := newClient()

	// 1. Default-protected routes redirect anonymous visitors with safe next.
	status, _, h := do(anon, "GET", "/", nil, nil)
	if status != http.StatusSeeOther || h.Get("Location") != "/accounts/login" || h.Get("Cache-Control") != "no-store" || !strings.Contains(strings.Join(h.Values("Vary"), ","), "HX-Request") {
		t.Fatalf("anon GET /: status=%d loc=%q cc=%q vary=%v", status, h.Get("Location"), h.Get("Cache-Control"), h.Values("Vary"))
	}
	status, _, h = do(anon, "GET", "/private/7?tab=all", nil, nil)
	if status != http.StatusSeeOther || h.Get("Location") != "/accounts/login?next=%2Fprivate%2F7%3Ftab%3Dall" {
		t.Fatalf("anon GET /private/7: status=%d loc=%q", status, h.Get("Location"))
	}
	status, _, h = do(anon, "HEAD", "/private/7", nil, nil)
	if status != http.StatusSeeOther || h.Get("Location") != "/accounts/login?next=%2Fprivate%2F7" {
		t.Fatalf("anon HEAD /private/7: status=%d loc=%q", status, h.Get("Location"))
	}
	// Unsafe methods redirect without next.
	status, _, h = do(anon, "POST", "/private/action", nil, nil)
	if status != http.StatusSeeOther || h.Get("Location") != "/accounts/login" {
		t.Fatalf("anon POST /private/action: status=%d loc=%q", status, h.Get("Location"))
	}
	// HTMX requests get 200 OK with HX-Redirect and same-host HX-Current-URL.
	status, _, h = do(anon, "GET", "/private/7", nil, map[string]string{"HX-Request": "true", "HX-Current-URL": server.URL + "/private/9?x=1"})
	if status != http.StatusOK || h.Get("HX-Redirect") != "/accounts/login?next=%2Fprivate%2F9%3Fx%3D1" || h.Get("Location") != "" {
		t.Fatalf("anon HTMX: status=%d hx=%q loc=%q", status, h.Get("HX-Redirect"), h.Get("Location"))
	}
	status, _, h = do(anon, "GET", "/private/7", nil, map[string]string{"HX-Request": "true", "HX-Current-URL": "https://evil.test/phish"})
	if status != http.StatusOK || h.Get("HX-Redirect") != "/accounts/login?next=%2Fprivate%2F7" {
		t.Fatalf("anon HTMX foreign origin: status=%d hx=%q", status, h.Get("HX-Redirect"))
	}

	// 2. LoginNotRequired route works anonymously.
	status, body, _ := do(anon, "GET", "/public", nil, nil)
	if status != http.StatusOK || body != "public:anon" {
		t.Fatalf("anon GET /public: status=%d body=%q", status, body)
	}

	// 3. Static assets are served anonymously ahead of global middleware.
	cssURL, err := app.Static().URL("project", "app.css")
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = do(anon, "GET", cssURL, nil, nil)
	if status != http.StatusOK || !strings.Contains(body, "color:#fff") {
		t.Fatalf("anon static: status=%d body=%q", status, body)
	}

	// 4. Unmatched paths (404), converter mismatches (404), and wrong methods (405)
	// fall through to the router's fallbacks instead of redirecting to login.
	status, _, _ = do(anon, "GET", "/does-not-exist", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("anon 404: got %d, want 404", status)
	}
	status, _, _ = do(anon, "GET", "/private/not-an-int", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("anon converter mismatch: got %d, want 404", status)
	}
	status, _, h = do(anon, "DELETE", "/private/7", nil, nil)
	if status != http.StatusMethodNotAllowed || h.Get("Allow") != "GET, HEAD" {
		t.Fatalf("anon 405: got %d allow=%q", status, h.Get("Allow"))
	}
	status, body, _ = do(anon, "GET", "/api/v1/missing", nil, nil)
	if status != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) {
		t.Fatalf("anon API 404: got %d body=%q", status, body)
	}
	status, body, h = do(anon, "DELETE", "/api/v1/items/", nil, nil)
	if status != http.StatusMethodNotAllowed || !strings.Contains(body, `"code":"method_not_allowed"`) || !strings.Contains(h.Get("Allow"), "GET") {
		t.Fatalf("anon API 405: got %d allow=%q body=%q", status, h.Get("Allow"), body)
	}

	// 5. API routes preserve JSON 401/403 and bearer auth (no HTML 303, no CSRF failure).
	status, body, h = do(anon, "GET", "/api/v1/items/", nil, map[string]string{"Accept": "application/json"})
	if status != http.StatusUnauthorized || !strings.Contains(body, `"code":"unauthorized"`) || h.Get("WWW-Authenticate") == "" {
		t.Fatalf("anon API protected: got %d auth=%q body=%q", status, h.Get("WWW-Authenticate"), body)
	}
	status, body, _ = do(anon, "GET", "/api/v1/status", nil, map[string]string{"Accept": "application/json"})
	if status != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("anon API public: got %d body=%q", status, body)
	}
	status, body, _ = do(anon, "GET", "/api/v1/items/", nil, map[string]string{"Accept": "application/json", "Authorization": "Bearer " + bearerToken})
	if status != http.StatusOK || !strings.Contains(body, `"user":"alice@example.com"`) {
		t.Fatalf("bearer API GET: got %d body=%q", status, body)
	}
	// Bearer POST with NO CSRF token must succeed (not 403 CSRF failure!).
	status, body, _ = do(anon, "POST", "/api/v1/items/", nil, map[string]string{"Accept": "application/json", "Authorization": "Bearer " + bearerToken})
	if status != http.StatusCreated || !strings.Contains(body, `"created":true`) {
		t.Fatalf("bearer API POST without CSRF: got %d body=%q", status, body)
	}

	// 6. Browser login flow via HTMLApp works and writes exactly one Set-Cookie.
	authed := newClient()
	status, body, _ = do(authed, "GET", "/accounts/login", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /accounts/login: %d", status)
	}
	csrf := extractCSRF(body)
	status, _, h = do(authed, "POST", "/accounts/login", url.Values{
		"csrf_token": {csrf},
		"username":   {"alice@example.com"},
		"password":   {"strong-password-1"},
	}, nil)
	if status != http.StatusSeeOther {
		t.Fatalf("POST /accounts/login: %d", status)
	}
	if cookies := h.Values("Set-Cookie"); len(cookies) != 1 {
		t.Fatalf("expected 1 Set-Cookie on login, got %d: %v", len(cookies), cookies)
	}

	// 7. Authenticated user accesses protected AND LoginNotRequired routes with user populated.
	status, body, _ = do(authed, "GET", "/", nil, nil)
	if status != http.StatusOK || body != "home:alice@example.com" {
		t.Fatalf("authed GET /: status=%d body=%q", status, body)
	}
	status, body, _ = do(authed, "GET", "/public", nil, nil)
	if status != http.StatusOK || body != "public:alice@example.com" {
		t.Fatalf("authed GET /public: status=%d body=%q", status, body)
	}
	// Authenticated non-staff user reaches admin and gets 403 (not redirect).
	status, _, _ = do(authed, "GET", "/admin/", nil, nil)
	if status != http.StatusForbidden {
		t.Fatalf("authed non-staff GET /admin/: got %d, want 403", status)
	}

	// 8. Idempotent composition: app-level Browser.Middleware + global LoginRequiredMiddleware
	// queries accounts_sessions ONCE and enforces CSRF on unsafe requests.
	counter.count = 0
	status, formCSRF, _ := do(authed, "GET", "/forms/submit", nil, nil)
	if status != http.StatusOK || len(formCSRF) != 64 {
		t.Fatalf("GET /forms/submit: status=%d csrfLen=%d", status, len(formCSRF))
	}
	if counter.count != 1 {
		t.Fatalf("expected 1 accounts_sessions query on composed route, got %d", counter.count)
	}
	status, _, _ = do(authed, "POST", "/forms/submit", url.Values{}, nil)
	if status != http.StatusForbidden {
		t.Fatalf("POST /forms/submit without CSRF: got %d, want 403", status)
	}
	status, body, _ = do(authed, "POST", "/forms/submit", url.Values{"csrf_token": {formCSRF}}, nil)
	if status != http.StatusOK || body != "submitted:alice@example.com" {
		t.Fatalf("POST /forms/submit with CSRF: status=%d body=%q", status, body)
	}

	// 9. Cookie-authenticated API POST enforces CSRF via APICookie.
	status, _, _ = do(authed, "POST", "/api/v1/items/", nil, map[string]string{"Accept": "application/json"})
	if status != http.StatusForbidden {
		t.Fatalf("cookie API POST without CSRF: got %d, want 403", status)
	}
	status, _, _ = do(authed, "POST", "/api/v1/items/", nil, map[string]string{"Accept": "application/json", "X-CSRF-Token": formCSRF})
	if status != http.StatusCreated {
		t.Fatalf("cookie API POST with CSRF: got %d, want 201", status)
	}

	// 10. cachedPermissionContext preserves an existing request permissionCache
	// installed by LoginRequiredMiddleware so in-transaction permission checks
	// reuse the populated cache without re-querying SQLite's single connection.
	permFn, enrichFn := cachedPermissionContext(service, user)
	outerCtx := withPermissionCache(t.Context())
	okPerm, err := permFn(outerCtx, "items_item.view")
	if err != nil || !okPerm {
		t.Fatalf("permFn(outerCtx): ok=%v err=%v", okPerm, err)
	}
	enrichedCtx := enrichFn(outerCtx)
	if enrichedCtx.Value(permissionCacheKey{}) != outerCtx.Value(permissionCacheKey{}) {
		t.Fatal("cachedPermissionContext.enrich replaced an existing permissionCache")
	}
}

func TestLoginRequiredMiddlewarePreventsRedirectLoopAndSupportsDisable(t *testing.T) {
	db := apptest.MigratedDB(t, Descriptor())
	service, err := New(Options{DB: db, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}

	// Even if /custom/login is NOT marked LoginNotRequired, LoginRequiredMiddleware
	// must not redirect /custom/login onto itself.
	app, err := cicadel.New(
		apptest.Settings(),
		[]cicadel.App{{
			Name: "custom",
			Routes: []urls.Route{
				urls.Path("GET", "/custom/login", "custom:login", func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.WriteString(w, "login-page")
				}),
				urls.Path("GET", "/secret", "custom:secret", func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.WriteString(w, "secret")
				}),
			},
		}},
		browser.LoginRequiredMiddleware("/custom/login?from=gate"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	client := apptest.NewClient(app)
	client.Get(t, "/custom/login").Status(t, http.StatusOK).Contains(t, "login-page")
	client.Get(t, "/secret").Status(t, http.StatusSeeOther).Header(t, "Location", "/custom/login?from=gate&next=%2Fsecret")

	// Disabling LoginRequiredMiddleware cleanly allows anonymous access to /secret
	// while accounts HTMLApp and flash continue working normally.
	authApp, err := browser.HTMLApp(Pages{Brand: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	messages := flash.New(sessions)
	openApp, err := cicadel.New(
		apptest.Settings(),
		[]cicadel.App{
			authApp,
			{
				Name: "custom",
				Routes: []urls.Route{
					urls.Path("GET", "/secret", "custom:secret", func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.WriteString(w, "open-secret")
					}),
				},
			},
		},
		messages.Middleware,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := openApp.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = openApp.Close(context.Background()) })

	openClient := apptest.NewClient(openApp)
	openClient.Get(t, "/secret").Status(t, http.StatusOK).Contains(t, "open-secret")
	openClient.Get(t, "/accounts").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Faccounts")
	openClient.Get(t, "/accounts/login").Status(t, http.StatusOK)
}
