package staticsite

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// AuditOptions configures Layer 3 post-render HTML and link auditing.
type AuditOptions struct {
	// BaseURL is the configured site origin and optional subpath.
	BaseURL string
	// BasePath overrides the subpath extracted from BaseURL when non-empty.
	BasePath string
	// AllowExternalForms permits POST forms whose action points to an external
	// http(s) host. DefaultAuditOptions sets this to true.
	AllowExternalForms bool
	// SkipLinkCheck disables internal href/src link resolution.
	SkipLinkCheck bool
	// CheckFragments verifies that internal #fragment links match an id or
	// anchor name in the target HTML file.
	CheckFragments bool
	// ExcludedPaths lists concrete paths of dynamic/dev-only routes so links
	// targeting them are reported with html_dev_route_link.
	ExcludedPaths []string
	// ExcludedPrefixes lists path prefixes of dynamic/dev-only routes (such as
	// "/admin/") so links targeting them are reported with html_dev_route_link.
	ExcludedPrefixes []string
	// RedirectFroms lists static redirect source paths considered valid targets.
	RedirectFroms []string
}

// DefaultAuditOptions returns AuditOptions with recommended defaults.
func DefaultAuditOptions() AuditOptions {
	return AuditOptions{
		AllowExternalForms: true,
	}
}

var csrfInputNames = map[string]bool{
	"csrf_token":          true,
	"_csrf":               true,
	"csrfmiddlewaretoken": true,
	"authenticity_token":  true,
}

var htmxMutatingAttrs = map[string]bool{
	"hx-post":   true,
	"hx-put":    true,
	"hx-patch":  true,
	"hx-delete": true,
}

// AuditDir runs Layer 3 static-compatibility and broken-link checks across all
// HTML files in dir.
func AuditDir(dir string, opts AuditOptions) ([]Diagnostic, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("staticsite: audit %q: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("staticsite: audit %q: not a directory", dir)
	}

	bp := opts.BasePath
	if bp == "" {
		bp = BasePath(opts.BaseURL)
	}
	bh := baseHost(opts.BaseURL)

	existing := make(map[string]bool)
	var htmlFiles []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return relErr
		}
		slashRel := filepath.ToSlash(rel)
		existing[slashRel] = true
		if strings.EqualFold(path.Ext(slashRel), ".html") {
			htmlFiles = append(htmlFiles, slashRel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("staticsite: walk %q: %w", dir, err)
	}
	slices.Sort(htmlFiles)

	parsed := make(map[string]*html.Node, len(htmlFiles))
	idsByFile := make(map[string]map[string]bool, len(htmlFiles))
	for _, rel := range htmlFiles {
		f, openErr := os.Open(filepath.Join(dir, filepath.FromSlash(rel)))
		if openErr != nil {
			return nil, fmt.Errorf("staticsite: open %q: %w", rel, openErr)
		}
		doc, parseErr := html.Parse(f)
		_ = f.Close()
		if parseErr != nil {
			return nil, fmt.Errorf("staticsite: parse HTML %q: %w", rel, parseErr)
		}
		parsed[rel] = doc
		if opts.CheckFragments {
			ids := make(map[string]bool)
			collectElementIDs(doc, ids)
			idsByFile[rel] = ids
		}
	}

	redirects := make([]Redirect, 0, len(opts.RedirectFroms))
	for _, from := range opts.RedirectFroms {
		redirects = append(redirects, Redirect{From: from, To: "/"})
	}
	if raw, readErr := os.ReadFile(filepath.Join(dir, "_redirects")); readErr == nil {
		redirects = append(redirects, ParseRedirects(string(raw))...)
	}

	var diags []Diagnostic
	for _, rel := range htmlFiles {
		doc := parsed[rel]
		auditNode(doc, rel, false, bp, bh, opts, existing, idsByFile, redirects, &diags)
	}
	sortDiagnostics(diags)
	return diags, nil
}

