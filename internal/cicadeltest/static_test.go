package cicadeltest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func staticSettings() settings.Settings {
	s := settings.Defaults()
	s.Debug = true
	return s
}

func TestApplicationServesAppStaticFiles(t *testing.T) {
	var resolved string
	page := urls.Path("GET", "/", "home", func(w http.ResponseWriter, r *http.Request) {
		var err error
		resolved, err = static.URL(r.Context(), "cards", "card.css")
		if err != nil {
			http.Error(w, err.Error(), 500)
		}
	})
	middlewareCalls := 0
	global := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { middlewareCalls++; next.ServeHTTP(w, r) })
	}
	a, err := cicadel.New(staticSettings(), []cicadel.App{
		{Name: "project", Routes: []urls.Route{page}},
		{Name: "cards", Static: fstest.MapFS{"card.css": {Data: []byte("card{}")}, ".secret": {Data: []byte("x")}}, Resources: fstest.MapFS{"private.txt": {Data: []byte("private")}}},
	}, global)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 || middlewareCalls != 1 {
		t.Fatal(w.Code, w.Body.String(), middlewareCalls)
	}
	want, _ := a.Static().URL("cards", "card.css")
	if resolved != want || !strings.HasPrefix(resolved, "/static/cards/card.") {
		t.Fatal(resolved, want)
	}
	for path, code := range map[string]int{resolved: 200, "/static/cards/card.css": 200, "/static/cards/.secret": 404, "/static/cards/private.txt": 404, "/static/project/x": 404} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != code || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s %d %v", path, w.Code, w.Header())
		}
	}
	if middlewareCalls != 1 {
		t.Fatal("static requests passed through global middleware")
	}
	// Host validation still applies to static files.
	w = httptest.NewRecorder()
	strict := staticSettings()
	strict.Debug = false
	strict.AllowedHosts = []string{"example.com"}
	b, err := cicadel.New(strict, []cicadel.App{{Name: "cards", Static: fstest.MapFS{"card.css": {Data: []byte("card{}")}}}})
	if err != nil {
		t.Fatal(err)
	}
	b.ServeHTTP(w, httptest.NewRequest("GET", "http://evil.test/static/cards/card.css", nil))
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}

func TestApplicationStaticConfiguration(t *testing.T) {
	files := fstest.MapFS{"card.css": {Data: []byte("card{}")}}
	handler := func(w http.ResponseWriter, r *http.Request) {}
	if _, err := cicadel.New(staticSettings(), []cicadel.App{{Name: "cards", Static: files, Routes: []urls.Route{urls.Path("GET", "/static/cards/x", "cards:x", handler)}}}); err == nil || !strings.Contains(err.Error(), "conflicts with static URL") {
		t.Fatal(err)
	}
	// Without published files the prefix stays available to routes.
	if _, err := cicadel.New(staticSettings(), []cicadel.App{{Name: "cards", Routes: []urls.Route{urls.Path("GET", "/static/x", "cards:x", handler)}}}); err != nil {
		t.Fatal(err)
	}
	cdn := staticSettings()
	cdn.StaticURL = "https://cdn.example.com/assets/"
	var resolved string
	a, err := cicadel.New(cdn, []cicadel.App{{Name: "cards", Static: files, Routes: []urls.Route{urls.Path("GET", "/static/cards/card.css", "cards:page", func(w http.ResponseWriter, r *http.Request) {
		resolved, _ = static.URL(r.Context(), "cards", "card.css")
		w.WriteHeader(204)
	})}}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/static/cards/card.css", nil))
	if w.Code != 204 || !strings.HasPrefix(resolved, "https://cdn.example.com/assets/cards/card.") {
		t.Fatal(w.Code, resolved)
	}
	invalid := staticSettings()
	invalid.StaticURL = "/"
	if _, err := cicadel.New(invalid, nil); err == nil {
		t.Fatal("invalid static URL accepted")
	}
	if _, err := cicadel.New(staticSettings(), []cicadel.App{{Name: "cards", Static: fstest.MapFS{"a.css": {Data: []byte("x")}, "a.2d711642b726.css": {Data: []byte("y")}}}}); err == nil {
		t.Fatal("hashed collision accepted")
	}
	// Component assets must be published static files, not private resources.
	if _, err := cicadel.New(staticSettings(), []cicadel.App{{Name: "cards", Resources: files, ComponentAssets: []string{"card.css"}}}); err == nil {
		t.Fatal("private resource accepted as component asset")
	}
	if _, err := cicadel.New(staticSettings(), []cicadel.App{{Name: "cards", Static: files, ComponentAssets: []string{"card.css"}}}); err != nil {
		t.Fatal(err)
	}
	if count, err := a.Static().Collect(context.Background(), t.TempDir()); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
