package accounts_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/oidctest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// TestImpersonationCannotCreateCredentialsOrChangeIdentity covers every
// account route, browser and JSON, that creates a durable credential, changes
// the account's identity or manages its sessions: an impersonating superuser
// may look but must not act on the subject's credentials.
func TestImpersonationCannotCreateCredentialsOrChangeIdentity(t *testing.T) {
	fixture := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	var emailChange string
	service, err := accounts.New(accounts.Options{DB: fixture.DB, Cost: 10, VerificationSigner: signer,
		DeliverEmailChange: func(_ context.Context, _ accounts.User, _ string, raw string) error { emailChange = raw; return nil },
		NotifyOldEmail:     func(context.Context, accounts.User, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	browser, err := service.Browser(security.NewSessions(memstore.New(), false))
	if err != nil {
		t.Fatal(err)
	}
	idp := oidctest.New(t)
	handler := http.NewServeMux()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	auth, err := browser.HTMLApp(accounts.Pages{PublicURL: server.URL, Providers: []accounts.OIDCProvider{idp.Provider("acme")}})
	if err != nil {
		t.Fatal(err)
	}
	backoffice := cicadel.App{Name: "backoffice", Middleware: []cicadel.Middleware{browser.Middleware}, Routes: []urls.Route{
		urls.Path("POST", "/backoffice/users/{id}/impersonate", "backoffice:impersonate", func(w http.ResponseWriter, r *http.Request) {
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err := browser.Impersonate(r.Context(), id, "support ticket"); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			http.Redirect(w, r, "/accounts", http.StatusSeeOther)
		}),
	}}
	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(s, []cicadel.App{auth, backoffice})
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
	jsonHost, err := cicadel.New(s, []cicadel.App{service.HTTPApp("/api/accounts")})
	if err != nil {
		t.Fatal(err)
	}
	if err = jsonHost.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jsonHost.Close(context.Background()) })
	jsonServer := httptest.NewServer(jsonHost)
	t.Cleanup(jsonServer.Close)

	ctx := host.Context(t.Context())
	root, err := service.CreateUser(ctx, accounts.UserInput{Username: "root", Email: "root@example.com", Password: "root-password-1"})
	if err != nil {
		t.Fatal(err)
	}
	alice, err := service.CreateUser(ctx, accounts.UserInput{Username: "alice", Email: "alice@example.com", Password: "alice-password-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetSuperuser(ctx, root.ID, true); err != nil {
		t.Fatal(err)
	}
	// Alice's own session, an email change she requested and a token she owns.
	aliceRaw, err := service.Login(ctx, "alice", "alice-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RequestEmailChange(ctx, aliceRaw, "alice-new@example.com"); err != nil || emailChange == "" {
		t.Fatal("alice's own email change request", err)
	}
	ownChange := emailChange
	token, _, err := service.CreateAPIToken(ctx, alice.ID, "alice laptop", []string{"*"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := service.Sessions(ctx, alice.ID, "")
	if err != nil || len(sessions) != 1 {
		t.Fatal(sessions, err)
	}

	jar, _ := cookiejar.New(nil)
	c := &browserClient{t: t, base: server.URL, client: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	_, page, _ := c.do("GET", "/accounts/login", nil)
	if status, _, _ := c.do("POST", "/accounts/login", url.Values{"csrf_token": {csrfToken(t, page)}, "username": {"root"}, "password": {"root-password-1"}}); status != http.StatusSeeOther {
		t.Fatal("superuser login", status)
	}
	_, page, _ = c.do("GET", "/accounts", nil)
	if status, body, _ := c.do("POST", "/backoffice/users/"+strconv.FormatInt(alice.ID, 10)+"/impersonate", url.Values{"csrf_token": {csrfToken(t, page)}}); status != http.StatusSeeOther {
		t.Fatal("impersonate", status, body)
	}
	_, page, _ = c.do("GET", "/accounts", nil)
	csrf := csrfToken(t, page)

	for _, attempt := range []struct {
		path   string
		fields url.Values
	}{
		{"/accounts/api-tokens", url.Values{"name": {"backdoor"}, "scopes": {"*"}}},
		{"/accounts/api-tokens/revoke", url.Values{"id": {token.ID}}},
		{"/accounts/change-email", url.Values{"email": {"attacker@example.com"}}},
		{"/accounts/confirm-email", url.Values{"token": {ownChange}}},
		{"/accounts/change-password", url.Values{"old_password": {"alice-password-1"}, "password": {"attacker-password-1"}, "confirm_password": {"attacker-password-1"}}},
		{"/accounts/revoke-session", url.Values{"session_id": {sessions[0].ID}}},
		{"/accounts/revoke", url.Values{}},
		{"/accounts/oidc/acme", url.Values{"intent": {"link"}}},
		{"/accounts/oidc/acme/unlink", url.Values{"subject": {"42"}}},
	} {
		attempt.fields.Set("csrf_token", csrf)
		if status, body, _ := c.do("POST", attempt.path, attempt.fields); status != http.StatusForbidden {
			t.Errorf("POST %s while impersonating = %d, want 403\n%s", attempt.path, status, body)
		}
	}
	// Viewing the subject's account pages stays possible.
	if status, _, _ := c.do("GET", "/accounts/api-tokens", nil); status != http.StatusOK {
		t.Errorf("GET api tokens while impersonating = %d", status)
	}

	// Nothing changed for alice.
	var count int64
	fixture.DB.Raw("SELECT count(*) FROM accounts_api_tokens WHERE user_id=? AND revoked_at IS NULL", alice.ID).Scan(&count)
	if count != 1 {
		t.Errorf("alice has %d live API tokens, want only her own", count)
	}
	var email string
	fixture.DB.Raw("SELECT email FROM accounts_users WHERE id=?", alice.ID).Scan(&email)
	if email != "alice@example.com" {
		t.Errorf("alice's email changed to %q", email)
	}
	if _, err := service.Current(ctx, aliceRaw); err != nil {
		t.Errorf("alice's own session was revoked: %v", err)
	}
	if _, err := service.Authenticate(ctx, "alice", "alice-password-1"); err != nil {
		t.Errorf("alice's password changed: %v", err)
	}

	// The service and JSON adapters refuse an impersonation session token.
	raw, _, err := service.Impersonate(ctx, root.ID, alice.ID, "api check")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RequestEmailChange(ctx, raw, "attacker@example.com"); !errors.Is(err, accounts.ErrForbidden) {
		t.Errorf("RequestEmailChange with an impersonation session = %v", err)
	}
	if err := service.ChangePasswordKeepingSession(ctx, raw, "alice-password-1", "attacker-password-1"); !errors.Is(err, accounts.ErrForbidden) {
		t.Errorf("ChangePasswordKeepingSession with an impersonation session = %v", err)
	}
	call := func(method, path, body string) int {
		t.Helper()
		r, _ := http.NewRequest(method, jsonServer.URL+path, bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+raw)
		r.Header.Set("Content-Type", "application/json")
		res, err := jsonServer.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	for _, attempt := range []struct{ method, path, body string }{
		{"POST", "/api/accounts/api-tokens", `{"name":"backdoor","scopes":["*"]}`},
		{"DELETE", "/api/accounts/api-tokens/" + token.ID, ``},
		{"POST", "/api/accounts/change-email", `{"Email":"attacker@example.com"}`},
		{"POST", "/api/accounts/change-password", `{"OldPassword":"alice-password-1","Password":"attacker-password-1"}`},
		{"POST", "/api/accounts/revoke-session", `{"SessionID":"` + sessions[0].ID + `"}`},
		{"POST", "/api/accounts/revoke", `{}`},
	} {
		if status := call(attempt.method, attempt.path, attempt.body); status != http.StatusForbidden {
			t.Errorf("JSON %s %s with an impersonation session = %d, want 403", attempt.method, attempt.path, status)
		}
	}
	fixture.DB.Raw("SELECT count(*) FROM accounts_api_tokens WHERE user_id=? AND revoked_at IS NULL", alice.ID).Scan(&count)
	if count != 1 {
		t.Errorf("JSON adapters changed alice's API tokens: %d live", count)
	}
	// Ending the impersonation stays possible.
	if status := call("POST", "/api/accounts/logout", `{}`); status != http.StatusNoContent {
		t.Errorf("JSON logout of an impersonation session = %d", status)
	}
	if status, _, _ := c.do("POST", "/accounts/impersonate/stop", url.Values{"csrf_token": {csrf}}); status != http.StatusSeeOther {
		t.Errorf("stop impersonating = %d", status)
	}
}
