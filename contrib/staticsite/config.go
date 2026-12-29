// Package staticsite freezes a Cicadel application into a deterministic
// static site with 3-layer static-compatibility diagnostics, read-only database
// enforcement, asset collection, redirects, and local preview serving.
package staticsite

import (
	"context"
	"errors"
	"net/url"
	"path"
	"runtime"
	"strings"

	"gorm.io/gorm"
)

// ParamProvider enumerates concrete parameter maps for a parameterized route.
type ParamProvider func(ctx context.Context) ([]map[string]string, error)

// ParamsFromDB returns a ParamProvider backed by a typed GORM query.
// Provide a deterministic ORDER BY inside query when ordering matters.
func ParamsFromDB[T any](db *gorm.DB, query func(*gorm.DB) *gorm.DB, extract func(T) map[string]string) ParamProvider {
	return func(ctx context.Context) ([]map[string]string, error) {
		if db == nil {
			return nil, errors.New("staticsite: ParamsFromDB requires a non-nil *gorm.DB")
		}
		if extract == nil {
			return nil, errors.New("staticsite: ParamsFromDB requires an extract function")
		}
		q := db.WithContext(ctx)
		if query != nil {
			q = query(q)
		}
		var rows []T
		if err := q.Find(&rows).Error; err != nil {
			return nil, err
		}
		out := make([]map[string]string, 0, len(rows))
		for _, row := range rows {
			if params := extract(row); params != nil {
				out = append(out, params)
			}
		}
		return out, nil
	}
}

// StaticParams returns a ParamProvider yielding a fixed list of parameter maps.
func StaticParams(combos ...map[string]string) ParamProvider {
	cloned := make([]map[string]string, len(combos))
	for i, c := range combos {
		cp := make(map[string]string, len(c))
		for k, v := range c {
			cp[k] = v
		}
		cloned[i] = cp
	}
	return func(context.Context) ([]map[string]string, error) {
		out := make([]map[string]string, len(cloned))
		for i, c := range cloned {
			cp := make(map[string]string, len(c))
			for k, v := range c {
				cp[k] = v
			}
			out[i] = cp
		}
		return out, nil
	}
}

// Redirect describes a static HTTP redirect rule.
type Redirect struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Status int    `json:"status,omitempty"`
}

// AssetDir copies a host directory verbatim into OutputDir/Prefix.
type AssetDir struct {
	Dir    string `json:"dir"`
	Prefix string `json:"prefix,omitempty"`
}

// ErrorPage renders SourcePath (expecting Status) and writes it to OutputPath.
type ErrorPage struct {
	Status     int    `json:"status"`
	SourcePath string `json:"source_path"`
	OutputPath string `json:"output_path"`
}

// Config configures a static site export.
type Config struct {
	// OutputDir is the destination directory for built artifacts (default "public").
	OutputDir string
	// BaseURL is the public site origin and optional subpath, e.g.
	// "https://cicadel.dev/" or "https://user.github.io/repo/".
	BaseURL string
	// DB is an optional database handle guarded with database.ReadOnlyGuard
	// during rendering so accidental writes fail closed.
	DB *gorm.DB
	// Params maps a route name or route pattern to a ParamProvider.
	Params map[string]ParamProvider
	// ExtraPaths lists concrete paths to render directly (for example wildcard
	// source files or auxiliary endpoints).
	ExtraPaths []string
	// ExcludeRoutes skips routes by registered name.
	ExcludeRoutes []string
	// ExcludePrefixes skips routes whose path starts with any prefix.
	ExcludePrefixes []string
	// ExcludeApps skips all routes belonging to the listed app names.
	ExcludeApps []string
	// RequireLoginNotRequired causes Layer 1 to reject any non-excluded route
	// not marked with urls.LoginNotRequired.
	RequireLoginNotRequired bool
	// FailOnMutatingRoutes promotes non-excluded POST/PUT/PATCH/DELETE routes
	// from warnings to build-failing errors in Layer 1.
	FailOnMutatingRoutes bool
	// ErrorPages renders custom error documents such as 404.html.
	ErrorPages []ErrorPage
	// Redirects emits static host redirect rules and/or HTML meta refreshes.
	Redirects []Redirect
	// WriteRedirectsFile emits a Cloudflare Pages / Netlify _redirects file.
	WriteRedirectsFile bool
	// WriteHTMLRedirects emits <meta http-equiv="refresh"> HTML redirect pages
	// for hosts such as GitHub Pages that do not read _redirects.
	WriteHTMLRedirects bool
	// NoJekyll writes an empty .nojekyll file to OutputDir.
	NoJekyll bool
	// CNAME writes a CNAME file to OutputDir when non-empty.
	CNAME string
	// AssetDirs lists static directories to copy verbatim into OutputDir.
	AssetDirs []AssetDir
	// CollectAppStatic copies app.Static() assets via CollectWithOptions into
	// OutputDir when app.Static() is local and non-empty. DefaultConfig sets
	// this to true.
	CollectAppStatic bool
	// Concurrency bounds parallel route rendering (default runtime.NumCPU()).
	Concurrency int
	// AllowNoStore suppresses Layer 2 diagnostics for Cache-Control: no-store.
	AllowNoStore bool
	// AllowExternalForms permits <form method="post" action="https://...">
	// targeting an external host in Layer 3 HTML audits. DefaultConfig sets
	// this to true.
	AllowExternalForms bool
	// SkipHTMLAudit disables Layer 3 HTML and link auditing.
	SkipHTMLAudit bool
	// SkipLinkCheck disables internal href/src resolution in Layer 3.
	SkipLinkCheck bool
	// CheckFragments verifies that #fragment targets exist as IDs in target HTML.
	CheckFragments bool
}

// DefaultConfig returns a Config with recommended defaults enabled
// (OutputDir "public", CollectAppStatic true, AllowExternalForms true,
// Concurrency runtime.NumCPU()).
func DefaultConfig() Config {
	return Config{
		OutputDir:          "public",
		CollectAppStatic:   true,
		AllowExternalForms: true,
		Concurrency:        runtime.NumCPU(),
	}
}

// BasePath returns the normalized subpath prefix extracted from BaseURL
// (for example "/repo" for "https://user.github.io/repo/", or "" for root).
func (c Config) BasePath() string {
	return BasePath(c.BaseURL)
}

// BasePath extracts the normalized non-root path prefix from baseURL.
// It returns "" for empty URLs or root URLs such as "https://cicadel.dev/".
func BasePath(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(u.Path)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if cleaned == "/" || cleaned == "." {
		return ""
	}
	return cleaned
}

func baseHost(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func baseIsHTTPS(baseURL string) bool {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https")
}
