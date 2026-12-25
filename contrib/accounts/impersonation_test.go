package accounts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestStaffSuperuserAndImpersonation(t *testing.T) {
	fixture := postgres.New(t)
	s, err := New(Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	seen := &journal{}
	audit := cicadel.App{Name: "audit", DependsOn: []string{"accounts"}, Subscriptions: []events.Subscription{
		ImpersonationStarted.Handle(func(_ context.Context, e ImpersonationEvent) error {
			seen.add("started:" + e.Impersonation.ActorUsername + ">" + e.Impersonation.TargetUsername)
			return nil
		}),
		ImpersonationEnded.Handle(func(_ context.Context, e ImpersonationEvent) error {
			seen.add("ended:" + e.Impersonation.TargetUsername)
			return nil
		}),
	}}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{s.App(), audit})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: app, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	ctx := app.Context(t.Context())
	root, _ := s.Create(ctx, "root", "root-password-1")
	alice, _ := s.Create(ctx, "alice", "alice-password-1")
	other, _ := s.Create(ctx, "other-admin", "other-password-1")

	// Flags default off; staff grants nothing, superuser grants every permission.
	if root.Staff || root.Superuser {
		t.Fatalf("new user flags %+v", root)
	}
	if err := s.SetStaff(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasPermission(ctx, alice.ID, "notes.delete"); ok {
		t.Fatal("staff granted a permission")
	}
	for _, id := range []int64{root.ID, other.ID} {
		if err := s.SetSuperuser(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.HasPermission(ctx, root.ID, "notes.delete"); !ok || err != nil {
		t.Fatalf("superuser permission = %v, %v", ok, err)
	}
	if err := s.SetStaff(ctx, 999999, true); err == nil {
		t.Fatal("flag set on a missing user")
	}

	// Who may impersonate whom.
	if _, _, err := s.Impersonate(ctx, alice.ID, root.ID, "check"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-superuser impersonation = %v", err)
	}
	for _, target := range []int64{root.ID, other.ID, 999999} {
		if _, _, err := s.Impersonate(ctx, root.ID, target, "check"); !errors.Is(err, ErrImpersonationTarget) {
			t.Fatalf("impersonate %d = %v", target, err)
		}
	}
	if _, _, err := s.Impersonate(ctx, root.ID, alice.ID, "  "); err == nil {
		t.Fatal("impersonation without a reason")
	}

	raw, record, err := s.Impersonate(ctx, root.ID, alice.ID, "ticket 42: invoice page broken")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := s.Current(ctx, raw); err != nil || u.ID != alice.ID {
		t.Fatalf("impersonation session = %+v, %v", u, err)
	}
	// Removing superuser ends the impersonation at once.
	if err := s.SetSuperuser(ctx, root.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(ctx, raw); !errors.Is(err, ErrCredentials) {
		t.Fatalf("session survived losing superuser: %v", err)
	}
	_ = s.SetSuperuser(ctx, root.ID, true)

	// Logging out of the impersonation session ends it; disabling the actor ends another.
	raw2, _, err := s.Impersonate(ctx, root.ID, alice.ID, "second look")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(ctx, raw2); err != nil {
		t.Fatal(err)
	}
	raw3, _, err := s.Impersonate(ctx, root.ID, alice.ID, "third look")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetActive(ctx, root.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(ctx, raw3); !errors.Is(err, ErrCredentials) {
		t.Fatalf("session survived disabling the actor: %v", err)
	}

	log, err := s.Impersonations(ctx, alice.ID, 10)
	if err != nil || len(log) != 3 {
		t.Fatalf("audit = %+v, %v", log, err)
	}
	for _, entry := range log {
		if entry.Ended == nil || entry.ActorUsername != "root" || entry.TargetUsername != "alice" {
			t.Fatalf("audit entry %+v", entry)
		}
	}
	if log[2].ID != record.ID || log[2].Reason != "ticket 42: invoice page broken" {
		t.Fatalf("oldest entry %+v", log[2])
	}
	// The audit trail survives deleting both users.
	if err := fixture.DB.Exec("DELETE FROM accounts_users WHERE id IN (?,?)", root.ID, alice.ID).Error; err != nil {
		t.Fatal(err)
	}
	if all, err := s.Impersonations(ctx, 0, 0); err != nil || len(all) != 3 {
		t.Fatalf("audit after delete = %d, %v", len(all), err)
	}
	want := []string{"started:root>alice", "ended:alice", "started:root>alice", "ended:alice", "started:root>alice", "ended:alice"}
	if got := seen.list(); got != strings.Join(want, ",") {
		t.Fatalf("events %v", got)
	}
}

func TestBrowserImpersonationRoundTrip(t *testing.T) {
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
	// The application's own back office starts impersonations.
	admin := cicadel.App{Name: "backoffice", Middleware: []cicadel.Middleware{browser.Middleware}, Routes: []urls.Route{
		urls.Path("POST", "/backoffice/users/{id}/impersonate", "backoffice:impersonate", func(w http.ResponseWriter, r *http.Request) {
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", 400)
				return
			}
			switch err := browser.Impersonate(r.Context(), id, r.PostForm.Get("reason")); {
			case errors.Is(err, ErrForbidden):
				http.Error(w, "forbidden", 403)
			case err != nil:
				http.Error(w, err.Error(), 400)
			default:
				http.Redirect(w, r, "/accounts", http.StatusSeeOther)
			}
		}),
		urls.Path("GET", "/backoffice/whoami", "backoffice:whoami", func(w http.ResponseWriter, r *http.Request) {
			u, _ := UserFromContext(r.Context())
			a, _ := ImpersonatorFromContext(r.Context())
			_, _ = io.WriteString(w, u.Username+"|"+a.Username)
		}),
	}}
	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(s, []cicadel.App{auth, admin})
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
	ctx := host.Context(t.Context())
	root, _ := service.Create(ctx, "root", "root-password-1")
	alice, _ := service.Create(ctx, "alice", "alice-password-1")
	if err := service.SetSuperuser(ctx, root.ID, true); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(host)
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	do := func(method, path string, values url.Values) (int, string) {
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
		return res.StatusCode, string(data)
	}
	token := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`)
	csrf := func(path string) string {
		t.Helper()
		_, body := do("GET", path, nil)
		m := token.FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatal(body)
		}
		return m[1]
	}
	if status, _ := do("POST", "/accounts/login", url.Values{"csrf_token": {csrf("/accounts/login")}, "username": {"root"}, "password": {"root-password-1"}}); status != http.StatusSeeOther {
		t.Fatalf("login = %d", status)
	}
	before := csrf("/accounts")
	if status, body := do("POST", "/backoffice/users/"+strconv.FormatInt(alice.ID, 10)+"/impersonate", url.Values{"csrf_token": {before}, "reason": {"support ticket"}}); status != http.StatusSeeOther {
		t.Fatalf("impersonate = %d %s", status, body)
	}
	if _, body := do("GET", "/backoffice/whoami", nil); body != "alice|root" {
		t.Fatalf("whoami = %q", body)
	}
	_, page := do("GET", "/accounts", nil)
	if !strings.Contains(page, "root is signed in as alice") || !strings.Contains(page, "Stop impersonating") {
		t.Fatalf("account page lacks the impersonation notice:\n%s", page)
	}
	during := token.FindStringSubmatch(page)[1]
	if during == before {
		t.Fatal("CSRF token did not rotate when impersonation started")
	}
	// Impersonating again from inside an impersonation is refused.
	if status, _ := do("POST", "/backoffice/users/"+strconv.FormatInt(alice.ID, 10)+"/impersonate", url.Values{"csrf_token": {during}, "reason": {"nested"}}); status != 403 {
		t.Fatalf("nested impersonation = %d", status)
	}
	if status, _ := do("POST", "/accounts/impersonate/stop", url.Values{"csrf_token": {during}}); status != http.StatusSeeOther {
		t.Fatalf("stop = %d", status)
	}
	if _, body := do("GET", "/backoffice/whoami", nil); body != "root|" {
		t.Fatalf("after stop whoami = %q", body)
	}
	log, _ := service.Impersonations(ctx, alice.ID, 10)
	if len(log) != 1 || log[0].Ended == nil || log[0].Reason != "support ticket" {
		t.Fatalf("audit %+v", log)
	}

	// Signing out during an impersonation ends both sessions.
	if status, _ := do("POST", "/backoffice/users/"+strconv.FormatInt(alice.ID, 10)+"/impersonate", url.Values{"csrf_token": {csrf("/accounts")}, "reason": {"again"}}); status != http.StatusSeeOther {
		t.Fatal("second impersonation failed")
	}
	if status, _ := do("POST", "/accounts/logout", url.Values{"csrf_token": {csrf("/accounts")}}); status != http.StatusSeeOther {
		t.Fatalf("logout = %d", status)
	}
	if _, body := do("GET", "/backoffice/whoami", nil); body != "|" {
		t.Fatalf("after logout whoami = %q", body)
	}
	var sessions int64
	fixture.DB.Raw("SELECT count(*) FROM accounts_sessions").Scan(&sessions)
	if sessions != 0 {
		t.Fatalf("%d sessions left after logout", sessions)
	}
}
