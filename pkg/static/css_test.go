package static

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func hashed(name, data string) string { return hashedName(name, digest(data)) }

func TestStylesheetReferencesPointAtHashedNames(t *testing.T) {
	font, logo, shared := "FONT", "<svg/>", "shared{}"
	base := `@import "reset.css";
@font-face { font-family: X; src: url(../fonts/x.woff2) format("woff2"), url('../fonts/x.woff2?#iefix'); }
.logo { background: url( "/static/core/img/logo.svg#mark" ); }
.shared { background: url(../../brand/shared.css); }
.keep { background: url(data:image/png;base64,AAAA), url(https://cdn.example/x.png), url(missing.png), url(/other/x.png), url(#f); }`
	m, err := NewManifest("", []Source{
		{App: "core", Files: fstest.MapFS{
			"css/site.css":    {Data: []byte(base)},
			"css/reset.css":   {Data: []byte(`body{background:url("../img/logo.svg")}`)},
			"fonts/x.woff2":   {Data: []byte(font)},
			"img/logo.svg":    {Data: []byte(logo)},
			"img/unused.webp": {Data: []byte("u")},
		}},
		{App: "brand", Files: fstest.MapFS{"shared.css": {Data: []byte(shared)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reset := `body{background:url("../img/` + hashed("logo.svg", logo) + `")}`
	want := `@import "` + hashed("reset.css", reset) + `";
@font-face { font-family: X; src: url(../fonts/` + hashed("x.woff2", font) + `) format("woff2"), url('../fonts/` + hashed("x.woff2", font) + `?#iefix'); }
.logo { background: url( "/static/core/img/` + hashed("logo.svg", logo) + `#mark" ); }
.shared { background: url(../../brand/` + hashed("shared.css", shared) + `); }
.keep { background: url(data:image/png;base64,AAAA), url(https://cdn.example/x.png), url(missing.png), url(/other/x.png), url(#f); }`

	url, err := m.URL("core", "css/site.css")
	if err != nil {
		t.Fatal(err)
	}
	if wantURL := "/static/core/css/" + hashed("site.css", want); url != wantURL {
		t.Fatalf("site.css URL = %s, want %s (hash over rewritten content)", url, wantURL)
	}
	// Both the hashed and the authored name serve the rewritten stylesheet.
	for _, p := range []string{strings.TrimPrefix(url, "/static/"), "core/css/site.css"} {
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+p, nil))
		body, _ := io.ReadAll(rec.Body)
		if rec.Code != http.StatusOK || string(body) != want {
			t.Fatalf("GET %s = %d\n%s\nwant\n%s", p, rec.Code, body, want)
		}
	}
	// A request for a rewritten stylesheet's hashed name works for ranges too.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/"+strings.TrimPrefix(url, "/static/"), nil)
	req.Header.Set("Range", "bytes=0-6")
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != want[:7] {
		t.Fatalf("range = %d %q", rec.Code, rec.Body.String())
	}

	// Collect writes the rewritten content and its hashed name.
	dir := t.TempDir()
	if _, err := m.Collect(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "core", "css", hashed("site.css", want)))
	if err != nil || string(got) != want {
		t.Fatalf("collected %q, %v", got, err)
	}

	// Changing a font changes the stylesheet's hashed name.
	m2, err := NewManifest("", []Source{{App: "core", Files: fstest.MapFS{
		"css/site.css":  {Data: []byte(`a{src:url(../fonts/x.woff2)}`)},
		"fonts/x.woff2": {Data: []byte("FONT v2")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	m3, err := NewManifest("", []Source{{App: "core", Files: fstest.MapFS{
		"css/site.css":  {Data: []byte(`a{src:url(../fonts/x.woff2)}`)},
		"fonts/x.woff2": {Data: []byte("FONT v3")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := m2.URL("core", "css/site.css")
	b, _ := m3.URL("core", "css/site.css")
	if a == b {
		t.Fatalf("stylesheet hash did not follow its font: %s", a)
	}
}

func TestStylesheetCDNPrefixAndCycles(t *testing.T) {
	m, err := NewManifest("https://cdn.example.com/assets/", []Source{{App: "core", Files: fstest.MapFS{
		"site.css": {Data: []byte(`a{background:url(https://cdn.example.com/assets/core/a.png)}`)},
		"a.png":    {Data: []byte("png")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := m.byName["core/site.css"].content()
	if want := `a{background:url(https://cdn.example.com/assets/core/` + hashed("a.png", "png") + `)}`; string(data) != want {
		t.Fatalf("got %s want %s", data, want)
	}
	_, err = NewManifest("", []Source{{App: "core", Files: fstest.MapFS{
		"a.css": {Data: []byte(`@import "b.css";`)},
		"b.css": {Data: []byte(`@import url(a.css);`)},
	}}})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle error = %v", err)
	}
	// A stylesheet that references itself is left unchanged rather than looping.
	if _, err := NewManifest("", []Source{{App: "core", Files: fstest.MapFS{"a.css": {Data: []byte(`a{b:url(a.css)}`)}}}}); err != nil {
		t.Fatal(err)
	}
}
