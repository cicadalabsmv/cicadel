package cicadeltest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOrder(t *testing.T) {
	apps, e := cicadel.Order([]cicadel.App{{Name: "second", DependsOn: []string{"first"}}, {Name: "first"}})
	if e != nil || apps[0].Name != "first" {
		t.Fatal(e)
	}
	for _, apps := range [][]cicadel.App{{{Name: "a", DependsOn: []string{"b"}}}, {{Name: "a", DependsOn: []string{"b"}}, {Name: "b", DependsOn: []string{"a"}}}, {{Name: "a"}, {Name: "a"}}} {
		if _, e := cicadel.Order(apps); e == nil {
			t.Fatal("invalid dependencies accepted")
		}
	}
}
func TestHostAndShutdown(t *testing.T) {
	s := settings.Defaults()
	s.AllowedHosts = []string{"localhost"}
	a, e := cicadel.New(s, []cicadel.App{{Name: "test", Routes: []urls.Route{urls.Path("GET", "/", "home", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}}})
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "http://evil.test/", nil))
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx, l) }()
	cancel()
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown blocked")
	}
}

func TestLimitsAndMiddlewareOrder(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	s.MaxBodyBytes = 4
	var sequence []string
	mw := func(name string) cicadel.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sequence = append(sequence, name); next.ServeHTTP(w, r) })
		}
	}
	a, e := cicadel.New(s, []cicadel.App{{Name: "forms", Routes: []urls.Route{urls.Path("POST", "/", "form", func(w http.ResponseWriter, r *http.Request) {
		if e := r.ParseForm(); e != nil {
			w.WriteHeader(413)
			return
		}
		w.WriteHeader(204)
	})}}}, mw("first"), mw("second"))
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader("value=oversized"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != 413 || strings.Join(sequence, ",") != "first,second" {
		t.Fatal(w.Code, sequence)
	}
}
