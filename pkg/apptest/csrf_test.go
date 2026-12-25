package apptest_test

import (
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestCSRFTokenFromRenderedPages(t *testing.T) {
	store := memstore.NewWithCleanupInterval(0)
	sessions := security.NewSessions(store, true)
	var posted url.Values
	render := func(w http.ResponseWriter, r *http.Request, c ui.Content) {
		if err := (ui.Renderer{}).HTML(r.Context(), w, 200, c); err != nil {
			t.Error(err)
		}
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "csrfpages", Routes: []urls.Route{
		urls.Path("GET", "/form", "form", func(w http.ResponseWriter, r *http.Request) {
			render(w, r, layout.Page.Call(layout.Props{Title: "Form"}, layout.Slots{Children: form.CSRF.Call(form.CSRFProps{Token: sessions.CSRFToken(r.Context())}, ui.NoSlots{})}))
		}),
		urls.Path("GET", "/htmx", "htmx", func(w http.ResponseWriter, r *http.Request) {
			render(w, r, layout.Page.Call(layout.Props{Title: "Page", CSRFToken: sessions.CSRFToken(r.Context())}, layout.Slots{}))
		}),
		urls.Path("GET", "/plain", "plain", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<p>no form</p>") }),
		urls.Path("GET", "/missing", "missing", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }),
		urls.Path("POST", "/notes", "notes", func(w http.ResponseWriter, r *http.Request) {
			posted = r.PostForm
			w.WriteHeader(204)
		}),
	}}}, sessions.LoadAndSave, sessions.CSRF)

	alice, bob := apptest.NewClient(app), apptest.NewClient(app)
	token := alice.CSRFToken(t, "/form")
	if len(token) != 64 {
		t.Fatalf("token = %q", token)
	}
	if got := alice.CSRFToken(t, "/htmx"); got != token {
		t.Fatalf("hx-headers token %q differs from form token %q", got, token)
	}
	values := url.Values{"title": {"hello"}}
	alice.SubmitForm(t, "/form", "/notes", values).Status(t, 204)
	if posted.Get("title") != "hello" || posted.Get("csrf_token") != token || values.Has("csrf_token") {
		t.Fatalf("posted %v; caller values %v", posted, values)
	}
	// Tokens are bound to the session: another client's token is rejected,
	// and a client without a token still fails.
	bob.PostForm(t, "/notes", url.Values{"csrf_token": {token}}).Status(t, 403)
	bob.PostForm(t, "/notes", nil).Status(t, 403)
	bob.SubmitForm(t, "/htmx", "/notes", nil).Status(t, 204)

	for _, page := range []string{"/plain", "/missing"} {
		spy := &fatalSpy{TB: t}
		func() {
			defer func() { recover() }()
			alice.CSRFToken(spy, page)
		}()
		if !spy.failed {
			t.Errorf("%s: missing token not reported", page)
		}
	}
}

// fatalSpy records Fatal calls without failing the enclosing test.
type fatalSpy struct {
	testing.TB
	failed bool
}

func (s *fatalSpy) Fatalf(string, ...any) { s.failed = true; panic("fatal") }
func (s *fatalSpy) Helper()               {}
