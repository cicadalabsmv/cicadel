package urls

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(t *testing.T, r *Router, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func jsonFallback(status int, code string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Fallback", Current(r.Context()))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"code":"` + code + `"}`))
	}
}

func fallbackRouter(t *testing.T) *Router {
	t.Helper()
	ok := func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok " + Param(r, "id"))) }
	routes := []Route{Path("GET", "/", "home", ok), Path("GET", "/pages/{id:int}", "page", ok)}
	routes = append(routes, Include("/api/v1", "api",
		Path("GET", "/tasks/", "tasks", ok),
		Path("POST", "/tasks/", "task-create", ok),
		Path("GET", "/tasks/{id:int}", "task", ok),
		Path("POST", "/tasks/{id:int}/complete", "task-complete", ok),
		Path("GET", "/files/{name...}", "file", ok),
		NotFound("/", "not-found", jsonFallback(404, "not_found")),
		MethodNotAllowed("/", "method-not-allowed", jsonFallback(405, "method_not_allowed")),
	)...)
	r, err := New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestScopedNotFoundAndMethodNotAllowedFallbacks(t *testing.T) {
	r := fallbackRouter(t)
	for _, test := range []struct {
		name, method, path string
		status             int
		body, fallback     string
		allow              []string
	}{
		{"matched route", "GET", "/api/v1/tasks/7", 200, "ok 7", "", nil},
		{"matched wildcard", "GET", "/api/v1/files/a/b.txt", 200, "ok ", "", nil},
		{"unknown API path", "GET", "/api/v1/missing", 404, `{"code":"not_found"}`, "api:not-found", nil},
		{"API prefix itself", "GET", "/api/v1", 404, `{"code":"not_found"}`, "api:not-found", nil},
		{"API prefix with slash", "GET", "/api/v1/", 404, `{"code":"not_found"}`, "api:not-found", nil},
		{"converter mismatch", "GET", "/api/v1/tasks/abc", 404, `{"code":"not_found"}`, "api:not-found", nil},
		{"converter overflow", "GET", "/api/v1/tasks/99999999999999999999", 404, `{"code":"not_found"}`, "api:not-found", nil},
		{"converter mismatch on POST", "POST", "/api/v1/tasks/abc/complete", 404, `{"code":"not_found"}`, "api:not-found", nil},
		{"wrong method", "DELETE", "/api/v1/tasks/", 405, `{"code":"method_not_allowed"}`, "api:method-not-allowed", []string{"GET", "HEAD", "POST"}},
		{"wrong method with parameter", "PUT", "/api/v1/tasks/7", 405, `{"code":"method_not_allowed"}`, "api:method-not-allowed", []string{"GET", "HEAD"}},
		{"wrong method single", "GET", "/api/v1/tasks/7/complete", 405, `{"code":"method_not_allowed"}`, "api:method-not-allowed", []string{"POST"}},
		{"unknown path outside prefix", "GET", "/missing", 404, "404 page not found\n", "", nil},
		{"prefix lookalike outside scope", "GET", "/api/v10/tasks/", 404, "404 page not found\n", "", nil},
		{"converter mismatch outside prefix", "GET", "/pages/abc", 404, "404 page not found\n", "", nil},
		{"wrong method outside prefix", "POST", "/pages/7", 405, "Method Not Allowed\n", "", []string{"GET", "HEAD"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rec := serve(t, r, test.method, test.path)
			if rec.Code != test.status || rec.Body.String() != test.body {
				t.Fatalf("%s %s = %d %q; want %d %q", test.method, test.path, rec.Code, rec.Body.String(), test.status, test.body)
			}
			if got := rec.Header().Get("X-Fallback"); got != test.fallback {
				t.Fatalf("fallback = %q; want %q", got, test.fallback)
			}
			wantType := "application/json"
			if test.fallback == "" {
				wantType = "text/plain; charset=utf-8"
				if test.status == 200 {
					wantType = rec.Header().Get("Content-Type")
				}
			}
			if got := rec.Header().Get("Content-Type"); got != wantType {
				t.Fatalf("Content-Type = %q; want %q", got, wantType)
			}
			if test.allow != nil {
				got := strings.Split(rec.Header().Get("Allow"), ", ")
				if strings.Join(got, ",") != strings.Join(test.allow, ",") {
					t.Fatalf("Allow = %q; want %v", rec.Header().Get("Allow"), test.allow)
				}
			} else if rec.Header().Get("Allow") != "" {
				t.Fatalf("unexpected Allow %q", rec.Header().Get("Allow"))
			}
		})
	}
}

func TestFallbackNestingPrefersLongestScope(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	r, err := New(
		Path("GET", "/api/v1/tasks/{id:int}", "task", ok),
		Path("GET", "/api/v1/admin/users/{id:int}", "user", ok),
		NotFound("/", "site-404", jsonFallback(404, "site")),
		NotFound("/api/v1/admin/", "admin-404", jsonFallback(404, "admin")),
		NotFound("/api/v1/", "api-404", jsonFallback(404, "api")),
		MethodNotAllowed("/api/v1/", "api-405", jsonFallback(405, "api")),
	)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/nowhere":                 "site-404",
		"/api/v1/nowhere":          "api-404",
		"/api/v1/tasks/x":          "api-404",
		"/api/v1/admin/nowhere":    "admin-404",
		"/api/v1/admin/users/x":    "admin-404",
		"/api/v1/administrators/x": "api-404",
	} {
		if got := serve(t, r, "GET", path).Header().Get("X-Fallback"); got != want {
			t.Errorf("%s served by %q; want %q", path, got, want)
		}
	}
	// Only /api/v1/ declares a 405 fallback; the nested admin scope inherits it.
	rec := serve(t, r, "POST", "/api/v1/admin/users/3")
	if rec.Code != 405 || rec.Header().Get("X-Fallback") != "api-405" || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("nested 405 = %d %q Allow %q", rec.Code, rec.Header().Get("X-Fallback"), rec.Header().Get("Allow"))
	}
}

