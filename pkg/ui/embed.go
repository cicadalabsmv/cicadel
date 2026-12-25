package ui

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/url"
	"regexp"
	"strings"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/static"
)

type frameSourcesKey struct{}

// WithFrameSources returns ctx allowing Embed to load the given origins. The
// application installs Settings.FrameSources into every request and
// Application.Context; tests that render embeds call it directly.
func WithFrameSources(ctx context.Context, origins []string) context.Context {
	return context.WithValue(ctx, frameSourcesKey{}, append([]string(nil), origins...))
}

// FrameSources returns the origins Embed may load in ctx.
func FrameSources(ctx context.Context) []string {
	origins, _ := ctx.Value(frameSourcesKey{}).([]string)
	return append([]string(nil), origins...)
}

// Origin returns the scheme://host[:port] origin of an absolute http(s) URL,
// lowercased. It rejects credentials, fragments-only and relative URLs.
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return "", failure("UI_EMBED", "embed source must be an absolute http(s) URL without credentials")
	}
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

// EmbedProps describes a third-party frame such as a video player.
type EmbedProps struct {
	// Src is the frame URL. Its origin must be listed in Settings.FrameSources,
	// which also adds it to the Content-Security-Policy frame-src.
	Src string
	// Title names the frame for assistive technology. Required.
	Title string
	// Class is the frame's class list.
	Class string
	// Allow lists permissions-policy features, such as "fullscreen" or
	// "encrypted-media". Each must be a lowercase feature name.
	Allow []string
	// AllowFullscreen adds the allowfullscreen attribute.
	AllowFullscreen bool
	// Sandbox, when non-nil, adds a sandbox attribute with these tokens
	// (allow-scripts, allow-same-origin, allow-popups, allow-forms,
	// allow-presentation). An empty non-nil slice is the strictest sandbox.
	Sandbox []string
	// Eager loads the frame immediately; frames are lazy by default.
	Eager bool
}

var feature = regexp.MustCompile(`^[a-z][a-z-]*$`)
var sandboxTokens = map[string]bool{"allow-scripts": true, "allow-same-origin": true, "allow-popups": true, "allow-forms": true, "allow-presentation": true, "allow-popups-to-escape-sandbox": true}

// Embed renders an allow-listed iframe. Rendering fails with a UI_EMBED
// diagnostic when Src's origin is not in the context's frame sources, so the
// page fails closed instead of emitting a frame the policy would block. The
// referrer policy is strict-origin-when-cross-origin.
func Embed(p EmbedProps) Content {
	return Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		src, err := URL(p.Src)
		if err != nil {
			return err
		}
		origin, err := Origin(src)
		if err != nil {
			return err
		}
		allowed := false
		origins, _ := ctx.Value(frameSourcesKey{}).([]string)
		for _, o := range origins {
			if strings.EqualFold(o, origin) {
				allowed = true
				break
			}
		}
		if !allowed {
			return failure("UI_EMBED", "embed origin "+origin+" is not in Settings.FrameSources")
		}
		if strings.TrimSpace(p.Title) == "" {
			return failure("UI_EMBED", "embed requires a title")
		}
		for _, f := range p.Allow {
			if !feature.MatchString(f) {
				return failure("UI_EMBED", "invalid permissions-policy feature "+f)
			}
		}
		for _, t := range p.Sandbox {
			if !sandboxTokens[t] {
				return failure("UI_EMBED", "unsupported sandbox token "+t)
			}
		}
		if _, err := io.WriteString(w, `<iframe src="`); err != nil {
			return err
		}
		if _, err := io.WriteString(w, html.EscapeString(src)); err != nil {
			return err
		}
		if _, err := io.WriteString(w, `" title="`); err != nil {
			return err
		}
		if _, err := io.WriteString(w, html.EscapeString(p.Title)); err != nil {
			return err
		}
		if _, err := io.WriteString(w, `"`); err != nil {
			return err
		}
		if p.Class != "" {
			if _, err := io.WriteString(w, ` class="`); err != nil {
				return err
			}
			if _, err := io.WriteString(w, html.EscapeString(p.Class)); err != nil {
				return err
			}
			if _, err := io.WriteString(w, `"`); err != nil {
				return err
			}
		}
		if len(p.Allow) > 0 {
			if _, err := io.WriteString(w, ` allow="`); err != nil {
				return err
			}
			for i, f := range p.Allow {
				if i > 0 {
					if _, err := io.WriteString(w, "; "); err != nil {
						return err
					}
				}
				if _, err := io.WriteString(w, f); err != nil {
					return err
				}
			}
			if _, err := io.WriteString(w, `"`); err != nil {
				return err
			}
		}
		if p.AllowFullscreen {
			if _, err := io.WriteString(w, ` allowfullscreen`); err != nil {
				return err
			}
		}
		if p.Sandbox != nil {
			if _, err := io.WriteString(w, ` sandbox="`); err != nil {
				return err
			}
			for i, t := range p.Sandbox {
				if i > 0 {
					if _, err := io.WriteString(w, " "); err != nil {
						return err
					}
				}
				if _, err := io.WriteString(w, t); err != nil {
					return err
				}
			}
			if _, err := io.WriteString(w, `"`); err != nil {
				return err
			}
		}
		if !p.Eager {
			if _, err := io.WriteString(w, ` loading="lazy"`); err != nil {
				return err
			}
		}
		_, err = io.WriteString(w, ` referrerpolicy="strict-origin-when-cross-origin"></iframe>`)
		return err
	}))
}

