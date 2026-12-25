package static_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestManifestPrecompressedGzipAndCollect(t *testing.T) {
	t.Parallel()
	css := strings.Repeat(".card { display: flex; gap: 1rem; color: #112233; }\n", 20)
	tiny := "body{color:red}"
	png := bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x42, 0x77}, 80)

	m, err := static.NewManifest("/static/", []static.Source{{
		App: "ui",
		Files: fstest.MapFS{
			"css/app.css":  {Data: []byte(css)},
			"css/tiny.css": {Data: []byte(tiny)},
			"img/pic.png":  {Data: png},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	files := m.Files()
	if len(files) != 3 {
		t.Fatalf("expected 3 files, got %d", len(files))
	}
	byName := map[string]static.File{}
	for _, f := range files {
		byName[f.Name] = f
	}
	if byName["css/app.css"].GzipSize <= 0 || byName["css/app.css"].GzipSize >= byName["css/app.css"].Size {
		t.Fatalf("expected precompressed app.css smaller than raw: %+v", byName["css/app.css"])
	}
	if byName["css/tiny.css"].GzipSize != 0 {
		t.Fatalf("tiny file should not be precompressed: %+v", byName["css/tiny.css"])
	}
	if byName["img/pic.png"].GzipSize != 0 {
		t.Fatalf("png file should not be precompressed: %+v", byName["img/pic.png"])
	}

	// Find exact and substring queries.
	if found := m.Find("ui/css/app.css"); len(found) != 1 || found[0].Name != "css/app.css" {
		t.Fatalf("exact Find failed: %+v", found)
	}
	if found := m.Find("CSS/"); len(found) != 2 {
		t.Fatalf("substring Find failed: %+v", found)
	}

	handler := m.Handler()
	hashedURL, err := m.URL("ui", "css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	relHashed := strings.TrimPrefix(hashedURL, "/static")

	// Request with Accept-Encoding: gzip receives precompressed body, gzip ETag and Vary.
	req := httptest.NewRequest(http.MethodGet, relHashed, nil)
	req.Header.Set("Accept-Encoding", "br, gzip;q=0.8")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("gzip status = %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !strings.Contains(res.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: Accept-Encoding: %v", res.Header.Values("Vary"))
	}
	if !strings.Contains(res.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("Content-Type = %q, want text/css", res.Header.Get("Content-Type"))
	}
	etagGzip := res.Header.Get("ETag")
	if !strings.HasSuffix(etagGzip, `-gzip"`) {
		t.Fatalf("expected encoding-distinct ETag, got %q", etagGzip)
	}
	gr, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(decoded) != css {
		t.Fatalf("decompressed mismatch: err=%v len=%d", err, len(decoded))
	}

	// Conditional 304 with gzip ETag works.
	req304 := httptest.NewRequest(http.MethodGet, relHashed, nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", etagGzip)
	rec304 := httptest.NewRecorder()
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching gzip ETag, got %d", rec304.Code)
	}

	// Explicit gzip;q=0 refuses gzip and serves raw bytes with raw ETag.
	reqQ0 := httptest.NewRequest(http.MethodGet, relHashed, nil)
	reqQ0.Header.Set("Accept-Encoding", "gzip;q=0, *;q=0.5")
	recQ0 := httptest.NewRecorder()
	handler.ServeHTTP(recQ0, reqQ0)
	if recQ0.Header().Get("Content-Encoding") != "" {
		t.Fatalf("gzip;q=0 unexpectedly compressed: %q", recQ0.Header().Get("Content-Encoding"))
	}
	if recQ0.Body.String() != css {
		t.Fatalf("raw body mismatch")
	}
	if !strings.Contains(recQ0.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("uncompressed compressible asset must still advertise Vary: Accept-Encoding")
	}

	// Range requests bypass precompressed body so byte offsets match uncompressed resource.
	reqRange := httptest.NewRequest(http.MethodGet, relHashed, nil)
	reqRange.Header.Set("Accept-Encoding", "gzip")
	reqRange.Header.Set("Range", "bytes=0-4")
	recRange := httptest.NewRecorder()
	handler.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent || recRange.Header().Get("Content-Encoding") != "" || recRange.Body.String() != ".card" {
		t.Fatalf("range response: code=%d enc=%q body=%q", recRange.Code, recRange.Header().Get("Content-Encoding"), recRange.Body.String())
	}

	// CollectWithOptions(Compress: true) writes .gz sidecars for compressible assets only.
	dir := t.TempDir()
	count, err := m.CollectWithOptions(t.Context(), dir, static.CollectOptions{Compress: true})
	if err != nil || count != 3 {
		t.Fatalf("CollectWithOptions: count=%d err=%v", count, err)
	}
	gzPath := filepath.Join(dir, "ui", filepath.FromSlash(byName["css/app.css"].Hashed)+".gz")
	if _, err := os.Stat(gzPath); err != nil {
		t.Fatalf("missing hashed .gz sidecar %s: %v", gzPath, err)
	}
	authoredGZ := filepath.Join(dir, "ui", "css", "app.css.gz")
	if _, err := os.Stat(authoredGZ); err != nil {
		t.Fatalf("missing authored .gz sidecar %s: %v", authoredGZ, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ui", "img", "pic.png.gz")); !os.IsNotExist(err) {
		t.Fatalf("unexpected .gz sidecar for png: %v", err)
	}
}

func TestHTMXPublishedViaAppStatic(t *testing.T) {
	t.Parallel()
	app := apptest.New(t, apptest.Settings(), []cicadel.App{
		{Name: "htmx", Static: htmx.Static()},
		{
			Name: "site",
			Routes: []urls.Route{
				urls.Path("GET", "/", "index", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					_ = htmx.ScriptFrom(r.Context()).Render(r.Context(), w)
				}),
			},
		},
	})
	client := apptest.NewClient(app)
	res := client.Get(t, "/").Status(t, 200)
	hashed, err := app.Static().URL("htmx", htmx.AssetName)
	if err != nil {
		t.Fatal(err)
	}
	res.Contains(t, `<script src="`+hashed+`" defer></script>`)

	// Request the hashed htmx runtime with gzip enabled.
	jsRes := client.Request(t, http.MethodGet, hashed, nil, http.Header{"Accept-Encoding": {"gzip"}}).
		Status(t, 200).
		Header(t, "Content-Encoding", "gzip").
		HeaderContains(t, "Cache-Control", "immutable")
	gr, err := gzip.NewReader(bytes.NewReader(jsRes.Body))
	if err != nil {
		t.Fatalf("decompress htmx: %v", err)
	}
	body, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || len(body) == 0 {
		t.Fatalf("empty htmx body: err=%v", err)
	}
}