func TestNotFoundOnlyScopeKeepsDefaultMethodNotAllowed(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	r, err := New(Path("GET", "/api/items/", "items", ok), NotFound("/api/", "api-404", jsonFallback(404, "api")))
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(t, r, "POST", "/api/items/")
	if rec.Code != 405 || rec.Body.String() != "Method Not Allowed\n" || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("default 405 lost: %d %q %q", rec.Code, rec.Body.String(), rec.Header().Get("Allow"))
	}
	if rec := serve(t, r, "GET", "/api/none"); rec.Code != 404 || rec.Header().Get("X-Fallback") != "api-404" {
		t.Fatalf("scoped 404 = %d %q", rec.Code, rec.Header().Get("X-Fallback"))
	}
	// The mux's clean-path redirect is neither a 404 nor a 405 and passes through.
	if rec := serve(t, r, "GET", "/api//items/"); rec.Code/100 != 3 || rec.Header().Get("Location") != "/api/items/" {
		t.Fatalf("clean-path redirect = %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestFallbacksAreNotRoutes(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	r, err := New(Path("GET", "/api/items/", "items", ok), NotFound("/api/", "api-404", ok), MethodNotAllowed("/api/", "api-405", ok))
	if err != nil {
		t.Fatal(err)
	}
	if routes := r.Routes(); len(routes) != 1 || routes[0].Name != "items" {
		t.Fatalf("fallbacks listed as routes: %+v", routes)
	}
	if _, err := r.Reverse("api-404", nil); err == nil {
		t.Fatal("reversed a fallback route")
	}
}

func TestFallbackValidation(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	for name, routes := range map[string][]Route{
		"duplicate name with route": {Path("GET", "/a", "same", ok), NotFound("/", "same", ok)},
		"duplicate fallback name":   {NotFound("/", "same", ok), MethodNotAllowed("/", "same", ok)},
		"duplicate scope":           {NotFound("/api/", "one", ok), NotFound("/api", "two", ok)},
		"parameter in path":         {NotFound("/api/{id}/", "one", ok)},
		"relative path":             {NotFound("api/", "one", ok)},
		"missing name":              {NotFound("/", "", ok)},
		"missing handler":           {{Method: notFoundMethod, Path: "/", Name: "one"}},
		"marker as method":          {Path("@other", "/a", "one", ok)},
		"empty method":              {Path("", "/a", "one", ok)},
	} {
		if _, err := New(routes...); err == nil {
			t.Errorf("%s: accepted invalid configuration", name)
		}
	}
}

func TestRouterWithoutFallbacksIsUnchanged(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	r, err := New(Path("GET", "/posts/{id:int}", "post", ok))
	if err != nil {
		t.Fatal(err)
	}
	if rec := serve(t, r, "GET", "/posts/abc"); rec.Code != 404 || rec.Body.String() != "404 page not found\n" {
		t.Fatalf("default converter 404 changed: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve(t, r, "POST", "/posts/1"); rec.Code != 405 || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("default 405 changed: %d %q", rec.Code, rec.Header().Get("Allow"))
	}
}
