package cicadeltest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// CIC-012: ServeHTTP answers 503 until Start has run and again after Close.
func TestServeHTTPRequiresStart(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	home := urls.Path("GET", "/", "home", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	get := func(a *cicadel.Application) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequest("GET", "http://localhost/", nil))
		return rec
	}

	// An app with a Start hook, a manifest, package settings or checks must
	// be started before it serves.
	hooked, err := cicadel.New(s, []cicadel.App{{Name: "site", Routes: []urls.Route{home}, Start: func(context.Context) (cicadel.Cleanup, error) { return nil, nil }}})
	if err != nil {
		t.Fatal(err)
	}
	if rec := get(hooked); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "Application is not running") {
		t.Fatalf("before Start: %d %q", rec.Code, rec.Body.String())
	}
	if err := hooked.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rec := get(hooked); rec.Code != 204 {
		t.Fatalf("after Start: %d", rec.Code)
	}
	if err := hooked.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec := get(hooked); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("after Close: %d", rec.Code)
	}

	// An application with nothing to start serves immediately.
	plain, err := cicadel.New(s, []cicadel.App{{Name: "site", Routes: []urls.Route{home}}})
	if err != nil {
		t.Fatal(err)
	}
	if rec := get(plain); rec.Code != 204 {
		t.Fatalf("no-hook application before Start: %d", rec.Code)
	}
}
