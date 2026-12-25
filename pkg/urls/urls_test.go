package urls

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutes(t *testing.T) {
	r, e := New(Include("/articles", "articles", Path("GET", "/{id}", "detail", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(r.PathValue("id"))) }))...)
	if e != nil {
		t.Fatal(e)
	}
	p, e := r.Reverse("articles:detail", map[string]string{"id": "hello world"})
	if e != nil || p != "/articles/hello%20world" {
		t.Fatalf("%s %v", p, e)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
	if w.Body.String() != "hello world" {
		t.Fatal(w.Body.String())
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", p, nil))
	if w.Code != 405 {
		t.Fatal(w.Code)
	}
	if _, e = r.Reverse("articles:detail", map[string]string{"id": "../secret"}); e == nil {
		t.Fatal("unsafe path accepted")
	}
}
func TestConflicts(t *testing.T) {
	h := func(http.ResponseWriter, *http.Request) {}
	for _, rs := range [][]Route{{Path("GET", "/", "same", h), Path("POST", "/", "same", h)}, {Path("GET", "/{id}", "one", h), Path("GET", "/{name}", "two", h)}} {
		if _, e := New(rs...); e == nil {
			t.Fatal("conflict accepted")
		}
	}
}
func FuzzReverse(f *testing.F) {
	f.Add("hello")
	f.Add("../x")
	r, _ := New(Path("GET", "/{id}", "item", func(http.ResponseWriter, *http.Request) {}))
	f.Fuzz(func(t *testing.T, v string) {
		p, e := r.Reverse("item", map[string]string{"id": v})
		if e == nil {
			req := httptest.NewRequest("GET", p, nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatalf("unroutable reversal %q: %d", p, w.Code)
			}
		}
	})
}
func BenchmarkRouter(b *testing.B) {
	r, _ := New(Path("GET", "/items/{id}", "item", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	req := httptest.NewRequest("GET", "/items/42", nil)
	b.ReportAllocs()
	for b.Loop() {
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
}
func BenchmarkStandardMux(b *testing.B) {
	r := http.NewServeMux()
	r.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	req := httptest.NewRequest("GET", "/items/42", nil)
	b.ReportAllocs()
	for b.Loop() {
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
}

func TestReverseFromContext(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	r, err := New(Path("GET", "/", "home", ok), Path("GET", "/posts/{id}/{slug}/", "post", ok))
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRouter(t.Context(), r)
	if RouterFrom(ctx) != r || RouterFrom(t.Context()) != nil {
		t.Fatal("router not carried")
	}
	if p, err := Reverse(ctx, "post", "id", "7", "slug", "a/b?"); err == nil {
		t.Fatal("slash in parameter accepted", p)
	}
	if p, err := Reverse(ctx, "post", "slug", "a b", "id", "7"); err != nil || p != "/posts/7/a%20b/" {
		t.Fatal(p, err)
	}
	for name, params := range map[string][]string{"odd": {"id"}, "repeated": {"id", "1", "id", "2", "slug", "x"}, "missing": {"id", "1"}, "extra": {"id", "1", "slug", "x", "z", "1"}} {
		if _, err := Reverse(ctx, "post", params...); err == nil {
			t.Errorf("%s parameters accepted", name)
		}
	}
	if _, err := Reverse(ctx, "nope"); err == nil || !strings.Contains(err.Error(), `unknown route "nope"`) {
		t.Fatal(err)
	}
	if _, err := Reverse(t.Context(), "home"); err == nil {
		t.Fatal("reverse without router accepted")
	}
	var current, namespace string
	scoped, err := New(Include("/blog", "blog", Path("GET", "/", "index", func(w http.ResponseWriter, r *http.Request) {
		current, namespace = Current(r.Context()), Namespace(r.Context())
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	scoped.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/blog/", nil))
	if current != "blog:index" || namespace != "blog" || Current(t.Context()) != "" || Namespace(t.Context()) != "" {
		t.Fatal(current, namespace)
	}
}

func TestConflictNamesBothRoutes(t *testing.T) {
	h := func(http.ResponseWriter, *http.Request) {}
	for _, rs := range [][]Route{
		{Path("GET", "/{id}", "blog:detail", h), Path("GET", "/{slug}", "shop:detail", h)},
		{Path("GET", "/feed/", "blog:feed", h), Path("GET", "/feed/", "shop:feed", h)},
	} {
		_, e := New(rs...)
		if e == nil {
			t.Fatal("conflict accepted")
		}
		want := `route "` + rs[1].Name + `" conflicts with route "` + rs[0].Name + `"`
		if !strings.Contains(e.Error(), want) {
			t.Fatalf("error %q does not contain %q", e, want)
		}
	}
}

func BenchmarkRouterWithFallback(b *testing.B) {
	noop := func(http.ResponseWriter, *http.Request) {}
	r, err := New(
		Path("GET", "/blog/{year:int}/{slug:slug}/", "blog:post", noop),
		NotFound("/", "not-found", noop),
		MethodNotAllowed("/", "method-not-allowed", noop),
	)
	if err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/blog/2026/hello-world/", nil)
	b.ResetTimer()
	for range b.N {
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
}

func BenchmarkRouterReverse(b *testing.B) {
	noop := func(http.ResponseWriter, *http.Request) {}
	r, err := New(Path("GET", "/blog/{year:int}/{slug:slug}/", "blog:post", noop))
	if err != nil {
		b.Fatal(err)
	}
	ctx := WithRouter(b.Context(), r)
	b.ResetTimer()
	for range b.N {
		if _, err := Reverse(ctx, "blog:post", "year", "2026", "slug", "hello-world"); err != nil {
			b.Fatal(err)
		}
	}
}
