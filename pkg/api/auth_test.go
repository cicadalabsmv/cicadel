package api

import (
	"context"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthenticationContract(t *testing.T) {
	g := NewRegistry()
	if e := g.Action(Route{Name: "bad", Method: "GET", Path: "/api/v1/bad/"}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); e == nil {
		t.Fatal("implicit public route")
	}
	first := Authenticator{Scheme: "Basic", Authenticate: func(*http.Request) (*Identity, error) { return nil, nil }}
	second := Authenticator{Scheme: "Bearer", Challenge: `Bearer realm="api"`, Authenticate: func(r *http.Request) (*Identity, error) {
		if r.Header.Get("Authorization") == "bad" {
			return nil, errors.New("invalid")
		}
		if r.Header.Get("Authorization") != "good" && r.Header.Get("Authorization") != "forbidden" {
			return nil, nil
		}
		return &Identity{User: 9, Token: "safe-id", Permission: func(_ context.Context, p string) (bool, error) {
			return p == "read" && r.Header.Get("Authorization") != "forbidden", nil
		}}, nil
	}}
	if e := g.SetAuthenticators(first, second); e != nil {
		t.Fatal(e)
	}
	if e := g.Action(Route{Name: "read", Method: "GET", Path: "/api/v1/read/", Permission: "read", Scopes: []string{"read"}}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := FromContext(r.Context()); !ok || id.User != 9 {
			t.Error("identity missing")
		}
		w.WriteHeader(204)
	})); e != nil {
		t.Fatal(e)
	}
	h, e := g.Router()
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		auth   string
		status int
	}{{"", 401}, {"bad", 401}, {"good", 204}, {"forbidden", 403}} {
		r := httptest.NewRequest("GET", "/api/v1/read/", nil)
		r.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		Boundary(h).ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%q: %d", tc.auth, w.Code)
		}
		if tc.status == 401 && w.Header().Get("WWW-Authenticate") == "" {
			t.Fatal("missing challenge")
		}
	}
}
func TestScopedIdentityAndThrottleIDs(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(context.WithValue(r.Context(), identityKey{}, &Identity{User: 5, Token: "prefix", Scopes: []string{"read.*"}}))
	u, ok := (ContextIdentity{}).UserID(r)
	if !ok || u != "5" {
		t.Fatal(u)
	}
	v, ok := (ContextIdentity{}).TokenID(r)
	if !ok || v != "prefix" {
		t.Fatal(v)
	}
	if !hasScopes([]string{"read.*"}, []string{"read.one"}) || hasScopes([]string{"read"}, []string{"write"}) {
		t.Fatal("scope mismatch")
	}
}
func TestProtectedResourceObjectPolicy(t *testing.T) {
	db := apiTestDB(t)
	if e := db.Exec("INSERT INTO api_extra01_notes(title,secret) VALUES ('visible','yes'),('hidden','no')").Error; e != nil {
		t.Fatal(e)
	}
	g := NewRegistry()
	auth := Authenticator{Scheme: "Bearer", Authenticate: func(r *http.Request) (*Identity, error) {
		if r.Header.Get("Authorization") != "Bearer ok" {
			return nil, nil
		}
		return &Identity{User: 1, Scopes: []string{"notes.read"}, Permission: func(context.Context, string) (bool, error) { return true, nil }}, nil
	}}
	if e := g.SetAuthenticators(auth); e != nil {
		t.Fatal(e)
	}
	c := noteResource(db, "/api/v1/")
	c.Public = false
	c.Permission = "notes.read"
	c.ObjectPolicy = func(_ *http.Request, m *apiNote, _ string) (bool, error) { return m.Secret == "yes", nil }
	c.ObjectScope = func(_ *http.Request, q *gorm.DB) *gorm.DB { return q.Where("secret=?", "yes") }
	if e := RegisterResource(g, c); e != nil {
		t.Fatal(e)
	}
	router, e := g.Router()
	if e != nil {
		t.Fatal(e)
	}
	list := serve(t, Boundary(router), "GET", "/api/v1/notes/", "", map[string]string{"Authorization": "Bearer ok"})
	if list.Code != 200 || strings.Contains(list.Body.String(), "hidden") || !strings.Contains(list.Body.String(), "visible") {
		t.Fatal(list.Code, list.Body.String())
	}
	var hidden apiNote
	if e := db.Where("secret=?", "no").First(&hidden).Error; e != nil {
		t.Fatal(e)
	}
	detail := serve(t, Boundary(router), "GET", fmt.Sprintf("/api/v1/notes/%d/", hidden.ID), "", map[string]string{"Authorization": "Bearer ok"})
	if detail.Code != 404 {
		t.Fatal("object disclosure", detail.Code)
	}
}

func TestIdentityContextEnrichment(t *testing.T) {
	type customCtxKey struct{}
	var enrichCalls int
	g := NewRegistry()
	auth := Authenticator{
		Scheme: "Bearer",
		Authenticate: func(r *http.Request) (*Identity, error) {
			switch r.Header.Get("Authorization") {
			case "":
				return nil, nil
			case "Bearer bad":
				return nil, errors.New("bad token")
			case "Bearer no-perm":
				return &Identity{
					User:   7,
					Scopes: []string{"items.view"},
					Permission: func(context.Context, string) (bool, error) {
						return false, nil
					},
					Context: func(ctx context.Context) context.Context {
						enrichCalls++
						return context.WithValue(ctx, customCtxKey{}, "should-not-run")
					},
				}, nil
			case "Bearer no-scope":
				return &Identity{
					User:   7,
					Scopes: []string{"other.view"},
					Permission: func(context.Context, string) (bool, error) {
						return true, nil
					},
					Context: func(ctx context.Context) context.Context {
						enrichCalls++
						return context.WithValue(ctx, customCtxKey{}, "should-not-run")
					},
				}, nil
			case "Bearer ok":
				return &Identity{
					User:   7,
					Scopes: []string{"items.view"},
					Permission: func(context.Context, string) (bool, error) {
						return true, nil
					},
					Context: func(ctx context.Context) context.Context {
						enrichCalls++
						return context.WithValue(ctx, customCtxKey{}, "enriched-7")
					},
				}, nil
			default:
				return nil, nil
			}
		},
	}
	if err := g.SetAuthenticators(auth); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(Route{
		Name:       "check",
		Method:     http.MethodGet,
		Path:       "/api/v1/check/",
		Permission: "items.view",
		ObjectAuthorize: func(r *http.Request) (bool, error) {
			return r.Context().Value(customCtxKey{}) == "enriched-7", nil
		},
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Context().Value(customCtxKey{}); got != "enriched-7" {
			t.Errorf("handler context value = %v, want enriched-7", got)
		}
		w.WriteHeader(http.StatusNoContent)
	})); err != nil {
		t.Fatal(err)
	}
	h, err := g.Router()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		header string
		want   int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer bad", http.StatusUnauthorized},
		{"Bearer no-perm", http.StatusForbidden},
		{"Bearer no-scope", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/check/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		w := httptest.NewRecorder()
		Boundary(h).ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("%q: status = %d, want %d", tc.header, w.Code, tc.want)
		}
	}
	if enrichCalls != 0 {
		t.Fatalf("Identity.Context called %d times on rejected requests, want 0", enrichCalls)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/check/", nil)
	req.Header.Set("Authorization", "Bearer ok")
	w := httptest.NewRecorder()
	Boundary(h).ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("authorized status = %d, want 204 (%s)", w.Code, w.Body.String())
	}
	if enrichCalls != 1 {
		t.Fatalf("Identity.Context called %d times on authorized request, want 1", enrichCalls)
	}
}
