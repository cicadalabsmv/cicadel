package urls

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
)

func TestTypedConvertersAndMultiSegmentPaths(t *testing.T) {
	yearRe := regexp.MustCompile(`^[0-9]{4}$`)
	var gotID int64
	var gotUUID fields.UUID
	var gotSlug, gotFile, gotYear string

	r, err := NewWith(Options{
		Converters: map[string]Converter{
			"year": {Match: yearRe.MatchString},
		},
	},
		Path("GET", "/posts/{id:int}", "post", func(w http.ResponseWriter, req *http.Request) {
			id, err := Int(req, "id")
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			gotID = id
			w.WriteHeader(200)
		}),
		Path("GET", "/tags/{slug:slug}", "tag", func(w http.ResponseWriter, req *http.Request) {
			gotSlug = Param(req, "slug")
			w.WriteHeader(200)
		}),
		Path("GET", "/objects/{id:uuid}", "object", func(w http.ResponseWriter, req *http.Request) {
			u, err := UUID(req, "id")
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			gotUUID = u
			w.WriteHeader(200)
		}),
		Path("GET", "/archive/{year:year}/{slug:str}", "archive", func(w http.ResponseWriter, req *http.Request) {
			gotYear = Param(req, "year")
			w.WriteHeader(200)
		}),
		Path("GET", "/docs/{filepath:path}", "doc", func(w http.ResponseWriter, req *http.Request) {
			gotFile = Param(req, "filepath")
			w.WriteHeader(200)
		}),
		Path("GET", "/files/{rel...}", "file", func(w http.ResponseWriter, req *http.Request) {
			gotFile = Param(req, "rel")
			w.WriteHeader(200)
		}),
	)
	if err != nil {
		t.Fatalf("NewWith: %v", err)
	}
	if len(r.Routes()) != 6 {
		t.Fatalf("expected 6 routes, got %d", len(r.Routes()))
	}
	for _, tc := range []struct {
		path string
		want []RouteParam
	}{
		{"/posts/{id:int}", []RouteParam{{Name: "id", Converter: "int"}}},
		{"/archive/{year:year}/{slug:str}", []RouteParam{{Name: "year", Converter: "year"}, {Name: "slug", Converter: "str"}}},
		{"/docs/{filepath:path}", []RouteParam{{Name: "filepath", Converter: "path", Wildcard: true}}},
		{"/files/{rel...}", []RouteParam{{Name: "rel", Converter: "path", Wildcard: true}}},
		{"/plain/{name}", []RouteParam{{Name: "name"}}},
		{"/static/", nil},
	} {
		got := ParseParams(tc.path)
		if len(got) != len(tc.want) {
			t.Fatalf("ParseParams(%q) = %+v, want %+v", tc.path, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("ParseParams(%q)[%d] = %+v, want %+v", tc.path, i, got[i], tc.want[i])
			}
		}
	}

	// Valid dispatch and reversal for int, slug, uuid, custom year, and multi-segment paths.
	u := fields.NewUUID()
	cases := []struct {
		route  string
		params map[string]string
		want   string
	}{
		{"post", map[string]string{"id": "42"}, "/posts/42"},
		{"tag", map[string]string{"slug": "go-1_26"}, "/tags/go-1_26"},
		{"object", map[string]string{"id": u.String()}, "/objects/" + u.String()},
		{"archive", map[string]string{"year": "2026", "slug": "hello world"}, "/archive/2026/hello%20world"},
		{"doc", map[string]string{"filepath": "guides/v1/getting started.md"}, "/docs/guides/v1/getting%20started.md"},
		{"file", map[string]string{"rel": "a/b/c.txt"}, "/files/a/b/c.txt"},
	}
	for _, tc := range cases {
		p, err := r.Reverse(tc.route, tc.params)
		if err != nil || p != tc.want {
			t.Fatalf("Reverse(%s): got %q %v, want %q", tc.route, p, err, tc.want)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 {
			t.Fatalf("GET %s: status %d", p, w.Code)
		}
	}
	if gotID != 42 || gotSlug != "go-1_26" || gotUUID != u || gotYear != "2026" || gotFile != "a/b/c.txt" {
		t.Fatalf("unexpected captured values: id=%d slug=%q uuid=%s year=%q file=%q", gotID, gotSlug, gotUUID, gotYear, gotFile)
	}

	// Converter mismatches return 404 on dispatch.
	for _, badPath := range []string{
		"/posts/not-a-number",
		"/posts/-5",
		"/tags/bad%20space",
		"/objects/not-a-uuid",
		"/archive/26/ok",
		"/docs/a/%2e%2e/secret",
		"/docs/a/b/",
		"/files/",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", badPath, nil))
		if w.Code != 404 {
			t.Errorf("GET %s: got %d, want 404", badPath, w.Code)
		}
	}

	// Converter mismatches fail Reverse explicitly.
	for _, bad := range []struct {
		route  string
		params map[string]string
	}{
		{"post", map[string]string{"id": "abc"}},
		{"post", map[string]string{"id": "-1"}},
		{"tag", map[string]string{"slug": "has space"}},
		{"object", map[string]string{"id": "1234"}},
		{"archive", map[string]string{"year": "20260", "slug": "x"}},
		{"doc", map[string]string{"filepath": ""}},
		{"doc", map[string]string{"filepath": "/leading"}},
		{"doc", map[string]string{"filepath": "trailing/"}},
		{"doc", map[string]string{"filepath": "a/../b"}},
		{"file", map[string]string{"rel": "a//b"}},
	} {
		if p, err := r.Reverse(bad.route, bad.params); err == nil {
			t.Errorf("Reverse(%s, %v) succeeded with %q", bad.route, bad.params, p)
		}
	}
}

func TestInvalidConverterDefinitionsRejected(t *testing.T) {
	ok := func(http.ResponseWriter, *http.Request) {}
	if _, err := New(Path("GET", "/items/{id:unknown}", "item", ok)); err == nil {
		t.Fatal("accepted unknown converter")
	}
	if _, err := New(Path("GET", "/docs/{p:path}/tail", "doc", ok)); err == nil {
		t.Fatal("accepted non-final multi-segment parameter")
	}
	if _, err := New(Path("GET", "/docs/{p...}/tail", "doc", ok)); err == nil {
		t.Fatal("accepted non-final wildcard parameter")
	}
	if _, err := New(Path("GET", "/a/{id}/{id}", "dup", ok)); err == nil {
		t.Fatal("accepted duplicate parameter name")
	}
	if _, err := NewWith(Options{Converters: map[string]Converter{"path": {Match: func(string) bool { return true }}}}); err == nil {
		t.Fatal("allowed overriding reserved path converter")
	}
	if _, err := NewWith(Options{Converters: map[string]Converter{"BadName": {Match: func(string) bool { return true }}}}); err == nil {
		t.Fatal("accepted invalid converter name")
	}
	if _, err := NewWith(Options{Converters: map[string]Converter{"custom": {}}}); err == nil {
		t.Fatal("accepted converter with nil Match")
	}
}

func FuzzMultiSegmentPath(f *testing.F) {
	f.Add("a/b/c.txt")
	f.Add("../secret")
	f.Add("dir/file name.pdf")
	f.Add("")
	r, err := New(Path("GET", "/files/{rel:path}", "file", func(http.ResponseWriter, *http.Request) {}))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, v string) {
		p, err := r.Reverse("file", map[string]string{"rel": v})
		if err == nil {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
			if w.Code != 200 {
				t.Fatalf("unroutable multi-segment reversal %q: %d", p, w.Code)
			}
		}
	})
}
