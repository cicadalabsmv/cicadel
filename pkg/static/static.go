// Package static serves a dedicated asset filesystem without directory listings.
package static

import (
	"io/fs"
	"net/http"
	"strings"
	"unicode"
)

// Handler serves regular files from a dedicated, immutable asset filesystem.
// Use an os.Root filesystem for mutable trees. A filesystem without ReadLinkFS
// must enforce confinement itself.
func Handler(source fs.FS) http.Handler {
	files := http.FileServerFS(source)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if !validAssetPath(name) {
			http.NotFound(w, r)
			return
		}
		// Check each parent as well as the leaf before FileServerFS follows it.
		if _, ok := source.(fs.ReadLinkFS); ok {
			for i, c := range name {
				if c == '/' {
					info, err := fs.Lstat(source, name[:i])
					if err != nil || !info.IsDir() {
						http.NotFound(w, r)
						return
					}
				}
			}
		}
		info, e := fs.Lstat(source, name)
		if e != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
}

func validAssetPath(name string) bool {
	return fs.ValidPath(name) && !strings.HasPrefix(name, ".") && !strings.Contains(name, "/.") &&
		!strings.ContainsAny(name, "\\:") && strings.IndexFunc(name, unicode.IsControl) < 0
}
