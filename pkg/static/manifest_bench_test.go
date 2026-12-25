package static_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/static"
)

// 100 files totaling 15 MiB, with varying identifiers to give gzip a mix
// of repeatable and unique content.
func benchmarkSources() []static.Source {
	files := fstest.MapFS{}
	const size = 15 << 20
	extensions := []string{"js", "css", "svg", "json", "wasm"}
	for i := range 100 {
		var buf bytes.Buffer
		n := (i+1)*size/100 - i*size/100
		for j := 0; buf.Len() < n; j++ {
			fmt.Fprintf(&buf, ".item-%d-%d { display: flex; gap: %dpx; color: #%06x; }\n", i, j, j%16, (i+j*7919)&0xffffff)
		}
		name := fmt.Sprintf("bundle/asset-%03d.%s", i, extensions[i%len(extensions)])
		files[name] = &fstest.MapFile{Data: buf.Bytes()[:n]}
	}
	return []static.Source{{App: "site", Files: files}}
}

func BenchmarkNewManifest(b *testing.B) {
	sources := benchmarkSources()
	b.SetBytes(15 << 20)
	for b.Loop() {
		if _, err := static.NewManifest("", sources); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkManifestHandler(b *testing.B) {
	dir := b.TempDir()
	data, err := fs.ReadFile(htmx.Static(), htmx.AssetName)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, htmx.AssetName), data, 0644); err != nil {
		b.Fatal(err)
	}
	for _, src := range []struct {
		name  string
		files fs.FS
	}{{"embed", htmx.Static()}, {"disk", os.DirFS(dir)}} {
		m, err := static.NewManifest("", []static.Source{{App: "htmx", Files: src.files}})
		if err != nil {
			b.Fatal(err)
		}
		f := m.Find("htmx/" + htmx.AssetName)[0]
		h := m.Handler()
		for _, tc := range []struct {
			name, path, encoding, tag string
			status                    int
		}{
			{"gzip200", f.Hashed, "gzip, deflate, br", "", 200},
			{"gzip304", f.Hashed, "br, gzip;q=0.8", `"` + f.Digest + `-gzip"`, 304},
			{"raw304", f.Name, "", `"` + f.Digest + `"`, 304},
		} {
			b.Run(src.name+"/"+tc.name, func(b *testing.B) {
				b.RunParallel(func(pb *testing.PB) {
					req := httptest.NewRequest(http.MethodGet, "/htmx/"+tc.path, nil)
					req.Header.Set("Accept-Encoding", tc.encoding)
					req.Header.Set("If-None-Match", tc.tag)
					w := &benchmarkResponse{header: make(http.Header)}
					for pb.Next() {
						clear(w.header)
						w.status = 0
						h.ServeHTTP(w, req)
						if w.status != tc.status {
							b.Errorf("status = %d", w.status)
							return
						}
					}
				})
			})
		}
	}
}

// Discard response bytes and avoid measuring the recorder's header copies.
type benchmarkResponse struct {
	header http.Header
	status int
}

func (w *benchmarkResponse) Header() http.Header         { return w.header }
func (w *benchmarkResponse) WriteHeader(status int)      { w.status = status }
func (w *benchmarkResponse) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkCollectWithOptions(b *testing.B) {
	m, err := static.NewManifest("", benchmarkSources())
	if err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"empty", "warm"} {
		b.Run(name, func(b *testing.B) {
			dir := filepath.Join(b.TempDir(), "public")
			collect := func() {
				if n, err := m.CollectWithOptions(b.Context(), dir, static.CollectOptions{Compress: true}); err != nil || n != 100 {
					b.Fatalf("collected %d: %v", n, err)
				}
			}
			if name == "warm" {
				collect()
			}
			for b.Loop() {
				collect()
				if name == "empty" {
					b.StopTimer()
					if err := os.RemoveAll(dir); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
			}
		})
	}
}
