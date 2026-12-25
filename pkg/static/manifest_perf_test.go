package static

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"": false, "br, deflate": false, "xgzip": false,
		"gzip, deflate, br": true, " * ; q=0.1 ": true,
		"gzip;q=0, *;q=1": false, "*;q=0, GZip;Q=0.001": true,
		"gzip;q=0, gzip;q=1": true, "gzip;q=1, gzip;q=0": true,
		"gzip;q=bogus": false, "gzip;q=1.1": false, "gzip;q=-1": false,
		"gzip;q=bogus,*": true, "gzip;q=0.000": false,
		", GZIP ; foo ; Q=0.5,": true,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("%q = %v, want %v", header, got, want)
		}
	}
	if n := testing.AllocsPerRun(100, func() { acceptsGzip("br, GZip;q=0.8, *;q=0") }); n != 0 {
		t.Fatalf("Accept-Encoding scan allocated %v times", n)
	}
}

// Hide ReadFile and Seek to exercise the most expensive revalidation path.
type countedSource struct {
	fs.FS
	opens atomic.Int32
}

func (s *countedSource) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil || name == "." {
		return f, err
	}
	s.opens.Add(1)
	return struct{ fs.File }{f}, nil
}

func TestManifestSingleReadAndConditionalServing(t *testing.T) {
	raw := bytes.Repeat([]byte("const a = 1;\n"), 100)
	src := &countedSource{FS: fstest.MapFS{
		"app.js":    {Data: raw},
		"theme.css": {Data: []byte("a{background:url(logo)}")},
		"logo":      {Data: bytes.Repeat([]byte("L"), 600)},
	}}
	m, err := NewManifest("", []Source{{App: "site", Files: src}})
	if err != nil {
		t.Fatal(err)
	}
	if n := src.opens.Swap(0); n != 3 {
		t.Fatalf("construction opened %d files", n)
	}
	e := m.byName["site/app.js"]
	if logo := m.byName["site/logo"]; logo.Size != 600 || logo.Digest != digest(strings.Repeat("L", 600)) || logo.contentType != "text/plain; charset=utf-8" {
		t.Fatalf("sniffed asset: %+v", logo)
	}
	for _, tc := range []struct {
		method, name, encoding, match, noneMatch, byteRange string
		wantOpens                                           int32
	}{
		{"GET", e.authoredPath, "", "", e.etag, "", 0},
		{"HEAD", e.hashedPath, "", "", `"old", W/` + e.etag, "", 0},
		{"GET", e.hashedPath, "gzip", "", "*", "bytes=1-3", 0},
		{"GET", e.authoredPath, "", `"other"`, e.etag, "", 0},
		{"GET", e.hashedPath, "gzip", "", "", "", 0},
		{"HEAD", e.authoredPath, "gzip", "", "", "", 0},
		{"GET", e.hashedPath, "gzip", "", e.gzipETag, "", 0},
		{"GET", e.authoredPath, "gzip", `"other"`, "", "", 0},
		{"GET", e.hashedPath, "", "", e.gzipETag, "bytes=1-3", 1},
		{"GET", e.authoredPath, "", "", `"other"`, "", 1},
	} {
		req := httptest.NewRequest(tc.method, "/"+tc.name, nil)
		req.Header.Set("Accept-Encoding", tc.encoding)
		req.Header.Set("If-Match", tc.match)
		req.Header.Set("If-None-Match", tc.noneMatch)
		req.Header.Set("Range", tc.byteRange)
		got, want := httptest.NewRecorder(), httptest.NewRecorder()
		m.Handler().ServeHTTP(got, req)
		data := raw
		h := want.Header()
		h.Set("Vary", "Accept-Encoding")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		if tc.name == e.hashedPath {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		h.Set("ETag", e.etag)
		if tc.encoding == "gzip" && tc.byteRange == "" {
			h.Set("Content-Encoding", "gzip")
			h.Set("Content-Type", e.contentType)
			h.Set("ETag", e.gzipETag)
			data = e.gzipData
		}
		http.ServeContent(want, req, e.Name, time.Time{}, bytes.NewReader(data))
		if got.Code != want.Code || !reflect.DeepEqual(got.Header(), want.Header()) || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
			t.Errorf("%+v: got %d %v, want %d %v", tc, got.Code, got.Header(), want.Code, want.Header())
		}
		if n := src.opens.Swap(0); n != tc.wantOpens {
			t.Errorf("%+v opened %d files", tc, n)
		}
	}
}

func TestCDNCollectionReusesMatchingOutputs(t *testing.T) {
	raw := bytes.Repeat([]byte("export const a = 1;\n"), 5000)
	m, err := NewManifest("https://cdn.example/assets/", []Source{{App: "site", Files: fstest.MapFS{"app.js": {Data: raw}}}})
	if err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	gz, err := gzip.NewWriterLevel(&encoded, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	f := m.Files()[0]
	if f.GzipSize != int64(encoded.Len()) {
		t.Fatalf("gzip size %d, want %d", f.GzipSize, encoded.Len())
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/site/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	m.Handler().ServeHTTP(rec, req)
	if !bytes.Equal(rec.Body.Bytes(), encoded.Bytes()) {
		t.Fatal("CDN handler gzip mismatch")
	}
	dir := t.TempDir()
	collect := func() {
		t.Helper()
		if n, err := m.CollectWithOptions(t.Context(), dir, CollectOptions{Compress: true}); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	collect()
	old := time.Unix(1234567890, 0)
	paths := []string{"site/app.js", "site/" + f.Hashed, "site/app.js.gz", "site/" + f.Hashed + ".gz", "manifest.json"}
	for _, name := range paths {
		if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	collect()
	for _, name := range paths {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
			t.Errorf("%s was rewritten: %v", name, err)
		}
		if strings.HasSuffix(name, ".gz") {
			if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, encoded.Bytes()) {
				t.Fatalf("%s gzip mismatch: %v", name, err)
			}
		}
	}
	// Same size and timestamp do not make an authored file trustworthy.
	rawCopy := bytes.Clone(raw)
	rawCopy[len(rawCopy)-1]++
	name := filepath.Join(dir, "site/app.js")
	if err := os.WriteFile(name, rawCopy, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, old, old); err != nil {
		t.Fatal(err)
	}
	collect()
	if data, err := os.ReadFile(name); err != nil || !bytes.Equal(data, raw) {
		t.Fatal("authored file not repaired", err)
	}
	encoded.Bytes()[0]++
	if err := os.WriteFile(filepath.Join(dir, "site", f.Hashed+".gz"), encoded.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if n, err := m.CollectWithOptions(t.Context(), dir, CollectOptions{Compress: true}); n != 0 || err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatal(n, err)
	}
}

func TestCollectReportsFirstFailureInManifestOrder(t *testing.T) {
	files := fstest.MapFS{"a": {}, "b": {}, "c": {}, "d": {}}
	m, err := NewManifest("", []Source{{App: "site", Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	files["b"].Data = []byte("changed")
	files["d"].Data = []byte("changed")
	dir := t.TempDir()
	if n, err := m.Collect(t.Context(), dir); n != 1 || err == nil || !strings.Contains(err.Error(), "site/b changed") {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(err) {
		t.Fatal("published incomplete manifest", err)
	}
}
