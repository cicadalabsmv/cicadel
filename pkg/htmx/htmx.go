// Package htmx integrates the bundled htmx 4 runtime with component rendering.
package htmx

import (
	"context"
	"embed"
	"html"
	"io"
	"io/fs"
	"net/http"
	"strings"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

const Version = "4.0.0"

// AssetName is the filename of the bundled htmx runtime within Static().
const AssetName = "htmx-4.0.0.min.js"

// ScriptPath is the versioned URL to mount on the application router.
const ScriptPath = "/_cicadel/htmx/htmx-4.0.0.min.js"

//go:embed assets/*
var assets embed.FS

// Static returns the embedded filesystem containing the bundled htmx runtime
// for publication through App.Static (for example cicadel.App{Name: "htmx",
// Static: htmx.Static()}). Publishing through App.Static gives the runtime a
// content-hashed immutable URL, precompressed gzip serving, CDN StaticURL
// support, collectstatic output and findstatic visibility.
func Static() fs.FS {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	return sub
}

// ScriptURL returns the content-hashed static URL for the bundled htmx runtime
// when an app named "htmx" publishes htmx.Static() in the request's static
// manifest, falling back to the legacy ScriptPath otherwise.
func ScriptURL(ctx context.Context) string {
	if u, err := static.URL(ctx, "htmx", AssetName); err == nil {
		return u
	}
	return ScriptPath
}

// ScriptFrom renders a deferred <script> tag pointing at ScriptURL(ctx): the
// content-hashed static URL when published through App.Static, or ScriptPath
// when mounted via Handler().
func ScriptFrom(ctx context.Context) ui.Content {
	src := ScriptURL(ctx)
	return ui.Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		_, err := io.WriteString(w, `<script src="`+html.EscapeString(src)+`" defer></script>`)
		return err
	}))
}

// Handler serves the bundled runtime. Mount it at ScriptPath without stripping prefixes.
func Handler() http.Handler {
	files := static.Handler(assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ScriptPath {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		r2 := *r
		u := *r.URL
		u.Path = "/assets/htmx-4.0.0.min.js"
		r2.URL = &u
		files.ServeHTTP(w, &r2)
	})
}

var scriptContent = ui.Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
	_, err := io.WriteString(w, `<script src="`+ScriptPath+`" defer></script>`)
	return err
}))

// Script includes the local runtime once in a document layout. No CDN or inline JS is used.
func Script() ui.Content {
	return scriptContent
}

func IsRequest(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// IsPartial respects full-page navigation and history restoration in htmx 4.
// Headers select representation only; they are never authorization evidence.
func IsPartial(r *http.Request) bool {
	return IsRequest(r) && r.Header.Get("HX-Request-Type") == "partial" && r.Header.Get("HX-History-Restore-Request") != "true"
}

var htmxVaryHeaders = [...]string{"HX-Request", "HX-Request-Type", "HX-History-Restore-Request"}

func hasVaryToken(lines []string, target string) bool {
	for _, line := range lines {
		for line != "" {
			var part string
			if i := strings.IndexByte(line, ','); i >= 0 {
				part, line = line[:i], line[i+1:]
			} else {
				part, line = line, ""
			}
			part = strings.TrimSpace(part)
			if part == "*" || strings.EqualFold(part, target) {
				return true
			}
		}
	}
	return false
}

// HTML renders either the page or fragment, preserving status (including 422).
// Both representations must use the same authentication and authorization checks.
func HTML(w http.ResponseWriter, r *http.Request, status int, page, fragment ui.Content) error {
	existing := w.Header().Values("Vary")
	if len(existing) == 0 {
		w.Header()["Vary"] = []string{"HX-Request", "HX-Request-Type", "HX-History-Restore-Request"}
	} else {
		for _, name := range htmxVaryHeaders {
			if !hasVaryToken(existing, name) {
				w.Header().Add("Vary", name)
			}
		}
	}
	if IsPartial(r) {
		return (ui.Renderer{}).HTML(r.Context(), w, status, fragment)
	}
	return (ui.Renderer{}).HTML(r.Context(), w, status, page)
}
