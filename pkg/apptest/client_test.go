package apptest_test

import (
	"context"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestApplicationAndUsers(t *testing.T) {
	t.Parallel()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			t.Error("application was not cleaned up")
		}
	})
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "auth", Start: func(ctx context.Context) (cicadel.Cleanup, error) {
		return func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Error("cleanup context canceled")
			}
			stopped = true
			return nil
		}, nil
	}, Routes: []urls.Route{
		urls.Path("POST", "/login", "login", func(w http.ResponseWriter, r *http.Request) {
			if r.FormValue("name") != "Ada" {
				http.Error(w, "invalid", 400)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "user", Value: "Ada", Path: "/", Secure: true, HttpOnly: true})
			http.Redirect(w, r, "/me", 303)
		}),
		urls.Path("GET", "/me", "me", func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie("user")
			if err != nil {
				http.Error(w, "unauthorized", 401)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"name":"`+c.Value+`"}`)
		}),
	}}})
	alice, bob := apptest.NewClient(app), apptest.NewClient(app)
	alice.PostForm(t, "/login", url.Values{"name": {"Ada"}}).Redirect(t, 303, "/me")
	alice.Get(t, "/me").Status(t, 200).Header(t, "Content-Type", "application/json").JSON(t, `{ "name": "Ada" }`)
	bob.Get(t, "/me").Status(t, 401).Contains(t, "unauthorized")
	req, _ := http.NewRequest("GET", "/me", nil)
	req.Host = "attacker.example"
	res, err := alice.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("host middleware bypassed: %d", res.StatusCode)
	}
}

func TestClientSemantics(t *testing.T) {
	t.Parallel()
	client := apptest.NewClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.RequestURI != "/echo?q=one" || r.RemoteAddr == "" {
			t.Errorf("incomplete server request: %+v", r)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("missing content type")
		}
		w.Header().Set("Content-Type", "application/json")
		io.Copy(w, r.Body)
	}))
	result := client.JSON(t, "POST", "/echo?q=one", map[string]int{"answer": 42}).Status(t, 200).JSON(t, `{"answer":42}`)
	var decoded struct{ Answer int }
	result.DecodeJSON(t, &decoded)
	if decoded.Answer != 42 {
		t.Fatal(decoded)
	}
	for _, path := range []string{"https://external.example/", "//external.example/", "http://testserver/", "https://user@testserver/"} {
		req, _ := http.NewRequest("GET", path, nil)
		if _, err := client.Do(req); err == nil {
			t.Errorf("accepted external origin %s", path)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "/echo?q=one", nil)
	if _, err := client.Do(req); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
}

func TestCookiePathAndDeletion(t *testing.T) {
	client := apptest.NewClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/set":
			http.SetCookie(w, &http.Cookie{Name: "id", Value: "1", Path: "/private", Secure: true})
		case "/private/delete":
			http.SetCookie(w, &http.Cookie{Name: "id", Path: "/private", MaxAge: -1})
		default:
			io.WriteString(w, r.Header.Get("Cookie"))
		}
	}))
	client.Get(t, "/set")
	client.Get(t, "/private/check").Contains(t, "id=1")
	if got := client.Get(t, "/public"); len(got.Body) != 0 {
		t.Fatal(string(got.Body))
	}
	client.Get(t, "/private/delete")
	if got := client.Get(t, "/private/check"); len(got.Body) != 0 {
		t.Fatal(string(got.Body))
	}
}

func TestSettingsAreIndependent(t *testing.T) {
	a, b := apptest.Settings(), apptest.Settings()
	a.AllowedHosts[0] = "changed"
	if b.AllowedHosts[0] != "testserver" || b.Debug || !b.SecureCookies || b.DatabaseURL != "" {
		t.Fatal(b)
	}
}

func FuzzClientPath(f *testing.F) {
	for _, path := range []string{"/", "/a?b=c", "//evil.example", "/%2e%2e/", "https://testserver/"} {
		f.Add(path)
	}
	f.Fuzz(func(t *testing.T, path string) {
		req, err := http.NewRequest("GET", path, strings.NewReader(""))
		if err != nil {
			return
		}
		client := apptest.NewClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Host != "testserver" || r.URL.Scheme != "https" {
				t.Fatal("escaped test origin")
			}
		}))
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
		}
	})
}

func TestRealCSRFAndSecureSessions(t *testing.T) {
	// This short-lived store needs no expiry sweeper. Starting and immediately
	// stopping the upstream sweeper races its channel initialization.
	store := memstore.NewWithCleanupInterval(0)
	sessions := security.NewSessions(store, true)
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "csrf", Routes: []urls.Route{
		urls.Path("GET", "/token", "token", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, sessions.CSRFToken(r.Context())) }),
		urls.Path("POST", "/write", "write", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }),
	}}}, sessions.LoadAndSave, sessions.CSRF)
	client := apptest.NewClient(app)
	token := string(client.Get(t, "/token").Status(t, 200).Body)
	client.PostForm(t, "/write", nil).Status(t, 403)
	client.JSON(t, "POST", "/write", map[string]string{"value": "unauthorized"}).Status(t, 403)
	client.PostForm(t, "/write", url.Values{"csrf_token": {token}}).Status(t, 204)
	apptest.NewClient(app).PostForm(t, "/write", url.Values{"csrf_token": {token}}).Status(t, 403)
}

func TestResponseBodyString(t *testing.T) {
	var nilResp *apptest.Response
	if got := nilResp.BodyString(); got != "" {
		t.Fatalf("nil Response.BodyString() = %q, want empty", got)
	}
	emptyResp := &apptest.Response{}
	if got := emptyResp.BodyString(); got != "" {
		t.Fatalf("empty Response.BodyString() = %q, want empty", got)
	}
	client := apptest.NewClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello cicadel")
	}))
	res := client.Get(t, "/").Status(t, http.StatusOK)
	if got := res.BodyString(); got != "hello cicadel" {
		t.Fatalf("BodyString() = %q, want %q", got, "hello cicadel")
	}
}