// ScriptProps describes an external script. Cicadel never emits inline
// script code: the default Content-Security-Policy blocks it. Give either Src
// or a static App and Path.
type ScriptProps struct {
	// Src is a script URL that passes ui.URL; the Content-Security-Policy
	// script-src decides whether the browser loads it.
	Src string
	// App and Path name a static file resolved with static.URL to its hashed URL.
	App, Path string
	// Module emits type="module" (deferred by the browser).
	Module bool
	// Defer and Async set the classic script loading attributes.
	Defer, Async bool
	// Integrity is a subresource-integrity hash such as "sha384-…".
	Integrity string
	// CrossOrigin is "anonymous" or "use-credentials"; empty omits it.
	CrossOrigin string
}

var integrity = regexp.MustCompile(`^(sha256|sha384|sha512)-[A-Za-z0-9+/]+={0,2}( (sha256|sha384|sha512)-[A-Za-z0-9+/]+={0,2})*$`)

// Script renders an external <script src> element.
func Script(p ScriptProps) Content {
	return Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		src := p.Src
		var err error
		switch {
		case src != "" && (p.App != "" || p.Path != ""):
			return failure("UI_SCRIPT", "script takes Src or App and Path, not both")
		case src != "":
			src, err = URL(src)
		case p.App != "" && p.Path != "":
			src, err = static.URL(ctx, p.App, p.Path)
		default:
			return failure("UI_SCRIPT", "script requires Src or App and Path")
		}
		if err != nil {
			return err
		}
		if (len(src) >= 7 && strings.EqualFold(src[:7], "mailto:")) || (len(src) >= 4 && strings.EqualFold(src[:4], "tel:")) {
			return failure("UI_SCRIPT", "script source must be an http(s) or relative URL")
		}
		if p.Integrity != "" && !integrity.MatchString(p.Integrity) {
			return failure("UI_SCRIPT", "invalid integrity value")
		}
		switch p.CrossOrigin {
		case "", "anonymous", "use-credentials":
		default:
			return failure("UI_SCRIPT", "crossorigin must be anonymous or use-credentials")
		}
		if _, err := io.WriteString(w, `<script src="`); err != nil {
			return err
		}
		if _, err := io.WriteString(w, html.EscapeString(src)); err != nil {
			return err
		}
		if _, err := io.WriteString(w, `"`); err != nil {
			return err
		}
		if p.Module {
			if _, err := io.WriteString(w, ` type="module"`); err != nil {
				return err
			}
		}
		if p.Defer {
			if _, err := io.WriteString(w, ` defer`); err != nil {
				return err
			}
		}
		if p.Async {
			if _, err := io.WriteString(w, ` async`); err != nil {
				return err
			}
		}
		if p.Integrity != "" {
			if _, err := io.WriteString(w, ` integrity="`); err != nil {
				return err
			}
			if _, err := io.WriteString(w, p.Integrity); err != nil {
				return err
			}
			if _, err := io.WriteString(w, `"`); err != nil {
				return err
			}
		}
		if p.CrossOrigin != "" {
			if _, err := io.WriteString(w, ` crossorigin="`); err != nil {
				return err
			}
			if _, err := io.WriteString(w, p.CrossOrigin); err != nil {
				return err
			}
			if _, err := io.WriteString(w, `"`); err != nil {
				return err
			}
		}
		_, err = io.WriteString(w, `></script>`)
		return err
	}))
}

var islandID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// JSONData renders v as a JSON data island: <script type="application/json"
// id="…">. Browsers never execute it, so the default Content-Security-Policy
// allows it. Page scripts read it with
// JSON.parse(document.getElementById(id).textContent). The JSON escapes <, >,
// &, U+2028 and U+2029, so values cannot close the element.
func JSONData(id string, v any) Content {
	return Fragment(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		if !islandID.MatchString(id) {
			return failure("UI_DATA", "data island id must start with a letter and contain letters, digits, - or _")
		}
		data, err := json.Marshal(v) // HTML-safe escaping is the encoding/json default
		if err != nil {
			return &Diagnostic{Code: "UI_DATA", Message: "data island " + id + ": " + err.Error(), Cause: err}
		}
		if _, err = io.WriteString(w, `<script type="application/json" id="`); err != nil {
			return err
		}
		if _, err = io.WriteString(w, id); err != nil {
			return err
		}
		if _, err = io.WriteString(w, `">`); err != nil {
			return err
		}
		if _, err = w.Write(data); err != nil {
			return err
		}
		_, err = io.WriteString(w, `</script>`)
		return err
	}))
}
