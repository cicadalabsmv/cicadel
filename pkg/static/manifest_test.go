package static

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func digest(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func testManifest(t *testing.T, base string) *Manifest {
	t.Helper()
	m, err := NewManifest(base, []Source{
		{App: "cards", Files: fstest.MapFS{"card.css": {Data: []byte("card{}")}, "img/logo.svg": {Data: []byte("<svg/>")}, ".env": {Data: []byte("secret")}, ".git/config": {Data: []byte("x")}, "LICENSE": {Data: []byte("MIT")}}},
		{App: "accounts", Files: fstest.MapFS{"card.css": {Data: []byte("other{}")}}},
		{App: "empty"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManifestURLsAreNamespacedAndContentHashed(t *testing.T) {
	m := testManifest(t, "")
	for _, c := range []struct{ app, name, want string }{
		{"cards", "card.css", "/static/cards/card." + digest("card{}")[:12] + ".css"},
		{"accounts", "card.css", "/static/accounts/card." + digest("other{}")[:12] + ".css"},
		{"cards", "img/logo.svg", "/static/cards/img/logo." + digest("<svg/>")[:12] + ".svg"},
		{"cards", "LICENSE", "/static/cards/LICENSE." + digest("MIT")[:12]},
	} {
		got, err := m.URL(c.app, c.name)
		if err != nil || got != c.want {
			t.Fatalf("%s/%s = %q, %v; want %q", c.app, c.name, got, err, c.want)
		}
	}
	for _, missing := range [][2]string{{"cards", ".env"}, {"cards", ".git/config"}, {"cards", "missing.css"}, {"other", "card.css"}} {
		if _, err := m.URL(missing[0], missing[1]); err == nil {
			t.Fatalf("%v resolved", missing)
		}
	}
	if len(m.Files()) != 4 {
		t.Fatalf("files %+v", m.Files())
	}
	cdn, err := NewManifest("https://cdn.example.com/assets/", []Source{{App: "cards", Files: fstest.MapFS{"card.css": {Data: []byte("card{}")}}}})
	if err != nil || cdn.Local() {
		t.Fatal(err)
	}
	if got, _ := cdn.URL("cards", "card.css"); !strings.HasPrefix(got, "https://cdn.example.com/assets/cards/card.") {
		t.Fatal(got)
	}
}

func TestParseURL(t *testing.T) {
	for _, valid := range []string{"", "/static/", "/assets/v1/", "https://cdn.example.com/", "https://cdn.example.com/static/", "http://localhost:9000/s/"} {
		if _, _, err := ParseURL(valid); err != nil {
			t.Fatalf("%q: %v", valid, err)
		}
	}
	for _, invalid := range []string{"/", "static/", "/static", "//cdn.example.com/", "/a/../b/", "/a b/", "/s/?v=1", "ftp://x/", "https://user@cdn.example.com/", "https:///x/", "javascript:alert(1)/", "https://cdn.example.com/a/../"} {
		if _, _, err := ParseURL(invalid); err == nil {
			t.Fatalf("%q accepted", invalid)
		}
	}
}

func TestManifestRejectsInvalidSources(t *testing.T) {
	files := fstest.MapFS{"a.css": {Data: []byte("a")}}
	for name, sources := range map[string][]Source{
		"name":      {{App: "Bad", Files: files}},
		"duplicate": {{App: "a", Files: files}, {App: "a", Files: files}},
		"collision": {{App: "a", Files: fstest.MapFS{"x.css": {Data: []byte("x")}, "x." + digest("x")[:12] + ".css": {Data: []byte("y")}}}},
		"symlink":   {{App: "a", Files: fstest.MapFS{"link.css": {Data: []byte("a.css"), Mode: os.ModeSymlink}}}},
	} {
		if _, err := NewManifest("", sources); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := NewManifest("/", nil); err == nil {
		t.Fatal("root prefix accepted")
	}
}

func TestManifestHandlerCachingAndMethods(t *testing.T) {
	m := testManifest(t, "")
	h := m.Handler()
	hashed, _ := m.URL("cards", "card.css")
	hashed = strings.TrimPrefix(hashed, "/static")
	get := func(method, target string, header map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, nil)
		for k, v := range header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := get("GET", hashed, nil)
	if w.Code != 200 || w.Body.String() != "card{}" || w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("hashed %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	w = get("GET", "/cards/card.css", nil)
	etag := w.Header().Get("ETag")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-cache" || etag != `"`+digest("card{}")+`"` {
		t.Fatalf("authored %d %v", w.Code, w.Header())
	}
	if w = get("GET", "/cards/card.css", map[string]string{"If-None-Match": etag}); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("conditional %d", w.Code)
	}
	if w = get("HEAD", hashed, nil); w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("head %d", w.Code)
	}
	if w = get("POST", hashed, nil); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("post %d", w.Code)
	}
	for _, path := range []string{"/cards/.env", "/cards/.git/config", "/cards/", "/cards", "/cards/img", "/cards/../cards/card.css", "/missing/card.css", "/"} {
		if w = get("GET", path, nil); w.Code != 404 {
			t.Fatalf("%s %d", path, w.Code)
		}
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRecorder()
			h.ServeHTTP(r, httptest.NewRequest("GET", hashed, nil))
			if r.Code != 200 || r.Body.String() != "card{}" {
				t.Errorf("concurrent %d", r.Code)
			}
		}()
	}
	wg.Wait()
}

func TestURLFromContext(t *testing.T) {
	m := testManifest(t, "")
	if _, err := URL(context.Background(), "cards", "card.css"); err == nil {
		t.Fatal("missing manifest resolved")
	}
	want, _ := m.URL("cards", "card.css")
	if got, err := URL(WithManifest(context.Background(), m), "cards", "card.css"); err != nil || got != want {
		t.Fatal(got, err)
	}
}

func TestCollectWritesHashedFilesAndManifest(t *testing.T) {
	m := testManifest(t, "")
	dir := filepath.Join(t.TempDir(), "public")
	count, err := m.Collect(context.Background(), dir)
	if err != nil || count != 4 {
		t.Fatal(count, err)
	}
	hashed, _ := m.URL("cards", "card.css")
	for name, want := range map[string]string{"cards/card.css": "card{}", strings.TrimPrefix(hashed, "/static/"): "card{}", "accounts/card.css": "other{}"} {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || string(data) != want {
			t.Fatalf("%s %q %v", name, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "cards", ".env")); !os.IsNotExist(err) {
		t.Fatal("dotfile collected")
	}
	var manifest struct {
		Version int
		Files   map[string]string
	}
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Version != 1 || manifest.Files["cards/card.css"] != strings.TrimPrefix(hashed, "/static/") {
		t.Fatalf("%s %v", data, err)
	}
	// Re-collecting is idempotent; a new release keeps the previous hashed file.
	if _, err := m.Collect(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	next, _ := NewManifest("", []Source{{App: "cards", Files: fstest.MapFS{"card.css": {Data: []byte("card{v2}")}}}})
	if _, err := next.Collect(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "cards", "card.css")); string(data) != "card{v2}" {
		t.Fatal(string(data))
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(hashed, "/static/")))); err != nil {
		t.Fatal("previous hashed file removed", err)
	}
	// A hashed path holding different bytes signals corruption and stops collection.
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(hashed, "/static/"))), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Collect(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Collect(ctx, t.TempDir()); err == nil {
		t.Fatal("canceled collect succeeded")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "cards"))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-cicadel") {
			t.Fatal("temporary file left behind")
		}
	}
}

func TestCollectDetectsSourceChanges(t *testing.T) {
	files := fstest.MapFS{"a.css": {Data: []byte("a")}}
	m, err := NewManifest("", []Source{{App: "a", Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	files["a.css"] = &fstest.MapFile{Data: []byte("changed")}
	if _, err := m.Collect(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Fatal(err)
	}
}