func collectElementIDs(n *html.Node, ids map[string]bool) {
	if n.Type == html.ElementNode {
		for _, attr := range n.Attr {
			if attr.Key == "id" && attr.Val != "" {
				ids[attr.Val] = true
			}
			if n.Data == "a" && attr.Key == "name" && attr.Val != "" {
				ids[attr.Val] = true
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		collectElementIDs(c, ids)
	}
}

func auditNode(
	n *html.Node,
	relFile string,
	allowStatic bool,
	basePath string,
	baseHost string,
	opts AuditOptions,
	existing map[string]bool,
	idsByFile map[string]map[string]bool,
	redirects []Redirect,
	diags *[]Diagnostic,
) {
	if n.Type == html.ElementNode {
		if hasAttr(n, "data-static-allow") {
			allowStatic = true
		}

		// 1. Mutating HTML forms.
		if n.Data == "form" && !allowStatic {
			method := strings.ToLower(strings.TrimSpace(getAttr(n, "method")))
			if method == "post" || method == "put" || method == "patch" || method == "delete" {
				action := strings.TrimSpace(getAttr(n, "action"))
				if !(opts.AllowExternalForms && isExternalURL(action, baseHost)) {
					*diags = append(*diags, Diagnostic{
						Layer:    LayerHTML,
						Severity: SeverityError,
						Code:     CodeHTMLPostForm,
						File:     relFile,
						Reason:   fmt.Sprintf("internal <form method=%q action=%q> requires a dynamic server endpoint", method, action),
						FixHint:  "Point action to an external https:// endpoint, add data-static-allow if handled client-side, or exclude this route with urls.NoStatic.",
					})
				}
			}
		}

		// 2. Hidden CSRF token inputs.
		if n.Data == "input" && !allowStatic {
			typ := strings.ToLower(strings.TrimSpace(getAttr(n, "type")))
			name := strings.ToLower(strings.TrimSpace(getAttr(n, "name")))
			if typ == "hidden" && csrfInputNames[name] {
				*diags = append(*diags, Diagnostic{
					Layer:    LayerHTML,
					Severity: SeverityError,
					Code:     CodeHTMLCSRFToken,
					File:     relFile,
					Reason:   fmt.Sprintf("rendered page contains hidden CSRF token input %q", name),
					FixHint:  "Remove session-bound CSRF tokens from statically exported pages or mark the route urls.NoStatic.",
				})
			}
		}

		// 3. HTMX attributes.
		if !allowStatic {
			for _, attr := range n.Attr {
				key := strings.ToLower(attr.Key)
				if htmxMutatingAttrs[key] {
					*diags = append(*diags, Diagnostic{
						Layer:    LayerHTML,
						Severity: SeverityError,
						Code:     CodeHTMLHTMXMutation,
						File:     relFile,
						Reason:   fmt.Sprintf("element <%s> uses mutating HTMX attribute %s=%q", n.Data, key, attr.Val),
						FixHint:  "Remove mutating HTMX attributes from statically exported pages, add data-static-allow, or exclude the route with urls.NoStatic.",
					})
				} else if key == "hx-get" {
					val := strings.TrimSpace(attr.Val)
					if val != "" && !isExternalURL(val, "") {
						if strings.Contains(val, "?") {
							*diags = append(*diags, Diagnostic{
								Layer:    LayerHTML,
								Severity: SeverityError,
								Code:     CodeHTMLHTMXDynamic,
								File:     relFile,
								Reason:   fmt.Sprintf("element <%s> uses dynamic query string in hx-get=%q", n.Data, val),
								FixHint:  "Point hx-get to a static exported path without query parameters, add data-static-allow, or exclude the route.",
							})
						} else {
							targetPath, _, ok := resolveInternalTarget(relFile, val, basePath)
							if !ok || !targetExists(targetPath, existing, redirects) {
								*diags = append(*diags, Diagnostic{
									Layer:    LayerHTML,
									Severity: SeverityError,
									Code:     CodeHTMLHTMXDynamic,
									File:     relFile,
									Reason:   fmt.Sprintf("element <%s> uses hx-get=%q pointing to an unexported route", n.Data, val),
									FixHint:  "Export the hx-get target route statically, add data-static-allow, or exclude the page.",
								})
							}
						}
					}
				}
			}
		}

		// 4. Internal link & asset resolution.
		if !opts.SkipLinkCheck {
			var attrName string
			switch n.Data {
			case "a", "link", "area":
				attrName = "href"
			case "img", "script", "iframe", "source", "audio", "video", "embed":
				attrName = "src"
			}
			if attrName != "" {
				raw := strings.TrimSpace(getAttr(n, attrName))
				if raw != "" {
					checkInternalRef(relFile, n.Data, attrName, raw, basePath, opts, existing, idsByFile, redirects, diags)
				}
			}
		}
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		auditNode(c, relFile, allowStatic, basePath, baseHost, opts, existing, idsByFile, redirects, diags)
	}
}

func checkInternalRef(
	relFile, tag, attrName, raw, basePath string,
	opts AuditOptions,
	existing map[string]bool,
	idsByFile map[string]map[string]bool,
	redirects []Redirect,
	diags *[]Diagnostic,
) {
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "tel:") ||
		strings.HasPrefix(lower, "javascript:") ||
		strings.HasPrefix(lower, "data:") ||
		strings.HasPrefix(lower, "blob:") {
		return
	}

	// Same-page fragment link.
	if strings.HasPrefix(raw, "#") {
		if !opts.CheckFragments {
			return
		}
		frag := strings.TrimPrefix(raw, "#")
		if frag == "" {
			return
		}
		if !fragmentExists(idsByFile[relFile], frag) {
			*diags = append(*diags, Diagnostic{
				Layer:    LayerHTML,
				Severity: SeverityError,
				Code:     CodeHTMLBrokenFragment,
				File:     relFile,
				Reason:   fmt.Sprintf("<%s %s=%q> references missing fragment #%s", tag, attrName, raw, frag),
				FixHint:  "Ensure the target element defines a matching id attribute.",
			})
		}
		return
	}

	sitePath, frag, ok := resolveInternalTarget(relFile, raw, basePath)
	if !ok {
		*diags = append(*diags, Diagnostic{
			Layer:    LayerHTML,
			Severity: SeverityError,
			Code:     CodeHTMLBrokenLink,
			File:     relFile,
			Reason:   fmt.Sprintf("<%s %s=%q> resolves outside the exported site", tag, attrName, raw),
			FixHint:  "Fix the relative link path so it resolves to an exported page or asset.",
		})
		return
	}

	resolvedFile, found := findExportedFile(sitePath, existing)
	if !found {
		if matchesRedirectFrom(sitePath, redirects) {
			return
		}
		if isExcludedDevTarget(sitePath, opts.ExcludedPaths, opts.ExcludedPrefixes) {
			*diags = append(*diags, Diagnostic{
				Layer:    LayerHTML,
				Severity: SeverityError,
				Code:     CodeHTMLDevRouteLink,
				File:     relFile,
				Reason:   fmt.Sprintf("<%s %s=%q> links to excluded dynamic/dev-only route %q", tag, attrName, raw, sitePath),
				FixHint:  "Remove or hide links to dynamic/dev-only routes when exporting statically.",
			})
			return
		}
		*diags = append(*diags, Diagnostic{
			Layer:    LayerHTML,
			Severity: SeverityError,
			Code:     CodeHTMLBrokenLink,
			File:     relFile,
			Reason:   fmt.Sprintf("<%s %s=%q> points to missing internal target %q", tag, attrName, raw, sitePath),
			FixHint:  "Export the target route/asset, add a redirect rule, or fix the broken link.",
		})
		return
	}

	if opts.CheckFragments && frag != "" && strings.EqualFold(path.Ext(resolvedFile), ".html") {
		if !fragmentExists(idsByFile[resolvedFile], frag) {
			*diags = append(*diags, Diagnostic{
				Layer:    LayerHTML,
				Severity: SeverityError,
				Code:     CodeHTMLBrokenFragment,
				File:     relFile,
				Reason:   fmt.Sprintf("<%s %s=%q> references missing fragment #%s in %s", tag, attrName, raw, frag, resolvedFile),
				FixHint:  "Ensure the target page contains an element with the matching id attribute.",
			})
		}
	}
}

func resolveInternalTarget(relFile, raw, basePath string) (sitePath string, fragment string, ok bool) {
	beforeFrag, frag, _ := strings.Cut(raw, "#")
	beforeQuery, _, _ := strings.Cut(beforeFrag, "?")
	p := beforeQuery
	if unescaped, err := url.PathUnescape(p); err == nil {
		p = unescaped
	}
	if strings.HasPrefix(p, "/") {
		if basePath != "" {
			if p == basePath {
				p = "/"
			} else if strings.HasPrefix(p, basePath+"/") {
				p = strings.TrimPrefix(p, basePath)
			}
		}
		cleaned := path.Clean(p)
		if strings.HasSuffix(p, "/") && cleaned != "/" {
			cleaned += "/"
		}
		return cleaned, frag, true
	}

	// Relative path against current file's directory.
	baseDir := path.Dir("/" + relFile)
	joined := path.Join(baseDir, p)
	if !strings.HasPrefix(joined, "/") {
		return "", frag, false
	}
	if strings.HasSuffix(p, "/") && joined != "/" {
		joined += "/"
	}
	return joined, frag, true
}

func findExportedFile(sitePath string, existing map[string]bool) (string, bool) {
	if sitePath == "/" || sitePath == "" {
		if existing["index.html"] {
			return "index.html", true
		}
		return "", false
	}
	trimmed := strings.TrimPrefix(sitePath, "/")
	if !strings.HasSuffix(trimmed, "/") && existing[trimmed] {
		return trimmed, true
	}
	idx := strings.TrimSuffix(trimmed, "/") + "/index.html"
	if existing[idx] {
		return idx, true
	}
	return "", false
}

func targetExists(sitePath string, existing map[string]bool, redirects []Redirect) bool {
	if _, ok := findExportedFile(sitePath, existing); ok {
		return true
	}
	return matchesRedirectFrom(sitePath, redirects)
}

func matchesRedirectFrom(sitePath string, redirects []Redirect) bool {
	_, _, ok := matchRedirect(redirects, sitePath)
	return ok
}

func isExcludedDevTarget(sitePath string, excludedPaths, excludedPrefixes []string) bool {
	for _, ep := range excludedPaths {
		if ep == sitePath || strings.TrimSuffix(ep, "/") == strings.TrimSuffix(sitePath, "/") {
			return true
		}
	}
	return hasExcludedPrefix(sitePath, excludedPrefixes)
}

func fragmentExists(ids map[string]bool, frag string) bool {
	if ids[frag] {
		return true
	}
	if unescaped, err := url.PathUnescape(frag); err == nil && ids[unescaped] {
		return true
	}
	return false
}

func isExternalURL(raw, ownHost string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if u.Host == "" {
		return false
	}
	if ownHost != "" && strings.EqualFold(u.Host, ownHost) {
		return false
	}
	return true
}

func hasAttr(n *html.Node, name string) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return true
		}
	}
	return false
}

func getAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val
		}
	}
	return ""
}
