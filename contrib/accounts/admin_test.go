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
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type adminNote struct {
	ID   int64
	Body string
}

func (adminNote) TableName() string { return "admin_notes" }

// TestAdminStaffThroughBrowserSessions signs real users in over HTTP and uses
// the admin site with AdminStaff: staff flag, group grants, superusers, login
// redirects, CSRF and impersonation in the admin log.
func TestAdminStaffThroughBrowserSessions(t *testing.T) {
	fixture := postgres.New(t)
	if err := fixture.DB.Exec(`CREATE TABLE admin_notes(id bigserial PRIMARY KEY, body text NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	service, err := New(Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := browser.HTMLApp(Pages{})
	if err != nil {
		t.Fatal(err)
	}
	site, err := admin.NewSite(admin.SiteConfig{DB: fixture.DB, Staff: AdminStaff(service), CSRFToken: sessions.CSRFToken,
		Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Register(site, admin.Config[adminNote]{Slug: "notes", Title: "Notes", Fields: []admin.Field{{Name: "Body", Required: true}}, Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }}); err != nil {
		t.Fatal(err)
	}
	s := apptest.Settings()
	s.AllowedHosts = []string{"127.0.0.1"}
	// The application's back office starts impersonations.
	backoffice := cicadel.App{Name: "backoffice", Middleware: []cicadel.Middleware{browser.Middleware}, Routes: []urls.Route{
		urls.Path("POST", "/backoffice/users/{id}/impersonate", "backoffice:impersonate", func(w http.ResponseWriter, r *http.Request) {
			id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err := browser.Impersonate(r.Context(), id, "support ticket"); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			http.Redirect(w, r, "/admin/", http.StatusSeeOther)
		}),
	}}
	host, err := cicadel.New(s, []cicadel.App{auth, site.App(), backoffice})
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
	alice, _ := service.Create(ctx, "alice", "alice-password-1") // staff editor
	bob, _ := service.Create(ctx, "bob", "bob-password-11")      // not staff
	root, _ := service.Create(ctx, "root", "root-password-1")    // superuser
	carol, _ := service.Create(ctx, "carol", "carol-password-1") // staff, no grants
	for _, id := range []int64{alice.ID, carol.ID} {
		if err := service.SetStaff(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.SetSuperuser(ctx, root.ID, true); err != nil {
		t.Fatal(err)
	}
	editors, err := service.CreateGroup(ctx, "editors")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{admin.Permission("notes", admin.Create), admin.Permission("notes", admin.Update)} {
		if err := service.Grant(ctx, editors, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.AddMember(ctx, editors, alice.ID); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(host)
	defer server.Close()
	token := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`)
	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		// server.Client() is shared; each user needs its own cookie jar.
		return &http.Client{Transport: server.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	do := func(c *http.Client, method, path string, values url.Values) (int, string, http.Header) {
		t.Helper()
		var body io.Reader
		if values != nil {
			body = strings.NewReader(values.Encode())
		}
		r, _ := http.NewRequest(method, server.URL+path, body)
		if values != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		res, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data), res.Header
	}
	csrf := func(c *http.Client, path string) string {
		t.Helper()
		_, body, _ := do(c, "GET", path, nil)
		m := token.FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("no CSRF token on %s: %s", path, body)
		}
		return m[1]
	}
	login := func(name, password string) *http.Client {
		t.Helper()
		c := newClient()
		if status, _, _ := do(c, "POST", "/accounts/login", url.Values{"csrf_token": {csrf(c, "/accounts/login")}, "username": {name}, "password": {password}}); status != http.StatusSeeOther {
			t.Fatalf("login %s = %d", name, status)
		}
		return c
	}

	// Anonymous visitors are sent to sign in, then back.
	if status, _, header := do(newClient(), "GET", "/admin/notes/", nil); status != http.StatusSeeOther || header.Get("Location") != "/accounts/login?next=%2Fadmin%2Fnotes%2F" {
		t.Fatalf("anonymous = %d %s", status, header.Get("Location"))
	}
	if status, _, _ := do(login("bob", "bob-password-11"), "GET", "/admin/", nil); status != 403 {
		t.Fatalf("non-staff index = %d", status)
	}
	// A superuser without the staff flag is not staff.
	rootClient := login("root", "root-password-1")
	if status, _, _ := do(rootClient, "GET", "/admin/", nil); status != 403 {
		t.Fatalf("superuser without staff = %d", status)
	}
	carolClient := login("carol", "carol-password-1")
	if status, body, _ := do(carolClient, "GET", "/admin/", nil); status != 200 || strings.Contains(body, "/admin/notes/") {
		t.Fatalf("carol index = %d %s", status, body)
	}
	if status, _, _ := do(carolClient, "GET", "/admin/notes/", nil); status != 403 {
		t.Fatalf("carol list = %d", status)
	}

	aliceClient := login("alice", "alice-password-1")
	if status, body, _ := do(aliceClient, "GET", "/admin/", nil); status != 200 || !strings.Contains(body, `<a href="/admin/notes/">Notes</a>`) {
		t.Fatalf("alice index = %d %s", status, body)
	}
	// Unsafe requests need the session's CSRF token.
	if status, _, _ := do(aliceClient, "POST", "/admin/notes/new", url.Values{"Body": {"forged"}}); status != 403 {
		t.Fatalf("POST without CSRF = %d", status)
	}
	form := csrf(aliceClient, "/admin/notes/new")
	if status, body, _ := do(aliceClient, "POST", "/admin/notes/new", url.Values{"csrf_token": {form}, "Body": {"hello"}}); status != http.StatusSeeOther {
		t.Fatalf("create = %d %s", status, body)
	}
	var created adminNote
	if err := fixture.DB.Where("body = ?", "hello").First(&created).Error; err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(created.ID, 10)
	// alice may edit but not delete.
	if status, _, _ := do(aliceClient, "POST", "/admin/notes/"+id+"/delete", url.Values{"csrf_token": {csrf(aliceClient, "/admin/notes/"+id)}}); status != 403 {
		t.Fatalf("delete without permission = %d", status)
	}

	edit := func(c *http.Client, body string) int {
		t.Helper()
		status, _, _ := do(c, "POST", "/admin/notes/"+id, url.Values{"csrf_token": {csrf(c, "/admin/notes/"+id)}, "Body": {body}})
		return status
	}
	if status := edit(aliceClient, "edited"); status != http.StatusSeeOther {
		t.Fatalf("update = %d", status)
	}
	// A superuser impersonating alice edits as alice; the log names both.
	if status, body, _ := do(rootClient, "POST", "/backoffice/users/"+strconv.FormatInt(alice.ID, 10)+"/impersonate", url.Values{"csrf_token": {csrf(rootClient, "/accounts")}}); status != http.StatusSeeOther {
		t.Fatalf("impersonate = %d %s", status, body)
	}
	if status := edit(rootClient, "fixed for alice"); status != http.StatusSeeOther {
		t.Fatalf("impersonated update = %d", status)
	}
	entries, err := site.Log().Entries(ctx, fixture.DB, admin.LogQuery{Slugs: []string{"notes"}, Key: created.ID})
	if err != nil || len(entries) != 3 {
		t.Fatalf("entries %+v %v", entries, err)
	}
	if e := entries[0]; e.Actor.ID != alice.ID || e.Actor.Impersonator != "root" || e.Actor.ImpersonatorID != root.ID || e.Label != "fixed for alice" {
		t.Fatalf("impersonated entry %+v", e)
	}
	if e := entries[1]; e.Action != admin.Update || e.Actor.Name != "alice" || e.Actor.Impersonator != "" || e.Label != "edited" {
		t.Fatalf("update entry %+v", e)
	}
	if e := entries[2]; e.Action != admin.Create || e.Actor.ID != alice.ID {
		t.Fatalf("create entry %+v", e)
	}
	_, history, _ := do(aliceClient, "GET", "/admin/notes/"+id+"/history", nil)
	if !strings.Contains(history, "<td>Changed</td>") || !strings.Contains(history, "<td>alice</td>") {
		t.Fatalf("history %s", history)
	}

	// Losing the staff flag or being disabled ends admin access at once.
	if err := service.SetStaff(ctx, alice.ID, false); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := do(aliceClient, "GET", "/admin/notes/", nil); status != 403 {
		t.Fatalf("former staff = %d", status)
	}
	if err := service.SetStaff(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := service.SetActive(ctx, alice.ID, false); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := do(aliceClient, "GET", "/admin/notes/", nil); status == 200 {
		t.Fatalf("disabled user = %d", status)
	}
	if ok, _ := AdminStaff(service).HasPermission(ctx, admin.Member{ID: bob.ID}, admin.Permission("notes", admin.Update)); ok {
		t.Fatal("bob holds an ungranted permission")
	}
}

