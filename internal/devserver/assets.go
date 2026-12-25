package devserver

import (
	"bytes"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/static"
)

func projectEnv(root, key string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	b, _ := os.ReadFile(filepath.Join(root, ".env"))
	values, _ := settings.ParseDotenv(b)
	return values[key]
}

type stylesheet struct {
	name string
	data []byte
}

type assets struct {
	root  string
	files map[string]string
	style stylesheet
}

// Resolve from the watcher's allowlist, never from a user-supplied filesystem
// path. Cicadel publishes project/static/ and apps/<app>/static/ by namespace.
func newAssets(root string, cache map[string]fileCacheEntry, style stylesheet) assets {
	a := assets{root, make(map[string]string), style}
	base, local, err := static.ParseURL(projectEnv(root, "CICADEL_STATIC_URL"))
	if err != nil || !local {
		return a
	}
	for name := range cache {
		dir, asset, ok := strings.Cut("/"+name, "/static/")
		if !ok || strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".templ") || strings.HasSuffix(name, ".tsx") {
			continue
		}
		if dir == "" {
			a.files[base+asset] = name
			continue
		}
		a.files[base+path.Base(dir)+"/"+asset] = name
	}
	if style.name != "" && !strings.Contains(style.name, "/static/") {
		a.files[base+"project/"+path.Base(style.name)] = style.name
	}
	return a
}

var fingerprintSuffix = regexp.MustCompile(`\.[0-9a-fA-F]{6,64}(\.[^./]+)?$`)

func (a assets) serve(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != "GET" && r.Method != "HEAD" {
		return false
	}
	name := a.files[r.URL.Path]
	if name == "" {
		name = a.files[fingerprintSuffix.ReplaceAllString(r.URL.Path, "$1")]
	}
	if name == "" {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", settings.DefaultContentSecurityPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if name == a.style.name {
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(a.style.data))
		return true
	}
	// Confine symlink resolution during a concurrent save to the public tree.
	dir, file, _ := strings.Cut("/"+name, "/static/")
	f, err := os.OpenInRoot(filepath.Join(a.root, dir, "static"), filepath.FromSlash(file))
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer f.Close()
	http.ServeContent(w, r, name, time.Time{}, f)
	return true
}
