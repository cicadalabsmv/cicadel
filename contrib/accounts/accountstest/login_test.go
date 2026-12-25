package accountstest_test

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// TestLoginSignsInThroughBrowserPage starts from an anonymous cookie jar and
// checks that Login leaves it signed in for a LoginRequired route.
func TestLoginSignsInThroughBrowserPage(t *testing.T) {
	fixture := apptest.NewDatabase(t)
	service, err := accounts.New(accounts.Options{DB: fixture.DB, Cost: 10})
	if err != nil {
		t.Fatal(err)
	}
	browser, err := service.Browser(security.NewSessions(memstore.New(), false))
	if err != nil {
		t.Fatal(err)
	}
	auth, err := browser.HTMLApp(accounts.Pages{})
	if err != nil {
		t.Fatal(err)
	}
	note := func(w http.ResponseWriter, r *http.Request) {
		u, _ := accounts.UserFromContext(r.Context())
		_, _ = io.WriteString(w, "note for "+u.Username)
	}
	notes := cicadel.App{Name: "notes", Middleware: []cicadel.Middleware{browser.Middleware, browser.LoginRequired("/accounts/login")}, Routes: []urls.Route{
		urls.Path("GET", "/notes/{id}", "notes:detail", note),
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
	get := func() (int, string) {
		t.Helper()
		res, err := client.Get(server.URL + "/notes/42")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data)
	}
	if status, _ := get(); status != http.StatusSeeOther {
		t.Fatal("anonymous client was not redirected", status)
	}
	accountstest.Login(t, client, server.URL, "alice@example.com", "initial-password")
	if status, body := get(); status != http.StatusOK || body != "note for alice@example.com" {
		t.Fatal("test login helper", status, body)
	}
}
