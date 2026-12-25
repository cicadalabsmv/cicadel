package accounts

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/ratelimit"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

func TestAUTH03SessionAndRecoveryLifecycle(t *testing.T) {
	f := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts.password-recovery")
	if err != nil {
		t.Fatal(err)
	}
	var recovery string
	s, err := New(Options{DB: f.DB, Cost: 10, IdleTimeout: time.Minute, RecoverySigner: signer, DeliverRecovery: func(_ context.Context, _ User, raw string) error { recovery = raw; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App()})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	u, err := s.Create(t.Context(), "alice@example.com", "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Login(t.Context(), u.Username, "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Login(t.Context(), u.Username, "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := s.Sessions(t.Context(), u.ID, first)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("sessions: %v %v", sessions, err)
	}
	for _, session := range sessions {
		if session.Current {
			continue
		}
		if err = s.RevokeSession(t.Context(), u.ID+1, session.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = s.Current(t.Context(), second); err != nil {
			t.Fatal("another user revoked session", err)
		}
		if err = s.RevokeSession(t.Context(), u.ID, session.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Current(t.Context(), second); !errors.Is(err, ErrCredentials) {
		t.Fatalf("session remained valid: %v", err)
	}
	stale, err := s.Login(t.Context(), u.Username, "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.DB.Exec("UPDATE accounts_sessions SET last_seen=now()-interval '2 minutes' WHERE token=?", digest(stale)).Error; err != nil {
		t.Fatal(err)
	}
	if err = s.ChangePasswordKeepingSession(t.Context(), stale, "initial-password", "changed-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("idle session changed password: %v", err)
	}
	if err = s.RequestRecovery(t.Context(), u.Username); err != nil {
		t.Fatal(err)
	}
	if recovery == "" {
		t.Fatal("missing recovery link")
	}
	if err = s.ResetPassword(t.Context(), recovery+"x", "another-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("tampered signed recovery accepted: %v", err)
	}
	if err = s.ChangePasswordKeepingSession(t.Context(), first, "initial-password", "changed-password"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Current(t.Context(), first); err != nil {
		t.Fatal("current session lost", err)
	}
	if err = s.ResetPassword(t.Context(), recovery, "another-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("recovery survived password change: %v", err)
	}
	if _, err = s.Login(t.Context(), u.Username, "changed-password"); err != nil {
		t.Fatal(err)
	}
	if err = s.RequestRecovery(t.Context(), u.Username); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Login(t.Context(), u.Username, "changed-password"); err != nil {
		t.Fatal(err)
	}
	if err = s.ResetPassword(t.Context(), recovery, "another-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("recovery survived login: %v", err)
	}
}

func TestAUTH03AttemptLimitsByAccountAndAddress(t *testing.T) {
	backend, err := cache.NewMemoryBackend(100, 128)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cache.NewRegistry(map[string]cache.Alias{"auth": {Backend: backend, Namespace: "test", Version: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	client, err := registry.Lookup("auth")
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := ratelimit.New(ratelimit.Config{Cache: client, Name: "login", Limit: 2, Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	request := func(ip, account string) int {
		r := httptest.NewRequest("POST", "/accounts/login", nil)
		r.RemoteAddr = ip + ":1234"
		w := httptest.NewRecorder()
		if allowAttempt(w, r, limiter, account) {
			return 200
		}
		return w.Code
	}
	if got := request("192.0.2.1", "Alice"); got != 200 {
		t.Fatal(got)
	}
	if got := request("192.0.2.2", "ALICE"); got != 200 {
		t.Fatal(got)
	}
	if got := request("192.0.2.3", "alice"); got != 429 {
		t.Fatal("account limit", got)
	}
	if got := request("192.0.2.1", "bob"); got != 200 {
		t.Fatal(got)
	}
	if got := request("192.0.2.1", "carol"); got != 429 {
		t.Fatal("address limit", got)
	}
}

func TestAUTH03JSONRegistrationAndSessions(t *testing.T) {
	f := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	var verification, emailChange string
	s, err := New(Options{DB: f.DB, Cost: 10, RegistrationEnabled: true, NotifyExistingAccount: func(context.Context, User) error { return nil }, VerificationSigner: signer, DeliverVerification: func(_ context.Context, _ User, raw string) error { verification = raw; return nil }, DeliverEmailChange: func(_ context.Context, _ User, _ string, raw string) error { emailChange = raw; return nil }, NotifyOldEmail: func(context.Context, User, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	settings := apptest.Settings()
	settings.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(settings, []cicadel.App{s.HTTPApp("/api/accounts")})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: host, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err = host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	server := httptest.NewServer(host)
	defer server.Close()
	request := func(method, path, body, raw string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+"/api/accounts/"+path, strings.NewReader(body))
		if method == "POST" {
			r.Header.Set("Content-Type", "application/json")
		}
		if raw != "" {
			r.Header.Set("Authorization", "Bearer "+raw)
		}
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		var out strings.Builder
		_, _ = io.Copy(&out, response.Body)
		return response.StatusCode, out.String()
	}
	if status, _ := request("POST", "register", `{"email":"alice@example.com","password":"initial-password"}`, ""); status != 204 {
		t.Fatal(status)
	}
	if verification == "" {
		t.Fatal("verification not delivered")
	}
	previous := verification
	if status, _ := request("POST", "resend-verification", `{"email":"alice@example.com"}`, ""); status != 204 || verification == previous {
		t.Fatal("resend", status)
	}
	oldBody, _ := json.Marshal(map[string]string{"token": previous, "password": "initial-password"})
	if status, _ := request("POST", "verify", string(oldBody), ""); status != 400 {
		t.Fatal("replaced link accepted", status)
	}
	if status, _ := request("POST", "resend-verification", `{"email":"unknown@example.com"}`, ""); status != 204 {
		t.Fatal("unknown resend", status)
	}
	if status, _ := request("POST", "login", `{"username":"alice@example.com","password":"initial-password"}`, ""); status != 400 {
		t.Fatal("unverified login", status)
	}
	verifyBody, _ := json.Marshal(map[string]string{"token": verification, "password": "initial-password"})
	if status, _ := request("POST", "verify", string(verifyBody), ""); status != 204 {
		t.Fatal(status)
	}
	status, data := request("POST", "login", `{"username":"alice@example.com","password":"initial-password"}`, "")
	if status != 200 {
		t.Fatal(status, data)
	}
	var login map[string]string
	if e := json.Unmarshal([]byte(data), &login); e != nil {
		t.Fatal(e)
	}
	raw := login["token"]
	if status, _ := request("POST", "change-email", `{"email":"new@example.com"}`, raw); status != 204 || emailChange == "" {
		t.Fatal("email change", status)
	}
	confirmBody, _ := json.Marshal(map[string]string{"token": emailChange})
	if status, _ := request("POST", "confirm-email", string(confirmBody), ""); status != 204 {
		t.Fatal("email confirmation", status)
	}
	if status, _ := request("POST", "confirm-email", string(confirmBody), ""); status != 400 {
		t.Fatal("reused confirmation", status)
	}
	status, data = request("GET", "sessions", "", raw)
	if status != 200 {
		t.Fatal(status, data)
	}
	var sessions []SessionInfo
	if e := json.Unmarshal([]byte(data), &sessions); e != nil || len(sessions) != 1 || !sessions[0].Current {
		t.Fatal(sessions, e)
	}
	revokeBody, _ := json.Marshal(map[string]string{"sessionID": sessions[0].ID})
	if status, _ = request("POST", "revoke-session", string(revokeBody), raw); status != 204 {
		t.Fatal(status)
	}
	if status, _ = request("GET", "sessions", "", raw); status != 401 {
		t.Fatal("revoked session accepted", status)
	}
}

func TestAUTH03BrowserRegistrationAndRevocation(t *testing.T) {
	f := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	var verification, emailChange string
	s, err := New(Options{DB: f.DB, Cost: 10, RegistrationEnabled: true, NotifyExistingAccount: func(context.Context, User) error { return nil }, VerificationSigner: signer, DeliverVerification: func(_ context.Context, _ User, raw string) error { verification = raw; return nil }, DeliverEmailChange: func(_ context.Context, _ User, _ string, raw string) error { emailChange = raw; return nil }, NotifyOldEmail: func(context.Context, User, string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Browser(security.NewSessions(memstore.New(), false))
	if err != nil {
		t.Fatal(err)
	}
	app, err := b.HTMLApp(Pages{PostLoginURL: "/dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	settings := apptest.Settings()
	settings.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(settings, []cicadel.App{app})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: host, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err = host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	server := httptest.NewServer(host)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	request := func(method, path string, form url.Values) (int, string, string) {
		t.Helper()
		var reader io.Reader
		if form != nil {
			reader = strings.NewReader(form.Encode())
		}
		r, _ := http.NewRequest(method, server.URL+path, reader)
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		response, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body), response.Header.Get("Location")
	}
	csrf := func(path string) string {
		t.Helper()
		status, body, _ := request("GET", path, nil)
		if status != 200 {
			t.Fatal(status, body)
		}
		match := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`).FindStringSubmatch(body)
		if len(match) != 2 {
			t.Fatal(body)
		}
		return match[1]
	}
	if status, _, _ := request("POST", "/accounts/register", url.Values{"email": {"alice@example.com"}, "password": {"initial-password"}, "confirm_password": {"initial-password"}}); status != 403 {
		t.Fatal("missing CSRF accepted", status)
	}
	code := csrf("/accounts/register")
	if status, body, _ := request("POST", "/accounts/register", url.Values{"csrf_token": {code}, "email": {"invalid"}, "password": {"initial-password"}, "confirm_password": {"initial-password"}}); status != 422 || !strings.Contains(body, `aria-invalid="true"`) || !strings.Contains(body, `id="email-error"`) {
		t.Fatal("email field error", status, body)
	}
	if status, body, _ := request("POST", "/accounts/register", url.Values{"csrf_token": {code}, "email": {"alice@example.com"}, "password": {"short"}, "confirm_password": {"short"}}); status != 422 || !strings.Contains(body, `id="password-error"`) {
		t.Fatal("password field error", status, body)
	}
	if status, _, _ := request("POST", "/accounts/register", url.Values{"csrf_token": {code}, "email": {"alice@example.com"}, "password": {"initial-password"}, "confirm_password": {"initial-password"}}); status != 200 || verification == "" {
		t.Fatal("registration", status)
	}
	previous := verification
	code = csrf("/accounts/resend-verification")
	if status, _, _ := request("POST", "/accounts/resend-verification", url.Values{"csrf_token": {code}, "email": {"alice@example.com"}}); status != 200 || verification == previous {
		t.Fatal("resend", status)
	}
	code = csrf("/accounts/verify?token=" + url.QueryEscape(previous))
	if status, _, _ := request("POST", "/accounts/verify", url.Values{"csrf_token": {code}, "token": {previous}, "password": {"initial-password"}}); status != 422 {
		t.Fatal("replaced link accepted", status)
	}
	code = csrf("/accounts/verify?token=" + url.QueryEscape(verification))
	if status, _, _ := request("POST", "/accounts/verify", url.Values{"csrf_token": {code}, "token": {verification}, "password": {"initial-password"}}); status != 303 {
		t.Fatal("verification", status)
	}
	code = csrf("/accounts/login")
	if status, _, location := request("POST", "/accounts/login", url.Values{"csrf_token": {code}, "username": {"alice@example.com"}, "password": {"initial-password"}}); status != 303 || location != "/dashboard" {
		t.Fatal("login", status, location)
	}
	code = csrf("/accounts/change-email")
	if status, _, _ := request("POST", "/accounts/change-email", url.Values{"csrf_token": {code}, "email": {"new@example.com"}}); status != 200 || emailChange == "" {
		t.Fatal("email change", status)
	}
	code = csrf("/accounts/confirm-email?token=" + url.QueryEscape(emailChange))
	if status, _, _ := request("POST", "/accounts/confirm-email", url.Values{"csrf_token": {code}, "token": {emailChange}}); status != 303 {
		t.Fatal("email confirmation", status)
	}
	status, body, _ := request("GET", "/accounts", nil)
	if status != 200 {
		t.Fatal(status)
	}
	match := regexp.MustCompile(`name="session_id" value="([a-f0-9]{64})"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("session action missing", body)
	}
	code = csrf("/accounts")
	if status, _, location := request("POST", "/accounts/revoke-session", url.Values{"csrf_token": {code}, "session_id": {match[1]}}); status != 303 || location != "/accounts/login" {
		t.Fatal("revoke", status, location)
	}
}

func TestAUTH03RegistrationVerification(t *testing.T) {
	f := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	s, err := New(Options{DB: f.DB, Cost: 10, RegistrationEnabled: true, NotifyExistingAccount: func(context.Context, User) error { return nil }, VerificationSigner: signer, DeliverVerification: func(_ context.Context, _ User, raw string) error { sent = append(sent, raw); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App()})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Register(t.Context(), "Alice@Example.COM", "initial-password"); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatal("verification not delivered")
	}
	if _, err = s.Login(t.Context(), "alice@example.com", "initial-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("unverified login: %v", err)
	}
	if err = s.ResendVerification(t.Context(), "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 {
		t.Fatal("resend not delivered")
	}
	if err = s.VerifyEmail(t.Context(), sent[0], "initial-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("replaced token accepted: %v", err)
	}
	if err = s.VerifyEmail(t.Context(), sent[1], "initial-password"); err != nil {
		t.Fatal(err)
	}
	if err = s.VerifyEmail(t.Context(), sent[1], "initial-password"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("reused token accepted: %v", err)
	}
	if _, err = s.Login(t.Context(), "alice@example.com", "initial-password"); err != nil {
		t.Fatal(err)
	}
}

func TestAUTH03EmailChange(t *testing.T) {
	f := postgres.New(t)
	keys, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := keys.Signer("accounts:verify-email")
	if err != nil {
		t.Fatal(err)
	}
	var challenge, newAddress, notice string
	s, err := New(Options{DB: f.DB, Cost: 10, VerificationSigner: signer, DeliverEmailChange: func(_ context.Context, _ User, email, raw string) error {
		newAddress, challenge = email, raw
		return nil
	}, NotifyOldEmail: func(_ context.Context, u User, _ string) error { notice = u.Email; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App()})
	if err != nil {
		t.Fatal(err)
	}
	if err = (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(t.Context(), UserInput{Username: "alice@example.com", Email: "alice@example.com", Password: "initial-password"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.Login(t.Context(), u.Username, "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RequestEmailChange(t.Context(), raw, "New@Example.com"); err != nil {
		t.Fatal(err)
	}
	if newAddress != "new@example.com" || notice != "alice@example.com" {
		t.Fatal("delivery addresses", newAddress, notice)
	}
	if err = s.ConfirmEmailChange(t.Context(), challenge); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmEmailChange(t.Context(), challenge); !errors.Is(err, ErrCredentials) {
		t.Fatalf("reused link: %v", err)
	}
	var got struct{ Email, Username string }
	if err = f.DB.Raw("SELECT email,username FROM accounts_users WHERE id=?", u.ID).Scan(&got).Error; err != nil || got.Email != "new@example.com" || got.Username != "new@example.com" {
		t.Fatal(got, err)
	}
}
