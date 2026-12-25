package accounts

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type webPolicyNote struct {
	ID      int64  `gorm:"primaryKey"`
	OwnerID int64  `gorm:"not null"`
	Title   string `gorm:"not null"`
	Version int64  `gorm:"not null;default:1"`
}

func (webPolicyNote) TableName() string { return "accounts_web_policy_notes" }

type ownerWebPolicy struct{}

func (ownerWebPolicy) Allows(_ context.Context, u User, _ string, obj *webPolicyNote) (bool, error) {
	return obj != nil && obj.OwnerID == u.ID, nil
}

func TestWebPolicyAndWebStaffPolicy(t *testing.T) {
	f := postgres.New(t)
	if err := f.DB.Exec(`CREATE TABLE accounts_web_policy_notes (
		id BIGSERIAL PRIMARY KEY,
		owner_id BIGINT NOT NULL,
		title TEXT NOT NULL,
		version BIGINT NOT NULL DEFAULT 1
	);`).Error; err != nil {
		t.Fatal(err)
	}

	s, err := New(Options{DB: f.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	messages := flash.New(sessions)
	browser, err := s.Browser(sessions)
	if err != nil {
		t.Fatal(err)
	}
	authApp, err := browser.HTMLApp(Pages{})
	if err != nil {
		t.Fatal(err)
	}

	// Build note resource with WebPolicy + staff resource with WebStaffPolicy.
	noteRes, err := views.NewResource(views.ResourceConfig[webPolicyNote]{
		DB:              f.DB,
		CSRFToken:       browser.CSRFToken,
		Prefix:          "/notes",
		Namespace:       "notes",
		Title:           "Notes",
		Singular:        "Note",
		VersionField:    "Version",
		Scope:           func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:          WebPolicy[webPolicyNote](s, "notes_note", ownerWebPolicy{}),
		LoginURL:        "/accounts/login",
		IsAuthenticated: func(r *http.Request) bool { return CurrentUser(r.Context()).IsAuthenticated() },
		Seed: func(r *http.Request) webPolicyNote {
			return webPolicyNote{OwnerID: CurrentUser(r.Context()).ID}
		},
		Fields: []views.Field{
			{Name: "Title", Label: "Title", Required: true, MaxRunes: 100, InList: true, InDetail: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	staffRes, err := views.NewResource(views.ResourceConfig[webPolicyNote]{
		DB:              f.DB,
		CSRFToken:       browser.CSRFToken,
		Prefix:          "/staff-notes",
		Namespace:       "staff_notes",
		Title:           "Staff Notes",
		Singular:        "Staff Note",
		Scope:           func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:          WebStaffPolicy[webPolicyNote](s, "notes_note"),
		LoginURL:        "/accounts/login",
		IsAuthenticated: func(r *http.Request) bool { return CurrentUser(r.Context()).IsAuthenticated() },
		Seed: func(r *http.Request) webPolicyNote {
			return webPolicyNote{OwnerID: CurrentUser(r.Context()).ID}
		},
		Fields: []views.Field{
			{Name: "Title", Label: "Title", Required: true, InList: true, InDetail: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	notesApp := cicadel.App{
		Name:       "notes",
		Middleware: []cicadel.Middleware{browser.Middleware},
		Routes:     append(noteRes.Routes(), staffRes.Routes()...),
	}
	cfg := apptest.Settings()
	cfg.AllowedHosts = []string{"127.0.0.1"}
	host, err := cicadel.New(cfg, []cicadel.App{authApp, notesApp}, messages.Middleware)
	if err != nil {
		t.Fatal(err)
	}
	if err := (management.Manager{App: host, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	alice, err := s.Create(t.Context(), "alice", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := s.Create(t.Context(), "bob", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	staffUser, err := s.CreateUser(t.Context(), UserInput{Username: "staff", Password: "strong-password", Staff: true})
	if err != nil {
		t.Fatal(err)
	}
	superNonStaff, err := s.Create(t.Context(), "supernostaff", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SyncPermissions(t.Context(), "notes", []string{"notes_note"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSuperuser(t.Context(), superNonStaff.ID, true); err != nil {
		t.Fatal(err)
	}

	// Grant alice view+add+change+delete; grant bob view only; grant staffUser view only.
	for _, perm := range []string{"notes_note.view", "notes_note.add", "notes_note.change", "notes_note.delete"} {
		if err := s.GrantUser(t.Context(), alice.ID, perm); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.GrantUser(t.Context(), bob.ID, "notes_note.view"); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantUser(t.Context(), staffUser.ID, "notes_note.view"); err != nil {
		t.Fatal(err)
	}

	if err := host.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })

	// Seed a note owned by bob.
	bobNote := webPolicyNote{OwnerID: bob.ID, Title: "Bob Private Note", Version: 1}
	if err := f.DB.Create(&bobNote).Error; err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(host)
	defer srv.Close()

	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		c := srv.Client()
		c.Jar = jar
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}

	login := func(t *testing.T, c *http.Client, username string) string {
		t.Helper()
		res, err := c.Get(srv.URL + "/accounts/login")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var buf strings.Builder
		b := make([]byte, 4096)
		for {
			n, _ := res.Body.Read(b)
			if n > 0 {
				buf.Write(b[:n])
			}
			if n == 0 {
				break
			}
		}
		htmlBody := buf.String()
		_, after, ok := strings.Cut(htmlBody, `name="csrf_token" value="`)
		if !ok {
			t.Fatalf("missing csrf_token in login page")
		}
		tok, _, _ := strings.Cut(after, `"`)
		postRes, err := c.PostForm(srv.URL+"/accounts/login", url.Values{
			"csrf_token": {tok},
			"username":   {username},
			"password":   {"strong-password"},
		})
		if err != nil {
			t.Fatal(err)
		}
		postRes.Body.Close()
		if postRes.StatusCode != http.StatusSeeOther {
			t.Fatalf("login %s failed: status=%d", username, postRes.StatusCode)
		}
		return tok
	}

	// 1. Anonymous user -> redirected to /accounts/login?next=/notes/.
	anonClient := newClient()
	r, err := anonClient.Get(srv.URL + "/notes/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/accounts/login?next=%2Fnotes%2F" {
		t.Fatalf("anon redirect: status=%d loc=%q", r.StatusCode, r.Header.Get("Location"))
	}

	// 2. Alice can create her own note, cannot view Bob's note (ObjectPolicy denies -> 403).
	aliceClient := newClient()
	login(t, aliceClient, "alice")

	// Alice can view list (200) and create form (200).
	r, _ = aliceClient.Get(srv.URL + "/notes/new")
	var createPage strings.Builder
	buf := make([]byte, 8192)
	for {
		n, _ := r.Body.Read(buf)
		if n > 0 {
			createPage.Write(buf[:n])
		}
		if n == 0 {
			break
		}
	}
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("alice GET /notes/new status=%d", r.StatusCode)
	}
	_, after, _ := strings.Cut(createPage.String(), `name="csrf_token" value="`)
	aliceCSRF, _, _ := strings.Cut(after, `"`)

	r, _ = aliceClient.PostForm(srv.URL+"/notes/new", url.Values{
		"csrf_token": {aliceCSRF},
		"title":      {"Alice Note"},
	})
	r.Body.Close()
	if r.StatusCode != http.StatusSeeOther {
		t.Fatalf("alice create status=%d", r.StatusCode)
	}
	aliceNoteLoc := r.Header.Get("Location")

	r, _ = aliceClient.Get(srv.URL + aliceNoteLoc)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("alice detail status=%d", r.StatusCode)
	}

	// Alice cannot view Bob's note (403 via ownerWebPolicy).
	r, _ = aliceClient.Get(fmt.Sprintf("%s/notes/%d", srv.URL, bobNote.ID))
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("alice reading bob note status=%d want 403", r.StatusCode)
	}

	// Alice (non-staff) cannot access /staff-notes/ (403).
	r, _ = aliceClient.Get(srv.URL + "/staff-notes/")
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("non-staff alice on /staff-notes/ status=%d want 403", r.StatusCode)
	}

	// 3. Superuser without Staff flag -> 403 on WebStaffPolicy, AND ObjectPolicy still blocks Bob's note on WebPolicy!
	superClient := newClient()
	login(t, superClient, "supernostaff")
	r, _ = superClient.Get(srv.URL + "/staff-notes/")
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("non-staff superuser on /staff-notes/ status=%d want 403", r.StatusCode)
	}
	r, _ = superClient.Get(fmt.Sprintf("%s/notes/%d", srv.URL, bobNote.ID))
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("superuser bypassed ObjectPolicy on WebPolicy: status=%d", r.StatusCode)
	}

	// 4. Staff user with notes_note.view -> 200 on /staff-notes/, 403 on /staff-notes/new (no .add permission).
	staffClient := newClient()
	login(t, staffClient, "staff")
	r, _ = staffClient.Get(srv.URL + "/staff-notes/")
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("staff GET /staff-notes/ status=%d want 200", r.StatusCode)
	}
	r, _ = staffClient.Get(srv.URL + "/staff-notes/new")
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("staff without .add GET /staff-notes/new status=%d want 403", r.StatusCode)
	}

	// 5. Fail-closed checks for nil service / empty model / nil ObjectPolicy.
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(t.Context(), userKey{}, alice))
	if WebPolicy[webPolicyNote](nil, "notes_note", ownerWebPolicy{}).Allows(req, views.ActionList, nil) {
		t.Fatal("nil service WebPolicy must deny")
	}
	if WebPolicy[webPolicyNote](s, "", ownerWebPolicy{}).Allows(req, views.ActionList, nil) {
		t.Fatal("empty permModel WebPolicy must deny")
	}
	if WebPolicy[webPolicyNote](s, "notes_note", nil).Allows(req, views.ActionView, &bobNote) {
		t.Fatal("nil ObjectPolicy must deny object access")
	}
	if WebStaffPolicy[webPolicyNote](nil, "notes_note").Allows(req, views.ActionList, nil) {
		t.Fatal("nil service WebStaffPolicy must deny")
	}

	// 6. WebPolicy also enforces object policy under api.Identity (Bearer API requests).
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(s.APIBearer()); err != nil {
		t.Fatal(err)
	}
	type noteIn struct {
		Title string `json:"title" api:"required"`
	}
	type noteOut struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	if err := api.RegisterWebResource(reg, noteRes, api.ResourceBridge[webPolicyNote, noteIn, noteOut]{
		Prefix:           "/api/v1/",
		Name:             "notes",
		PermissionPrefix: "notes_note",
		Projection:       api.Projection[webPolicyNote, noteOut]{Map: func(m webPolicyNote) noteOut { return noteOut{ID: m.ID, Title: m.Title} }},
		Apply: func(m *webPolicyNote, in noteIn, _ bool) error {
			m.Title = in.Title
			m.OwnerID = alice.ID
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	apiRouter, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	apiHandler := api.Boundary(apiRouter)
	aliceTok, err := s.Login(t.Context(), "alice", "strong-password")
	if err != nil {
		t.Fatal(err)
	}
	// Alice can read her own note via APIBearer + WebPolicy, and gets 404 for Bob's note.
	var aliceNote webPolicyNote
	if err := f.DB.Where("owner_id = ?", alice.ID).First(&aliceNote).Error; err != nil {
		t.Fatal(err)
	}
	wOwn := httptest.NewRecorder()
	reqOwn := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/notes/%d/", aliceNote.ID), nil)
	reqOwn.Header.Set("Authorization", "Bearer "+aliceTok)
	reqOwn.Header.Set("Accept", "application/json")
	apiHandler.ServeHTTP(wOwn, reqOwn)
	if wOwn.Code != http.StatusOK {
		t.Fatalf("alice WebPolicy API detail status=%d body=%s", wOwn.Code, wOwn.Body.String())
	}
	wBob := httptest.NewRecorder()
	reqBob := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/notes/%d/", bobNote.ID), nil)
	reqBob.Header.Set("Authorization", "Bearer "+aliceTok)
	reqBob.Header.Set("Accept", "application/json")
	apiHandler.ServeHTTP(wBob, reqBob)
	if wBob.Code != http.StatusNotFound {
		t.Fatalf("alice reading bob note via WebPolicy API status=%d want 404", wBob.Code)
	}
}
