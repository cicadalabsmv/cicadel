package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

func TestAPITokensPostgres(t *testing.T) {
	db := eventDB(t)
	ctx := context.Background()
	s, e := New(Options{DB: db, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	u, e := s.Create(ctx, "api-user", "long-password")
	if e != nil {
		t.Fatal(e)
	}
	info, secret, e := s.CreateAPIToken(ctx, u.ID, "automation", []string{"notes.read"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if secret == "" || info.ID == "" {
		t.Fatal("missing token")
	}
	listed, e := s.ListAPITokens(ctx, u.ID)
	if e != nil || len(listed) != 1 || listed[0].ID != info.ID {
		t.Fatalf("listing: %+v %v", listed, e)
	}
	found, stored, e := s.VerifyAPIToken(ctx, secret)
	if e != nil || found.ID != u.ID || stored.ID != info.ID {
		t.Fatalf("verify: %+v %+v %v", found, stored, e)
	}
	var firstUsed, secondUsed time.Time
	if e = db.Raw("SELECT last_used_at FROM accounts_api_tokens WHERE id=?", info.ID).Scan(&firstUsed).Error; e != nil || firstUsed.IsZero() {
		t.Fatal("last-used missing", e)
	}
	if _, _, e = s.VerifyAPIToken(ctx, secret); e != nil {
		t.Fatal(e)
	}
	if e = db.Raw("SELECT last_used_at FROM accounts_api_tokens WHERE id=?", info.ID).Scan(&secondUsed).Error; e != nil || !firstUsed.Equal(secondUsed) {
		t.Fatal("last-used updated on every request", e)
	}
	if _, _, e = s.VerifyAPIToken(ctx, "cat_000000000000000000000000_"+secret[len(secret)-64:]); !errors.Is(e, ErrCredentials) {
		t.Fatal("wrong prefix accepted", e)
	}
	wrong := secret[:len(secret)-1] + "0"
	if wrong == secret {
		wrong = secret[:len(secret)-1] + "1"
	}
	if _, _, e = s.VerifyAPIToken(ctx, wrong); !errors.Is(e, ErrCredentials) {
		t.Fatal("wrong hash accepted", e)
	}
	if e = s.RevokeAPIToken(ctx, u.ID, info.ID); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.VerifyAPIToken(ctx, secret); !errors.Is(e, ErrCredentials) {
		t.Fatal("revoked accepted", e)
	}
	expiry := time.Now().Add(time.Hour)
	_, short, e := s.CreateAPIToken(ctx, u.ID, "short", []string{"notes.read"}, &expiry)
	if e != nil {
		t.Fatal(e)
	}
	if e = db.Exec("UPDATE accounts_api_tokens SET expires_at=now()-interval '1 second' WHERE name='short'").Error; e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.VerifyAPIToken(ctx, short); !errors.Is(e, ErrCredentials) {
		t.Fatal("expired accepted", e)
	}
	_, disabled, e := s.CreateAPIToken(ctx, u.ID, "disabled", []string{"notes.read"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.SetActive(ctx, u.ID, false); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.VerifyAPIToken(ctx, disabled); !errors.Is(e, ErrCredentials) {
		t.Fatal("disabled accepted", e)
	}
	if e = s.Cleanup(ctx); e != nil {
		t.Fatal(e)
	}
	var expiredCount int64
	if e = db.Raw("SELECT count(*) FROM accounts_api_tokens WHERE name='short'").Scan(&expiredCount).Error; e != nil || expiredCount != 0 {
		t.Fatal("cleanup retained expired token", expiredCount, e)
	}
}
func TestAPIAuthAndCookieCSRF(t *testing.T) {
	db := eventDB(t)
	s, e := New(Options{DB: db, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	u, e := s.Create(ctx, "browser-api", "long-password")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.SyncPermissions(ctx, "notes", nil, []PermissionSpec{{Model: "notes", Action: "read"}}); e != nil {
		t.Fatal(e)
	}
	if e = s.GrantUser(ctx, u.ID, "notes.read"); e != nil {
		t.Fatal(e)
	}
	_, token, e := s.CreateAPIToken(ctx, u.ID, "scope", []string{"notes.other"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	g := api.NewRegistry()
	if e = g.SetAuthenticators(s.APIBearer()); e != nil {
		t.Fatal(e)
	}
	if e = g.Action(api.Route{Name: "notes", Method: "POST", Path: "/api/v1/notes/", Permission: "notes.read", Scopes: []string{"notes.read"}}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })); e != nil {
		t.Fatal(e)
	}
	router, e := g.Router()
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("POST", "/api/v1/notes/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	api.Boundary(router).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("scope bypass", w.Code, w.Body.String())
	}
	raw, e := s.Login(ctx, "browser-api", "long-password")
	if e != nil {
		t.Fatal(e)
	}
	r = httptest.NewRequest("POST", "/api/v1/notes/", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	w = httptest.NewRecorder()
	api.Boundary(router).ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatal("bearer", w.Code, w.Body.String())
	}
	sessions := security.NewSessions(memstore.New(), false)
	b, e := s.Browser(sessions)
	if e != nil {
		t.Fatal(e)
	}
	g2 := api.NewRegistry()
	if e = g2.SetAuthenticators(s.APIBearer(), b.APICookie()); e != nil {
		t.Fatal(e)
	}
	if e = g2.Action(api.Route{Name: "cookie", Method: "POST", Path: "/api/v1/cookie/", Permission: "notes.read"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })); e != nil {
		t.Fatal(e)
	}
	h, e := g2.Router()
	if e != nil {
		t.Fatal(e)
	}
	outer := sessions.LoadAndSave(api.Boundary(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			if e := b.Login(r.Context(), "browser-api", "long-password"); e != nil {
				t.Error(e)
			}
			w.WriteHeader(204)
			return
		}
		h.ServeHTTP(w, r)
	})))
	login := httptest.NewRecorder()
	outer.ServeHTTP(login, httptest.NewRequest("GET", "/login", nil))
	if login.Code != 204 {
		t.Fatal(login.Code)
	}
	req := httptest.NewRequest("POST", "/api/v1/cookie/", nil)
	for _, c := range login.Result().Cookies() {
		req.AddCookie(c)
	}
	req.Header.Set("Origin", "https://evil.example")
	reply := httptest.NewRecorder()
	outer.ServeHTTP(reply, req)
	if reply.Code != 403 {
		t.Fatal("cross-site cookie POST accepted", reply.Code, reply.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/v1/cookie/", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	reply = httptest.NewRecorder()
	outer.ServeHTTP(reply, req)
	if reply.Code != 204 {
		t.Fatal("bearer subject to CSRF", reply.Code, reply.Body.String())
	}
}
func TestAPITokenHTTPAndStaff(t *testing.T) {
	db := eventDB(t)
	s, e := New(Options{DB: db, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	owner, e := s.Create(ctx, "owner-api", "long-password")
	if e != nil {
		t.Fatal(e)
	}
	staff, e := s.Create(ctx, "staff-api", "long-password")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.SetStaff(ctx, staff.ID, true); e != nil {
		t.Fatal(e)
	}
	raw, e := s.Login(ctx, "owner-api", "long-password")
	if e != nil {
		t.Fatal(e)
	}
	routes := s.APITokenRoutes("/accounts")
	router, e := urls.New(routes...)
	if e != nil {
		t.Fatal(e)
	}
	req := httptest.NewRequest("POST", "/accounts/api-tokens", strings.NewReader(`{"name":"cli","scopes":["notes.read"]}`))
	req.Header.Set("Authorization", "Bearer "+raw)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var created struct{ ID, Secret string }
	if e = json.Unmarshal(w.Body.Bytes(), &created); e != nil {
		t.Fatal(e)
	}
	if created.Secret == "" {
		t.Fatal("secret missing")
	}
	req = httptest.NewRequest("GET", "/accounts/api-tokens", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 200 || strings.Contains(w.Body.String(), created.Secret) {
		t.Fatal("secret in listing", w.Code, w.Body.String())
	}
	// Staff alone cannot revoke another user's token; a superuser can.
	if e = s.RevokeAPIToken(ctx, staff.ID, created.ID); e == nil {
		t.Fatal("staff revoked another user's token")
	}
	if e = s.SetSuperuser(ctx, staff.ID, true); e != nil {
		t.Fatal(e)
	}
	if e = s.RevokeAPIToken(ctx, staff.ID, created.ID); e != nil {
		t.Fatal("superuser revoke", e)
	}
	if _, _, e = s.VerifyAPIToken(ctx, created.Secret); !errors.Is(e, ErrCredentials) {
		t.Fatal("superuser revocation failed", e)
	}
	if _, e = s.ListAPITokens(ctx, owner.ID); e != nil {
		t.Fatal(e)
	}
}
func TestAPITokenAccountPage(t *testing.T) {
	fixture := postgres.New(t)
	s, e := New(Options{DB: fixture.DB, Cost: 10})
	if e != nil {
		t.Fatal(e)
	}
	b, e := s.Browser(security.NewSessions(memstore.New(), false))
	if e != nil {
		t.Fatal(e)
	}
	app, e := b.HTMLApp(Pages{})
	if e != nil {
		t.Fatal(e)
	}
	settings := apptest.Settings()
	settings.AllowedHosts = []string{"127.0.0.1"}
	host, e := cicadel.New(settings, []cicadel.App{app})
	if e != nil {
		t.Fatal(e)
	}
	manager := management.Manager{App: host, DB: fixture.DB}
	if e = manager.Run(t.Context(), []string{"migrate"}); e != nil {
		t.Fatal(e)
	}
	if e = host.Start(t.Context()); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	if _, e = s.Create(t.Context(), "page-user", "long-password"); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(host)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	call := func(method, path string, v url.Values) (int, string) {
		var body io.Reader
		if v != nil {
			body = strings.NewReader(v.Encode())
		}
		req, _ := http.NewRequest(method, server.URL+path, body)
		if v != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		res, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	_, login := call("GET", "/accounts/login", nil)
	token := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(login)[1]
	status, _ := call("POST", "/accounts/login", url.Values{"csrf_token": {token}, "username": {"page-user"}, "password": {"long-password"}})
	if status != 303 {
		t.Fatal(status)
	}
	status, page := call("GET", "/accounts/api-tokens", nil)
	if status != 200 || !strings.Contains(page, "Create token") {
		t.Fatal(status, page)
	}
	token = regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(page)[1]
	status, page = call("POST", "/accounts/api-tokens", url.Values{"csrf_token": {token}, "name": {"page"}, "scopes": {"notes.read"}})
	if status != 200 || !strings.Contains(page, "Copy this secret now") {
		t.Fatal(status, page)
	}
	status, page = call("GET", "/accounts/api-tokens", nil)
	if status != 200 || strings.Contains(page, "cat_") {
		t.Fatal("secret redisplayed", status, page)
	}
}

func TestAPIAuthPopulatesUserFromContext(t *testing.T) {
	db := eventDB(t)
	s, err := New(Options{DB: db, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	u, err := s.CreateUser(ctx, UserInput{
		Username: "ctx-user",
		Email:    "ctx@example.com",
		Password: "long-password-123",
		Staff:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncPermissions(ctx, "items", nil, []PermissionSpec{{Model: "items", Action: "view"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantUser(ctx, u.ID, "items.view"); err != nil {
		t.Fatal(err)
	}
	_, apiToken, err := s.CreateAPIToken(ctx, u.ID, "full", []string{"items.view"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, wrongScopeToken, err := s.CreateAPIToken(ctx, u.ID, "wrong-scope", []string{"other.view"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessionToken, err := s.Login(ctx, "ctx-user", "long-password-123")
	if err != nil {
		t.Fatal(err)
	}

	sessions := security.NewSessions(memstore.New(), false)
	b, err := s.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}

	var observedUser User
	var observedOK bool
	var handlerCalled bool

	g := api.NewRegistry()
	if err := g.SetAuthenticators(s.APIBearer(), b.APICookie()); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(api.Route{
		Name:       "whoami",
		Method:     http.MethodGet,
		Path:       "/api/v1/whoami/",
		Permission: "items.view",
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		observedUser, observedOK = UserFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(api.Route{
		Name:       "cookie-write",
		Method:     http.MethodPost,
		Path:       "/api/v1/cookie-write/",
		Permission: "items.view",
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		observedUser, observedOK = UserFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})); err != nil {
		t.Fatal(err)
	}
	apiRouter, err := g.Router()
	if err != nil {
		t.Fatal(err)
	}
	// Note: NO b.Middleware here — only sessions.LoadAndSave so APICookie is exercised standalone.
	outer := sessions.LoadAndSave(api.Boundary(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_test_login" {
			if err := b.Login(r.Context(), "ctx-user", "long-password-123"); err != nil {
				t.Errorf("browser login: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		apiRouter.ServeHTTP(w, r)
	})))

	// 1. APIBearer with cat_ API token populates full UserFromContext.
	handlerCalled, observedOK, observedUser = false, false, User{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami/", nil)
	req.Header.Set("Authorization", "Bearer "+apiToken)
	w := httptest.NewRecorder()
	outer.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || !handlerCalled || !observedOK {
		t.Fatalf("APIBearer token: code=%d called=%v ok=%v body=%s", w.Code, handlerCalled, observedOK, w.Body.String())
	}
	if observedUser.ID != u.ID || observedUser.Username != "ctx-user" || observedUser.Email != "ctx@example.com" || !observedUser.Staff || !observedUser.Active {
		t.Fatalf("APIBearer token unexpected user: %+v", observedUser)
	}

	// 2. APIBearer with session bearer token populates full UserFromContext.
	handlerCalled, observedOK, observedUser = false, false, User{}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/whoami/", nil)
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	w = httptest.NewRecorder()
	outer.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || !handlerCalled || !observedOK || observedUser.ID != u.ID || !observedUser.Staff {
		t.Fatalf("APIBearer session: code=%d called=%v ok=%v user=%+v", w.Code, handlerCalled, observedOK, observedUser)
	}

	// 3. APICookie (without Browser.Middleware) populates full UserFromContext on GET.
	loginRec := httptest.NewRecorder()
	outer.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/_test_login", nil))
	if loginRec.Code != http.StatusNoContent {
		t.Fatalf("login status=%d", loginRec.Code)
	}
	cookies := loginRec.Result().Cookies()

	handlerCalled, observedOK, observedUser = false, false, User{}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/whoami/", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	outer.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || !handlerCalled || !observedOK {
		t.Fatalf("APICookie GET: code=%d called=%v ok=%v body=%s", w.Code, handlerCalled, observedOK, w.Body.String())
	}
	if observedUser.ID != u.ID || observedUser.Username != "ctx-user" || !observedUser.Staff {
		t.Fatalf("APICookie GET unexpected user: %+v", observedUser)
	}

	// 4. APICookie still enforces CSRF on cross-site POST without invoking handler.
	handlerCalled, observedOK, observedUser = false, false, User{}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/cookie-write/", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	outer.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || handlerCalled || observedOK {
		t.Fatalf("APICookie cross-site POST: code=%d called=%v ok=%v", w.Code, handlerCalled, observedOK)
	}

	// 5. Unauthenticated, invalid token, and wrong-scope token never invoke handler or populate user context.
	for _, tc := range []struct {
		name   string
		header string
		want   int
	}{
		{"anonymous", "", http.StatusUnauthorized},
		{"invalid_bearer", "Bearer cat_000000000000000000000000_0000000000000000000000000000000000000000000000000000000000000000", http.StatusUnauthorized},
		{"wrong_scope", "Bearer " + wrongScopeToken, http.StatusForbidden},
	} {
		handlerCalled, observedOK, observedUser = false, false, User{}
		req = httptest.NewRequest(http.MethodGet, "/api/v1/whoami/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		w = httptest.NewRecorder()
		outer.ServeHTTP(w, req)
		if w.Code != tc.want || handlerCalled || observedOK {
			t.Fatalf("%s: code=%d want=%d called=%v ok=%v", tc.name, w.Code, tc.want, handlerCalled, observedOK)
		}
	}
}

type apiBridgeTask struct {
	ID        int64  `gorm:"primaryKey"`
	OwnerID   int64  `gorm:"not null"`
	Title     string `gorm:"type:varchar(120);not null"`
	UpdatedBy string `gorm:"type:varchar(120);not null;default:''"`
}

func (apiBridgeTask) TableName() string { return "accounts_api_bridge_tasks" }

func TestBridgedWebResourceUsesUserFromContextOnBearerAPI(t *testing.T) {
	db := eventDB(t)
	if err := db.Exec(`
		CREATE TABLE accounts_api_bridge_tasks (
			id bigserial PRIMARY KEY,
			owner_id bigint NOT NULL,
			title varchar(120) NOT NULL,
			updated_by varchar(120) NOT NULL DEFAULT ''
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	s, err := New(Options{DB: db, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	alice, err := s.Create(ctx, "alice-bridge", "long-password-123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.Create(ctx, "bob-bridge", "long-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncPermissions(ctx, "tasks", nil, []PermissionSpec{
		{Model: "tasks_task", Action: "view"},
		{Model: "tasks_task", Action: "add"},
		{Model: "tasks_task", Action: "change"},
		{Model: "tasks_task", Action: "delete"},
	}); err != nil {
		t.Fatal(err)
	}
	perms := []string{"tasks_task.view", "tasks_task.add", "tasks_task.change", "tasks_task.delete"}
	for _, uid := range []int64{alice.ID, bob.ID} {
		for _, p := range perms {
			if err := s.GrantUser(ctx, uid, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, aliceToken, err := s.CreateAPIToken(ctx, alice.ID, "alice-api", perms, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, bobToken, err := s.CreateAPIToken(ctx, bob.ID, "bob-api", perms, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Single views.Resource relying ONLY on accounts.UserFromContext(ctx) across
	// Scope, PolicyOwner, Seed, and BeforeSave — no api.FromContext boilerplate.
	userID := func(r *http.Request) int64 {
		u, ok := UserFromContext(r.Context())
		if !ok {
			return 0
		}
		return u.ID
	}
	res, err := views.NewResource(views.ResourceConfig[apiBridgeTask]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "csrf-tok" },
		Prefix:    "/tasks",
		Namespace: "tasks",
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			u, ok := UserFromContext(r.Context())
			if !ok {
				return nil
			}
			return q.Where("owner_id = ?", u.ID)
		},
		Policy: views.PolicyOwner[apiBridgeTask](userID, func(m *apiBridgeTask) int64 { return m.OwnerID }),
		Seed: func(r *http.Request) apiBridgeTask {
			u, _ := UserFromContext(r.Context())
			return apiBridgeTask{OwnerID: u.ID}
		},
		BeforeSave: func(ctx context.Context, _ *gorm.DB, m *apiBridgeTask) error {
			u, ok := UserFromContext(ctx)
			if !ok {
				return errors.New("missing authenticated user in BeforeSave")
			}
			m.UpdatedBy = u.Username
			return nil
		},
		Fields: []views.Field{
			{Name: "Title", Required: true, InList: true, Searchable: true, Sortable: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	type taskIn struct {
		Title string `json:"title" api:"required"`
	}
	type taskOut struct {
		ID        int64  `json:"id"`
		OwnerID   int64  `json:"owner_id"`
		Title     string `json:"title"`
		UpdatedBy string `json:"updated_by"`
	}

	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(s.APIBearer()); err != nil {
		t.Fatal(err)
	}
	if err := api.RegisterWebResource(reg, res, api.ResourceBridge[apiBridgeTask, taskIn, taskOut]{
		Prefix:           "/api/v1/",
		Name:             "tasks",
		PermissionPrefix: "tasks_task",
		Projection: api.Projection[apiBridgeTask, taskOut]{
			Map: func(m apiBridgeTask) taskOut {
				return taskOut{ID: m.ID, OwnerID: m.OwnerID, Title: m.Title, UpdatedBy: m.UpdatedBy}
			},
		},
		Apply: func(m *apiBridgeTask, in taskIn, _ bool) error {
			m.Title = in.Title
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	apiRouter, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	handler := api.Boundary(apiRouter)

	// 1. Alice creates a task via Bearer API: Seed sets OwnerID, BeforeSave sets UpdatedBy.
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/", strings.NewReader(`{"title":"Ship v1"}`))
	reqCreate.Header.Set("Authorization", "Bearer "+aliceToken)
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("Accept", "application/json")
	wCreate := httptest.NewRecorder()
	handler.ServeHTTP(wCreate, reqCreate)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create status=%d want 201: %s", wCreate.Code, wCreate.Body.String())
	}
	var created taskOut
	if err := json.Unmarshal(wCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.OwnerID != alice.ID || created.UpdatedBy != "alice-bridge" || created.Title != "Ship v1" {
		t.Fatalf("unexpected created task: %+v", created)
	}

	// 2. Alice lists tasks and sees her own task.
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/", nil)
	reqList.Header.Set("Authorization", "Bearer "+aliceToken)
	reqList.Header.Set("Accept", "application/json")
	wList := httptest.NewRecorder()
	handler.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), "Ship v1") {
		t.Fatalf("alice list status=%d body=%s", wList.Code, wList.Body.String())
	}

	// 3. Bob cannot list or view Alice's task (Scope + PolicyOwner both use UserFromContext).
	reqBobList := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/", nil)
	reqBobList.Header.Set("Authorization", "Bearer "+bobToken)
	reqBobList.Header.Set("Accept", "application/json")
	wBobList := httptest.NewRecorder()
	handler.ServeHTTP(wBobList, reqBobList)
	if wBobList.Code != http.StatusOK || strings.Contains(wBobList.Body.String(), "Ship v1") {
		t.Fatalf("bob list leaked alice task: status=%d body=%s", wBobList.Code, wBobList.Body.String())
	}

	reqBobDetail := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/tasks/%d/", created.ID), nil)
	reqBobDetail.Header.Set("Authorization", "Bearer "+bobToken)
	reqBobDetail.Header.Set("Accept", "application/json")
	wBobDetail := httptest.NewRecorder()
	handler.ServeHTTP(wBobDetail, reqBobDetail)
	if wBobDetail.Code != http.StatusNotFound {
		t.Fatalf("bob detail status=%d want 404: %s", wBobDetail.Code, wBobDetail.Body.String())
	}

	// 4. Alice updates her task via PATCH: BeforeSave sees UserFromContext.
	reqPatch := httptest.NewRequest(http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%d/", created.ID), strings.NewReader(`{"title":"Ship v2"}`))
	reqPatch.Header.Set("Authorization", "Bearer "+aliceToken)
	reqPatch.Header.Set("Content-Type", "application/json")
	reqPatch.Header.Set("Accept", "application/json")
	wPatch := httptest.NewRecorder()
	handler.ServeHTTP(wPatch, reqPatch)
	if wPatch.Code != http.StatusOK {
		t.Fatalf("alice patch status=%d want 200: %s", wPatch.Code, wPatch.Body.String())
	}
	var updated taskOut
	if err := json.Unmarshal(wPatch.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Title != "Ship v2" || updated.UpdatedBy != "alice-bridge" {
		t.Fatalf("unexpected patched task: %+v", updated)
	}

	// 5. Alice deletes her task via DELETE.
	reqDel := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/v1/tasks/%d/", created.ID), nil)
	reqDel.Header.Set("Authorization", "Bearer "+aliceToken)
	reqDel.Header.Set("Accept", "application/json")
	wDel := httptest.NewRecorder()
	handler.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("alice delete status=%d want 204: %s", wDel.Code, wDel.Body.String())
	}

	// 6. Unauthenticated request is rejected with 401.
	reqAnon := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/", nil)
	reqAnon.Header.Set("Accept", "application/json")
	wAnon := httptest.NewRecorder()
	handler.ServeHTTP(wAnon, reqAnon)
	if wAnon.Code != http.StatusUnauthorized {
		t.Fatalf("anon status=%d want 401", wAnon.Code)
	}
}