type adminSuite struct {
	t        *testing.T
	db       *gorm.DB
	service  *Service
	browser  *Browser
	site     *admin.Site
	host     *cicadel.Application
	server   *httptest.Server
	ctx      context.Context
	mu       sync.Mutex
	created  []string
	changed  []int64
	ended    []int64
	recovery map[string]string
}

func newAdminSuite(t *testing.T, policy Policy) *adminSuite {
	t.Helper()
	fixture := postgres.New(t)
	if err := fixture.DB.Exec(`CREATE TABLE admin_notes(id bigserial PRIMARY KEY, body text NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	s := &adminSuite{t: t, db: fixture.DB, recovery: map[string]string{}}
	service, err := New(Options{
		DB:     fixture.DB,
		Cost:   10,
		Policy: policy,
		DeliverRecovery: func(_ context.Context, u User, tok string) error {
			s.mu.Lock()
			s.recovery[u.Username] = tok
			s.mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.New(), false)
	browser, err := service.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := browser.HTMLApp(Pages{})
	if err != nil {
		t.Fatal(err)
	}
	site, err := admin.NewSite(admin.SiteConfig{
		DB:         fixture.DB,
		Staff:      AdminStaff(service),
		CSRFToken:  sessions.CSRFToken,
		Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterAdmin(site, service); err != nil {
		t.Fatal(err)
	}
	if err := admin.Register(site, admin.Config[adminNote]{
		Slug:   "notes",
		Title:  "Notes",
		Fields: []admin.Field{{Name: "Body", Required: true}},
		Scope:  func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err != nil {
		t.Fatal(err)
	}
	observer := cicadel.App{
		Name:       "observer",
		Middleware: []cicadel.Middleware{browser.Middleware},
		Subscriptions: []events.Subscription{
			UserCreated.Handle(func(_ context.Context, e UserCreation) error {
				s.mu.Lock()
				s.created = append(s.created, e.User.Username)
				s.mu.Unlock()
				return nil
			}),
			PasswordChanged.Handle(func(_ context.Context, e PasswordChange) error {
				s.mu.Lock()
				s.changed = append(s.changed, e.UserID)
				s.mu.Unlock()
				return nil
			}),
			ImpersonationEnded.Handle(func(_ context.Context, e ImpersonationEvent) error {
				s.mu.Lock()
				s.ended = append(s.ended, e.Impersonation.ID)
				s.mu.Unlock()
				return nil
			}),
		},
		Routes: []urls.Route{
			urls.Path("POST", "/backoffice/users/{id}/impersonate", "backoffice:impersonate", func(w http.ResponseWriter, r *http.Request) {
				id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
				if err := browser.Impersonate(r.Context(), id, "support ticket"); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				http.Redirect(w, r, "/admin/", http.StatusSeeOther)
			}),
		},
	}
	cfg := apptest.Settings()
	cfg.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(cfg, []cicadel.App{auth, site.App(), observer})
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: host, DB: fixture.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	server := httptest.NewServer(host)
	t.Cleanup(server.Close)
	s.service, s.browser, s.site, s.host, s.server, s.ctx = service, browser, site, host, server, host.Context(t.Context())
	return s
}

func (s *adminSuite) newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Transport:     s.server.Client().Transport,
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (s *adminSuite) do(c *http.Client, method, path string, values url.Values) (int, string, http.Header) {
	s.t.Helper()
	var body io.Reader
	if values != nil {
		body = strings.NewReader(values.Encode())
	}
	r, _ := http.NewRequest(method, s.server.URL+path, body)
	if values != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data), res.Header
}

var adminCSRFPattern = regexp.MustCompile(`name="csrf_token" value="([a-f0-9]+)"`)

func (s *adminSuite) csrf(c *http.Client, path string) string {
	s.t.Helper()
	status, body, _ := s.do(c, "GET", path, nil)
	if status != 200 {
		s.t.Fatalf("GET %s = %d: %s", path, status, body)
	}
	m := adminCSRFPattern.FindStringSubmatch(body)
	if len(m) != 2 {
		s.t.Fatalf("no CSRF token on %s: %s", path, body)
	}
	return m[1]
}

func (s *adminSuite) login(username, password string) *http.Client {
	s.t.Helper()
	c := s.newClient()
	status, body, _ := s.do(c, "POST", "/accounts/login", url.Values{
		"csrf_token": {s.csrf(c, "/accounts/login")},
		"username":   {username},
		"password":   {password},
	})
	if status != http.StatusSeeOther {
		s.t.Fatalf("login %s = %d %s", username, status, body)
	}
	return c
}

func (s *adminSuite) makeUser(username, password string, staff, superuser bool) User {
	s.t.Helper()
	u, err := s.service.Create(s.ctx, username, password)
	if err != nil {
		s.t.Fatal(err)
	}
	if staff {
		if err := s.service.SetStaff(s.ctx, u.ID, true); err != nil {
			s.t.Fatal(err)
		}
		u.Staff = true
	}
	if superuser {
		if err := s.service.SetSuperuser(s.ctx, u.ID, true); err != nil {
			s.t.Fatal(err)
		}
		u.Superuser = true
	}
	return u
}

func TestRegisterAdminValidation(t *testing.T) {
	fixture := postgres.New(t)
	service, err := New(Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	site, err := admin.NewSite(admin.SiteConfig{DB: fixture.DB, Staff: AdminStaff(service), CSRFToken: func(context.Context) string { return "tok" }})
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterAdmin(nil, service); err == nil {
		t.Fatal("nil site accepted")
	}
	if err := RegisterAdmin(site, nil); err == nil {
		t.Fatal("nil service accepted")
	}
	if err := RegisterAdmin(site, service); err != nil {
		t.Fatal(err)
	}
	if err := RegisterAdmin(site, service); err == nil {
		t.Fatal("duplicate RegisterAdmin accepted")
	}
}

func TestUsersAdminCreateEditPasswordAndGroups(t *testing.T) {
	policy := func(_ context.Context, pw string) error {
		if strings.Contains(pw, "banned") {
			return errors.New("contains banned word")
		}
		return nil
	}
	s := newAdminSuite(t, policy)
	s.makeUser("root", "root-password-1", true, true)
	// Clear creation event from setup user.
	s.mu.Lock()
	s.created = nil
	s.mu.Unlock()

	groupID, err := s.service.CreateGroup(s.ctx, "<b>editors</b>")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.service.Grant(s.ctx, groupID, admin.Permission("notes", admin.View)); err != nil {
		t.Fatal(err)
	}
	root := s.login("root", "root-password-1")

	// Index lists Users and Groups.
	status, indexBody, _ := s.do(root, "GET", "/admin/", nil)
	if status != 200 || !strings.Contains(indexBody, `href="/admin/users/"`) || !strings.Contains(indexBody, `href="/admin/groups/"`) {
		t.Fatalf("index = %d %s", status, indexBody)
	}

	// Create validation errors roll back completely and never echo passwords.
	for _, tc := range []struct {
		name     string
		values   url.Values
		wantText string
	}{
		{
			name:     "missing password",
			values:   url.Values{"Username": {"alice"}, "Active": {"on"}},
			wantText: "This field is required.",
		},
		{
			name:     "mismatched confirmation",
			values:   url.Values{"Username": {"alice"}, "Active": {"on"}, "password": {"secret-password-1"}, "confirm_password": {"secret-password-2"}},
			wantText: "Passwords do not match.",
		},
		{
			name:     "short password",
			values:   url.Values{"Username": {"alice"}, "Active": {"on"}, "password": {"too-short"}, "confirm_password": {"too-short"}},
			wantText: "Password must contain 12–72 bytes.",
		},
		{
			name:     "policy rejected",
			values:   url.Values{"Username": {"alice"}, "Active": {"on"}, "password": {"this-is-banned-pw"}, "confirm_password": {"this-is-banned-pw"}},
			wantText: "Password does not meet the password policy.",
		},
		{
			name:     "unknown group id",
			values:   url.Values{"Username": {"alice"}, "Active": {"on"}, "password": {"alice-password-1"}, "confirm_password": {"alice-password-1"}, "groups_present": {"1"}, "groups": {"999999"}},
			wantText: "One or more selected groups are no longer available.",
		},
		{
			name:     "duplicate username",
			values:   url.Values{"Username": {"root"}, "Active": {"on"}, "password": {"alice-password-1"}, "confirm_password": {"alice-password-1"}},
			wantText: "Correct the invalid fields.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vals := url.Values{"csrf_token": {s.csrf(root, "/admin/users/new")}}
			for k, v := range tc.values {
				vals[k] = v
			}
			st, body, _ := s.do(root, "POST", "/admin/users/new", vals)
			if st != 422 || !strings.Contains(body, tc.wantText) {
				t.Fatalf("status=%d want 422 with %q:\n%s", st, tc.wantText, body)
			}
			if pw := tc.values.Get("password"); pw != "" && strings.Contains(body, pw) {
				t.Fatalf("submitted password echoed in HTML")
			}
			var count int64
			s.db.Model(&User{}).Where("username = ?", "alice").Count(&count)
			if count != 0 {
				t.Fatal("failed create left a user row")
			}
		})
	}
	if len(s.created) != 0 {
		t.Fatalf("failed creates emitted UserCreated: %v", s.created)
	}
	if entries, _ := s.site.Log().Entries(s.ctx, s.db, admin.LogQuery{}); len(entries) != 0 {
		t.Fatalf("failed creates logged entries: %+v", entries)
	}

	// Create page escapes group names.
	_, newPage, _ := s.do(root, "GET", "/admin/users/new", nil)
	if !strings.Contains(newPage, "&lt;b&gt;editors&lt;/b&gt;") || strings.Contains(newPage, "<b>editors</b>") {
		t.Fatalf("group name not escaped: %s", newPage)
	}

	// Create alice with active + staff + group membership.
	status, body, _ := s.do(root, "POST", "/admin/users/new", url.Values{
		"csrf_token":       {s.csrf(root, "/admin/users/new")},
		"Username":         {"alice"},
		"Active":           {"on"},
		"Staff":            {"on"},
		"password":         {"alice-password-1"},
		"confirm_password": {"alice-password-1"},
		"groups_present":   {"1"},
		"groups":           {strconv.FormatInt(groupID, 10)},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("create alice = %d %s", status, body)
	}
	if !slices.Equal(s.created, []string{"alice"}) {
		t.Fatalf("UserCreated = %v", s.created)
	}
	var alice User
	if err := s.db.Where("username = ?", "alice").First(&alice).Error; err != nil {
		t.Fatal(err)
	}
	// Alice can sign in with her password and already holds her group's permission.
	aliceClient := s.login("alice", "alice-password-1")
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != 200 {
		t.Fatalf("alice notes list = %d", st)
	}
	aliceBearer, err := s.service.Login(s.ctx, "alice", "alice-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.service.RequestRecovery(s.ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	recoveryTok := s.recovery["alice"]
	if recoveryTok == "" {
		t.Fatal("missing recovery token")
	}

	// PasswordHash never appears in list, edit, or admin_log.
	_, listHTML, _ := s.do(root, "GET", "/admin/users/?q=ali&Staff=true&Active=true&o=-Username", nil)
	if !strings.Contains(listHTML, "alice") || strings.Contains(listHTML, "root") || strings.Contains(listHTML, alice.PasswordHash) || strings.Contains(listHTML, "$2a$") {
		t.Fatalf("users list unexpected or leaked hash: %s", listHTML)
	}
	alicePath := "/admin/users/" + strconv.FormatInt(alice.ID, 10)
	_, editHTML, _ := s.do(root, "GET", alicePath, nil)
	if strings.Contains(editHTML, alice.PasswordHash) || strings.Contains(editHTML, "$2a$") {
		t.Fatalf("edit page leaked password hash")
	}

	// Edit without entering a new password preserves the existing password and sessions, and clears groups with groups_present=1.
	status, body, _ = s.do(root, "POST", alicePath, url.Values{
		"csrf_token":     {s.csrf(root, alicePath)},
		"Username":       {"alice"},
		"Active":         {"on"},
		"Staff":          {"on"},
		"groups_present": {"1"},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("edit clear groups = %d %s", status, body)
	}
	// Group removal revokes the current session and bearer token.
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != http.StatusSeeOther {
		t.Fatalf("alice session after clearing group permissions = %d", st)
	}
	aliceClient = s.login("alice", "alice-password-1")
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != 403 {
		t.Fatalf("alice notes after group removal = %d", st)
	}
	if _, err := s.service.Current(s.ctx, aliceBearer); err == nil {
		t.Fatal("bearer survived group removal")
	}
	aliceBearer, err = s.service.Login(s.ctx, "alice", "alice-password-1")
	if err != nil {
		t.Fatal(err)
	}

	// Invalid new password on edit rolls back and never echoes password.
	status, body, _ = s.do(root, "POST", alicePath, url.Values{
		"csrf_token":       {s.csrf(root, alicePath)},
		"Username":         {"alice-renamed"},
		"Active":           {"on"},
		"Staff":            {"on"},
		"password":         {"bad-pw-only"},
		"confirm_password": {"bad-pw-only"},
	})
	if status != 422 || strings.Contains(body, "bad-pw-only") {
		t.Fatalf("invalid password edit = %d %s", status, body)
	}
	var reloaded User
	s.db.First(&reloaded, alice.ID)
	if reloaded.Username != "alice" {
		t.Fatalf("failed password edit did not roll back username: %s", reloaded.Username)
	}

	// Valid new password on edit revokes bearer + browser sessions + recovery token and emits PasswordChanged.
	status, body, _ = s.do(root, "POST", alicePath, url.Values{
		"csrf_token":       {s.csrf(root, alicePath)},
		"Username":         {"alice"},
		"Active":           {"on"},
		"Staff":            {"on"},
		"password":         {"alice-new-password-2"},
		"confirm_password": {"alice-new-password-2"},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("password reset edit = %d %s", status, body)
	}
	if !slices.Equal(s.changed, []int64{alice.ID}) {
		t.Fatalf("PasswordChanged = %v", s.changed)
	}
	if _, err := s.service.Current(s.ctx, aliceBearer); !errors.Is(err, ErrCredentials) {
		t.Fatalf("old bearer still valid after admin password change: %v", err)
	}
	if st, _, _ := s.do(aliceClient, "GET", "/accounts", nil); st != http.StatusSeeOther {
		t.Fatalf("old browser session still valid after admin password change: %d", st)
	}
	if err := s.service.ResetPassword(s.ctx, recoveryTok, "another-password-3"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("old recovery token still valid after admin password change: %v", err)
	}
	if _, err := s.service.Login(s.ctx, "alice", "alice-new-password-2"); err != nil {
		t.Fatalf("new password failed login: %v", err)
	}
}

func TestUsersAdminSideEffectsMatchService(t *testing.T) {
	s := newAdminSuite(t, nil)
	root := s.makeUser("root", "root-password-1", true, true)
	root2 := s.makeUser("root2", "root2-password-1", true, true)
	alice := s.makeUser("alice", "alice-password-1", true, false)
	bob := s.makeUser("bob", "bob-password-11", false, false)

	rootClient := s.login("root", "root-password-1")
	aliceClient := s.login("alice", "alice-password-1")
	aliceBearer, err := s.service.Login(s.ctx, "alice", "alice-password-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.service.RequestRecovery(s.ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	aliceRecovery := s.recovery["alice"]

	// root2 impersonates alice, and root impersonates bob via service tokens.
	impRoot2AliceTok, impRoot2Alice, err := s.service.Impersonate(s.ctx, root2.ID, alice.ID, "check alice")
	if err != nil {
		t.Fatal(err)
	}

	// 1. SetStaff -> false via admin ends /admin/ access immediately while keeping /accounts session.
	alicePath := "/admin/users/" + strconv.FormatInt(alice.ID, 10)
	if st, body, _ := s.do(rootClient, "POST", alicePath, url.Values{
		"csrf_token": {s.csrf(rootClient, alicePath)},
		"Username":   {"alice"},
		"Active":     {"on"},
	}); st != http.StatusSeeOther {
		t.Fatalf("unset staff = %d %s", st, body)
	}
	if st, _, _ := s.do(aliceClient, "GET", "/admin/", nil); st != 403 {
		t.Fatalf("former staff admin = %d", st)
	}
	if st, _, _ := s.do(aliceClient, "GET", "/accounts", nil); st != 200 {
		t.Fatalf("former staff /accounts = %d", st)
	}

	// 2. SetActive -> false via admin revokes bearer & browser sessions, recovery tokens, and impersonations.
	if st, body, _ := s.do(rootClient, "POST", alicePath, url.Values{
		"csrf_token": {s.csrf(rootClient, alicePath)},
		"Username":   {"alice"},
	}); st != http.StatusSeeOther {
		t.Fatalf("deactivate alice = %d %s", st, body)
	}
	if _, err := s.service.Current(s.ctx, aliceBearer); !errors.Is(err, ErrCredentials) {
		t.Fatalf("alice bearer survived deactivation: %v", err)
	}
	if st, _, _ := s.do(aliceClient, "GET", "/accounts", nil); st != http.StatusSeeOther {
		t.Fatalf("alice browser survived deactivation: %d", st)
	}
	if _, err := s.service.Current(s.ctx, impRoot2AliceTok); !errors.Is(err, ErrCredentials) {
		t.Fatalf("impersonation of alice survived deactivation: %v", err)
	}
	if !slices.Contains(s.ended, impRoot2Alice.ID) {
		t.Fatalf("ImpersonationEnded not emitted for %d: %v", impRoot2Alice.ID, s.ended)
	}
	// Re-enabling alice does NOT revive old bearer session or old recovery token.
	if st, _, _ := s.do(rootClient, "POST", alicePath, url.Values{
		"csrf_token": {s.csrf(rootClient, alicePath)},
		"Username":   {"alice"},
		"Active":     {"on"},
		"Staff":      {"on"},
	}); st != http.StatusSeeOther {
		t.Fatalf("reactivate alice = %d", st)
	}
	if _, err := s.service.Current(s.ctx, aliceBearer); !errors.Is(err, ErrCredentials) {
		t.Fatalf("old bearer revived after reactivation")
	}
	if err := s.service.ResetPassword(s.ctx, aliceRecovery, "revived-password-1"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("old recovery token revived after reactivation: %v", err)
	}

	// 3. SetSuperuser -> false via admin ends root2's impersonation sessions while keeping root2's normal session.
	root2Bearer, err := s.service.Login(s.ctx, "root2", "root2-password-1")
	if err != nil {
		t.Fatal(err)
	}
	impRoot2BobTok, impRoot2Bob, err := s.service.Impersonate(s.ctx, root2.ID, bob.ID, "check bob")
	if err != nil {
		t.Fatal(err)
	}
	root2Path := "/admin/users/" + strconv.FormatInt(root2.ID, 10)
	if st, body, _ := s.do(rootClient, "POST", root2Path, url.Values{
		"csrf_token": {s.csrf(rootClient, root2Path)},
		"Username":   {"root2"},
		"Active":     {"on"},
		"Staff":      {"on"},
	}); st != http.StatusSeeOther {
		t.Fatalf("remove superuser = %d %s", st, body)
	}
	if _, err := s.service.Current(s.ctx, impRoot2BobTok); !errors.Is(err, ErrCredentials) {
		t.Fatalf("impersonation survived removing actor superuser: %v", err)
	}
	if !slices.Contains(s.ended, impRoot2Bob.ID) {
		t.Fatalf("ImpersonationEnded not emitted for %d: %v", impRoot2Bob.ID, s.ended)
	}
	if _, err := s.service.Current(s.ctx, root2Bearer); err != nil {
		t.Fatalf("root2 own session revoked when removing superuser: %v", err)
	}

	// 4. Bulk deactivate runs SetActive(false) side effects and refuses self-deactivation with rollback.
	bobBearer, err := s.service.Login(s.ctx, "bob", "bob-password-11")
	if err != nil {
		t.Fatal(err)
	}
	impRootBobTok, impRootBob, err := s.service.Impersonate(s.ctx, root.ID, bob.ID, "bulk test")
	if err != nil {
		t.Fatal(err)
	}
	// Including self rolls back entire batch.
	if st, body, _ := s.do(rootClient, "POST", "/admin/users/actions", url.Values{
		"csrf_token": {s.csrf(rootClient, "/admin/users/")},
		"action":     {"deactivate"},
		"_selected":  {strconv.FormatInt(root.ID, 10), strconv.FormatInt(bob.ID, 10)},
	}); st != 422 || !strings.Contains(body, "cannot deactivate your own account") {
		t.Fatalf("bulk self-deactivate = %d %s", st, body)
	}
	if _, err := s.service.Current(s.ctx, bobBearer); err != nil {
		t.Fatalf("bob session revoked despite rolled-back bulk self-deactivate")
	}
	// Deactivating bob alone works and revokes bob's session and impersonation.
	if st, body, _ := s.do(rootClient, "POST", "/admin/users/actions", url.Values{
		"csrf_token": {s.csrf(rootClient, "/admin/users/")},
		"action":     {"deactivate"},
		"_selected":  {strconv.FormatInt(bob.ID, 10)},
	}); st != http.StatusSeeOther {
		t.Fatalf("bulk deactivate bob = %d %s", st, body)
	}
	if _, err := s.service.Current(s.ctx, bobBearer); !errors.Is(err, ErrCredentials) {
		t.Fatalf("bob bearer survived bulk deactivate")
	}
	if _, err := s.service.Current(s.ctx, impRootBobTok); !errors.Is(err, ErrCredentials) {
		t.Fatalf("impersonation survived bulk deactivate")
	}
	if !slices.Contains(s.ended, impRootBob.ID) {
		t.Fatalf("ImpersonationEnded not emitted on bulk deactivate")
	}
	// Bulk activate reactivates bob.
	if st, body, _ := s.do(rootClient, "POST", "/admin/users/actions", url.Values{
		"csrf_token": {s.csrf(rootClient, "/admin/users/")},
		"action":     {"activate"},
		"_selected":  {strconv.FormatInt(bob.ID, 10)},
	}); st != http.StatusSeeOther {
		t.Fatalf("bulk activate bob = %d %s", st, body)
	}
	var bobAfter User
	s.db.First(&bobAfter, bob.ID)
	if !bobAfter.Active {
		t.Fatal("bob not reactivated")
	}

	// 5. Deleting an impersonating actor or impersonated target ends open impersonations and preserves audit rows.
	if err := s.service.SetSuperuser(s.ctx, root2.ID, true); err != nil {
		t.Fatal(err)
	}
	impDeleteActorTok, impDeleteActor, err := s.service.Impersonate(s.ctx, root2.ID, bob.ID, "actor will be deleted")
	if err != nil {
		t.Fatal(err)
	}
	if st, body, _ := s.do(rootClient, "POST", root2Path+"/delete", url.Values{
		"csrf_token": {s.csrf(rootClient, root2Path)},
	}); st != http.StatusSeeOther {
		t.Fatalf("delete root2 = %d %s", st, body)
	}
	if _, err := s.service.Current(s.ctx, impDeleteActorTok); !errors.Is(err, ErrCredentials) {
		t.Fatalf("target impersonation session survived actor deletion")
	}
	if !slices.Contains(s.ended, impDeleteActor.ID) {
		t.Fatalf("ImpersonationEnded not emitted on actor deletion")
	}
	var auditRow Impersonation
	if err := s.db.First(&auditRow, impDeleteActor.ID).Error; err != nil || auditRow.Ended == nil {
		t.Fatalf("audit row not preserved with ended timestamp: %+v %v", auditRow, err)
	}

	// Bulk delete target ends open impersonation as well.
	impBulkDelTok, impBulkDel, err := s.service.Impersonate(s.ctx, root.ID, bob.ID, "target bulk deleted")
	if err != nil {
		t.Fatal(err)
	}
	if st, body, _ := s.do(rootClient, "POST", "/admin/users/actions", url.Values{
		"csrf_token": {s.csrf(rootClient, "/admin/users/")},
		"action":     {"delete"},
		"_selected":  {strconv.FormatInt(bob.ID, 10)},
	}); st != http.StatusSeeOther {
		t.Fatalf("bulk delete bob = %d %s", st, body)
	}
	if _, err := s.service.Current(s.ctx, impBulkDelTok); !errors.Is(err, ErrCredentials) {
		t.Fatalf("impersonation session survived bulk target deletion")
	}
	if !slices.Contains(s.ended, impBulkDel.ID) {
		t.Fatalf("ImpersonationEnded not emitted on bulk target deletion")
	}
}

func TestUsersAdminPrivilegeBoundaries(t *testing.T) {
	s := newAdminSuite(t, nil)
	root := s.makeUser("root", "root-password-1", true, true)
	alice := s.makeUser("alice", "alice-password-1", true, false)
	bob := s.makeUser("bob", "bob-password-11", false, false)

	userAdmins, err := s.service.CreateGroup(s.ctx, "user-admins")
	if err != nil {
		t.Fatal(err)
	}
	for _, act := range []admin.Action{admin.View, admin.Create, admin.Update, admin.Delete} {
		if err := s.service.Grant(s.ctx, userAdmins, admin.Permission("users", act)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.service.AddMember(s.ctx, userAdmins, alice.ID); err != nil {
		t.Fatal(err)
	}

	aliceClient := s.login("alice", "alice-password-1")
	rootClient := s.login("root", "root-password-1")

	rootPath := "/admin/users/" + strconv.FormatInt(root.ID, 10)
	alicePath := "/admin/users/" + strconv.FormatInt(alice.ID, 10)
	bobPath := "/admin/users/" + strconv.FormatInt(bob.ID, 10)

	// Non-superuser cannot create a superuser.
	if st, _, _ := s.do(aliceClient, "POST", "/admin/users/new", url.Values{
		"csrf_token":       {s.csrf(aliceClient, "/admin/users/new")},
		"Username":         {"evil"},
		"Active":           {"on"},
		"Staff":            {"on"},
		"Superuser":        {"on"},
		"password":         {"evil-password-11"},
		"confirm_password": {"evil-password-11"},
	}); st != 403 {
		t.Fatalf("non-superuser created superuser: %d", st)
	}
	var evilCount int64
	s.db.Model(&User{}).Where("username = ?", "evil").Count(&evilCount)
	if evilCount != 0 {
		t.Fatal("denied superuser creation was not rolled back")
	}

	// Non-superuser cannot view edit form of, update, delete, or bulk-deactivate a superuser.
	if st, _, _ := s.do(aliceClient, "GET", rootPath, nil); st != 403 {
		t.Fatalf("non-superuser GET superuser edit = %d", st)
	}
	if st, _, _ := s.do(aliceClient, "POST", rootPath, url.Values{
		"csrf_token": {s.csrf(aliceClient, bobPath)},
		"Username":   {"pwned"},
		"Active":     {"on"},
	}); st != 403 {
		t.Fatalf("non-superuser POST superuser edit = %d", st)
	}
	if st, _, _ := s.do(aliceClient, "POST", rootPath+"/delete", url.Values{
		"csrf_token": {s.csrf(aliceClient, bobPath)},
	}); st != 403 {
		t.Fatalf("non-superuser deleted superuser = %d", st)
	}
	if st, _, _ := s.do(aliceClient, "POST", "/admin/users/actions", url.Values{
		"csrf_token": {s.csrf(aliceClient, "/admin/users/")},
		"action":     {"deactivate"},
		"_selected":  {strconv.FormatInt(root.ID, 10), strconv.FormatInt(bob.ID, 10)},
	}); st != 403 {
		t.Fatalf("non-superuser bulk-deactivated superuser = %d", st)
	}
	var bobCheck User
	s.db.First(&bobCheck, bob.ID)
	if !bobCheck.Active {
		t.Fatal("denied bulk batch did not roll back bob")
	}

	// Non-superuser cannot promote bob or herself to superuser.
	for _, target := range []struct {
		path, name string
	}{{bobPath, "bob"}, {alicePath, "alice"}} {
		if st, _, _ := s.do(aliceClient, "POST", target.path, url.Values{
			"csrf_token": {s.csrf(aliceClient, target.path)},
			"Username":   {target.name},
			"Active":     {"on"},
			"Staff":      {"on"},
			"Superuser":  {"on"},
		}); st != 403 {
			t.Fatalf("non-superuser promoted %s to superuser: %d", target.name, st)
		}
	}

	// Neither alice nor root can delete themselves (single or bulk).
	if st, _, _ := s.do(aliceClient, "POST", alicePath+"/delete", url.Values{
		"csrf_token": {s.csrf(aliceClient, alicePath)},
	}); st != 403 {
		t.Fatalf("alice deleted herself: %d", st)
	}
	if st, _, _ := s.do(rootClient, "POST", rootPath+"/delete", url.Values{
		"csrf_token": {s.csrf(rootClient, rootPath)},
	}); st != 403 {
		t.Fatalf("root deleted self: %d", st)
	}
	if st, _, _ := s.do(rootClient, "POST", "/admin/users/actions", url.Values{
		"csrf_token": {s.csrf(rootClient, "/admin/users/")},
		"action":     {"delete"},
		"_selected":  {strconv.FormatInt(root.ID, 10)},
	}); st != 403 {
		t.Fatalf("root bulk-deleted self: %d", st)
	}

	// While impersonating alice, root has only alice's privileges and changes record the impersonator.
	if st, body, _ := s.do(rootClient, "POST", "/backoffice/users/"+strconv.FormatInt(alice.ID, 10)+"/impersonate", url.Values{
		"csrf_token": {s.csrf(rootClient, "/accounts")},
	}); st != http.StatusSeeOther {
		t.Fatalf("impersonate = %d %s", st, body)
	}
	if st, _, _ := s.do(rootClient, "POST", bobPath, url.Values{
		"csrf_token": {s.csrf(rootClient, bobPath)},
		"Username":   {"bob"},
		"Active":     {"on"},
		"Superuser":  {"on"},
	}); st != 403 {
		t.Fatalf("impersonated non-superuser escalated bob: %d", st)
	}
	if st, body, _ := s.do(rootClient, "POST", bobPath, url.Values{
		"csrf_token": {s.csrf(rootClient, bobPath)},
		"Username":   {"bob-updated"},
		"Active":     {"on"},
	}); st != http.StatusSeeOther {
		t.Fatalf("impersonated non-superuser normal edit = %d %s", st, body)
	}
	entries, err := s.site.Log().Entries(s.ctx, s.db, admin.LogQuery{Slugs: []string{"users"}, Key: bob.ID})
	if err != nil || len(entries) != 1 || entries[0].Actor.ID != alice.ID || entries[0].Actor.Impersonator != "root" {
		t.Fatalf("impersonated user edit log = %+v %v", entries, err)
	}
}

func TestAUTH04AdminDirectGrants(t *testing.T) {
	s := newAdminSuite(t, nil)
	if err := s.service.SyncPermissions(s.ctx, "notes", []string{"notes_note"}, nil); err != nil {
		t.Fatal(err)
	}
	s.makeUser("root", "root-password-1", true, true)
	alice := s.makeUser("alice", "alice-password-1", true, false)
	root := s.login("root", "root-password-1")
	aliceClient := s.login("alice", "alice-password-1")
	path := "/admin/users/" + strconv.FormatInt(alice.ID, 10)
	_, editPage, _ := s.do(root, "GET", path, nil)
	if !strings.Contains(editPage, `name="permissions" value="notes_note.view"`) {
		t.Fatal("catalog permission missing from user editor")
	}
	status, body, _ := s.do(root, "POST", path, url.Values{
		"csrf_token": {s.csrf(root, path)}, "Username": {"alice"}, "Active": {"on"}, "Staff": {"on"},
		"permissions_present": {"1"}, "permissions": {"notes_note.view"}, "custom_permissions": {"notes.view"},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("direct grant = %d %s", status, body)
	}
	if ok, err := s.service.HasPermission(s.ctx, alice.ID, "notes.view"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.service.HasPermission(s.ctx, alice.ID, "notes_note.view"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if status, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); status != http.StatusSeeOther {
		t.Fatalf("stale session = %d", status)
	}
	aliceClient = s.login("alice", "alice-password-1")
	if status, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); status != http.StatusOK {
		t.Fatalf("direct admin permission = %d", status)
	}
}

func TestAUTH04AdminBulkGroupDeletionRevokes(t *testing.T) {
	s := newAdminSuite(t, nil)
	s.makeUser("root", "root-password-1", true, true)
	alice := s.makeUser("alice", "alice-password-1", true, false)
	group, err := s.service.CreateGroup(s.ctx, "editors")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.service.Grant(s.ctx, group, "notes.view"); err != nil {
		t.Fatal(err)
	}
	if err := s.service.AddMember(s.ctx, group, alice.ID); err != nil {
		t.Fatal(err)
	}
	aliceClient := s.login("alice", "alice-password-1")
	root := s.login("root", "root-password-1")
	if status, body, _ := s.do(root, "POST", "/admin/groups/actions", url.Values{"csrf_token": {s.csrf(root, "/admin/groups/")}, "action": {"delete"}, "_selected": {strconv.FormatInt(group, 10)}}); status != http.StatusSeeOther {
		t.Fatalf("bulk group delete = %d %s", status, body)
	}
	if status, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); status != http.StatusSeeOther {
		t.Fatalf("session after group bulk delete = %d", status)
	}
	var count int64
	if err := s.db.Raw("SELECT count(*) FROM accounts_grant_audit WHERE kind='group_delete' AND group_id=?", group).Scan(&count).Error; err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestGroupsAdminPermissionsLifecycle(t *testing.T) {
	s := newAdminSuite(t, nil)
	s.makeUser("root", "root-password-1", true, true)
	alice := s.makeUser("alice", "alice-password-1", true, false)

	rootClient := s.login("root", "root-password-1")
	aliceClient := s.login("alice", "alice-password-1")

	// Create group with standard admin checkboxes + custom permission.
	status, body, _ := s.do(rootClient, "POST", "/admin/groups/new", url.Values{
		"csrf_token":          {s.csrf(rootClient, "/admin/groups/new")},
		"Name":                {"editors"},
		"permissions_present": {"1"},
		"permissions":         {admin.Permission("notes", admin.View), admin.Permission("notes", admin.Update)},
		"custom_permissions":  {"billing.export\n  reports.run  \n"},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("create group = %d %s", status, body)
	}
	var editors Group
	if err := s.db.Where("name = ?", "editors").First(&editors).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.service.AddMember(s.ctx, editors.ID, alice.ID); err != nil {
		t.Fatal(err)
	}
	aliceClient = s.login("alice", "alice-password-1")

	// Permissions take effect immediately.
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != 200 {
		t.Fatalf("alice notes list = %d", st)
	}
	for _, perm := range []string{"notes.view", "notes.update", "billing.export", "reports.run"} {
		ok, err := s.service.HasPermission(s.ctx, alice.ID, perm)
		if err != nil || !ok {
			t.Fatalf("expected permission %s: ok=%v err=%v", perm, ok, err)
		}
	}

	// Edit page renders checked standard boxes and custom permissions in textarea.
	groupPath := "/admin/groups/" + strconv.FormatInt(editors.ID, 10)
	_, editHTML, _ := s.do(rootClient, "GET", groupPath, nil)
	if !strings.Contains(editHTML, "billing.export") || !strings.Contains(editHTML, "reports.run") {
		t.Fatalf("group edit missing custom permissions: %s", editHTML)
	}

	// Duplicate group name fails with 422.
	if st, _, _ := s.do(rootClient, "POST", "/admin/groups/new", url.Values{
		"csrf_token": {s.csrf(rootClient, "/admin/groups/new")},
		"Name":       {"editors"},
	}); st != 422 {
		t.Fatalf("duplicate group name = %d", st)
	}

	// Invalid permission string fails with 422 and rolls back.
	if st, body, _ := s.do(rootClient, "POST", groupPath, url.Values{
		"csrf_token":          {s.csrf(rootClient, groupPath)},
		"Name":                {"editors-renamed"},
		"permissions_present": {"1"},
		"custom_permissions":  {"bad permission with spaces"},
	}); st != 422 || !strings.Contains(body, "must not contain spaces") {
		t.Fatalf("invalid permission = %d %s", st, body)
	}
	var stillEditors Group
	s.db.First(&stillEditors, editors.ID)
	if stillEditors.Name != "editors" {
		t.Fatalf("failed permission edit did not roll back name: %s", stillEditors.Name)
	}

	// Clearing all permissions revokes alice's access immediately.
	if st, body, _ := s.do(rootClient, "POST", groupPath, url.Values{
		"csrf_token":          {s.csrf(rootClient, groupPath)},
		"Name":                {"editors"},
		"permissions_present": {"1"},
	}); st != http.StatusSeeOther {
		t.Fatalf("clear group permissions = %d %s", st, body)
	}
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != http.StatusSeeOther {
		t.Fatalf("alice session after clearing group permissions = %d", st)
	}
	aliceClient = s.login("alice", "alice-password-1")
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != 403 {
		t.Fatalf("alice notes after clearing group permissions = %d", st)
	}
	if ok, _ := s.service.HasPermission(s.ctx, alice.ID, "billing.export"); ok {
		t.Fatal("custom permission survived clear")
	}

	// Re-grant and delete the group; cascading deletes revoke access.
	if err := s.service.Grant(s.ctx, editors.ID, admin.Permission("notes", admin.View)); err != nil {
		t.Fatal(err)
	}
	aliceClient = s.login("alice", "alice-password-1")
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != 200 {
		t.Fatalf("alice notes after re-grant = %d", st)
	}
	if st, body, _ := s.do(rootClient, "POST", groupPath+"/delete", url.Values{
		"csrf_token": {s.csrf(rootClient, groupPath)},
	}); st != http.StatusSeeOther {
		t.Fatalf("delete group = %d %s", st, body)
	}
	if st, _, _ := s.do(aliceClient, "GET", "/admin/notes/", nil); st != http.StatusSeeOther {
		t.Fatalf("alice session after group delete = %d", st)
	}
}
