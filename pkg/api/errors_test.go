package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestErrorRoutesGiveAPIPrefixJSONEnvelopes(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }
	routes := []urls.Route{
		urls.Path("GET", "/", "home", ok),
		urls.Path("GET", "/api/v1/tasks/{id:int}", "api:task", ok),
		urls.Path("POST", "/api/v1/tasks/{id:int}/complete", "api:task-complete", ok),
	}
	routes = append(routes, api.ErrorRoutes("/api/v1/", "api")...)
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		method, path string
		status       int
		code, allow  string
	}{
		{"GET", "/api/v1/unknown", 404, "not_found", ""},
		{"GET", "/api/v1/tasks/not-a-number", 404, "not_found", ""},
		{"DELETE", "/api/v1/tasks/4", 405, "method_not_allowed", "GET, HEAD"},
		{"GET", "/api/v1/tasks/4/complete", 405, "method_not_allowed", "POST"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(test.method, test.path, nil))
		var envelope api.Error
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s %s: body %q is not the JSON envelope: %v", test.method, test.path, rec.Body.String(), err)
		}
		if rec.Code != test.status || envelope.Code != test.code || envelope.Message == "" {
			t.Fatalf("%s %s = %d %+v; want %d %s", test.method, test.path, rec.Code, envelope, test.status, test.code)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Fatalf("%s %s Content-Type = %q", test.method, test.path, got)
		}
		if got := rec.Header().Get("Allow"); got != test.allow {
			t.Fatalf("%s %s Allow = %q; want %q", test.method, test.path, got, test.allow)
		}
	}
	// Outside the prefix the router keeps its plain-text responses, which
	// errorpages turns into HTML for browsers.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/missing", nil))
	if rec.Code != 404 || rec.Body.String() != "404 page not found\n" {
		t.Fatalf("non-API 404 changed: %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/tasks/9", nil))
	if rec.Code != 204 {
		t.Fatalf("matched API route = %d", rec.Code)
	}
}

func TestErrorRoutesNames(t *testing.T) {
	for namespace, want := range map[string][2]string{"api": {"api:not-found", "api:method-not-allowed"}, "": {"not-found", "method-not-allowed"}} {
		routes := api.ErrorRoutes("/api/v2", namespace)
		if len(routes) != 2 || routes[0].Name != want[0] || routes[1].Name != want[1] || routes[0].Path != "/api/v2/" {
			t.Fatalf("namespace %q: %+v", namespace, routes)
		}
	}
}
