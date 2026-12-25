package flash_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
)

// TestMiddlewareFromContext follows the standard project's wiring: the store is
// installed for every route, handlers reach it through the request context, and
// an inner accounts-style LoadAndSave of the same sessions does not save twice.
func TestMiddlewareFromContext(t *testing.T) {
	sessions := security.NewSessions(memstore.New(), false)
	messages := flash.New(sessions)
	mux := http.NewServeMux()
	mux.Handle("POST /notes", sessions.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if flash.From(r.Context()) != messages {
			t.Error("store not in context")
		}
		if err := flash.From(r.Context()).Success(r.Context(), "Note created"); err != nil {
			t.Error(err)
		}
		http.Redirect(w, r, "/notes", http.StatusSeeOther)
	})))
	mux.HandleFunc("GET /notes", func(w http.ResponseWriter, r *http.Request) {
		pending, err := flash.From(r.Context()).Pop(r.Context())
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		page := layout.Page.Call(layout.Props{Title: "Notes", Messages: pending}, layout.Slots{Children: ui.Text("list")})
		if err := (ui.Renderer{}).HTML(r.Context(), w, 200, page); err != nil {
			t.Error(err)
		}
	})
	var setCookies []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		messages.Middleware(mux).ServeHTTP(w, r)
		setCookies = append(setCookies, len(w.Header().Values("Set-Cookie")))
	}))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	res, err := client.Post(server.URL+"/notes", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := read(t, res)
	if !strings.Contains(body, `<main><ul aria-label="Messages"><li role="status" data-level="success">Note created</li></ul>list</main>`) {
		t.Fatal(body)
	}
	if setCookies[0] != 1 {
		t.Fatalf("POST wrote %d session cookies, want 1", setCookies[0])
	}
	res, err = client.Get(server.URL + "/notes")
	if err != nil {
		t.Fatal(err)
	}
	if body := read(t, res); strings.Contains(body, "Note created") {
		t.Fatal("message shown twice")
	}
}

func TestFromWithoutMiddleware(t *testing.T) {
	ctx := context.Background()
	m := flash.From(ctx)
	if m != nil {
		t.Fatal("unexpected store")
	}
	if err := m.Success(ctx, "x"); !errors.Is(err, flash.ErrNoStore) {
		t.Fatal(err)
	}
	for _, read := range []func(context.Context) ([]flash.Message, error){m.Pop, m.Peek} {
		if pending, err := read(ctx); err != nil || pending != nil {
			t.Fatal(pending, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Middleware accepted a store without sessions")
		}
	}()
	flash.New(nil).Middleware(http.NotFoundHandler())
}
