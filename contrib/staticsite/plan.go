package staticsite

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// Site coordinates route planning, static rendering, auditing, and serving
// for a Cicadel application.
type Site struct {
	app *cicadel.Application
	cfg Config
}

// New creates a Site exporter for app with cfg.
// If app is nil when constructing the Site before cicadel.New (for example
// when registering Site.App()), call SetApp before Build or Check.
func New(app *cicadel.Application, cfg Config) *Site {
	if strings.TrimSpace(cfg.OutputDir) == "" {
		cfg.OutputDir = "public"
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = runtime.NumCPU()
		if cfg.Concurrency <= 0 {
			cfg.Concurrency = 1
		}
	}
	return &Site{app: app, cfg: cfg}
}

// SetApp attaches the constructed *cicadel.Application to s.
func (s *Site) SetApp(app *cicadel.Application) {
	s.app = app
}

// Config returns a copy of the site's configuration.
func (s *Site) Config() Config {
	return s.cfg
}

// Plan runs Layer 1 static-compatibility checks on the application's router
// and deterministically expands all static and parameterized route combinations.
func (s *Site) Plan(ctx context.Context) (*BuildPlan, []Diagnostic, error) {
	if s == nil || s.app == nil || s.app.Router == nil {
		return nil, nil, errors.New("staticsite: application with router is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	routeApp := make(map[string]string)
	for _, a := range s.app.InstalledApps() {
		for _, r := range a.Routes {
			routeApp[r.Name] = a.Name
		}
	}

	excludeRouteSet := make(map[string]bool, len(s.cfg.ExcludeRoutes))
	for _, name := range s.cfg.ExcludeRoutes {
		excludeRouteSet[name] = true
	}
	excludeAppSet := make(map[string]bool, len(s.cfg.ExcludeApps))
	for _, appName := range s.cfg.ExcludeApps {
		excludeAppSet[appName] = true
	}

	errorPageSources := make(map[string]bool, len(s.cfg.ErrorPages))
	for _, ep := range s.cfg.ErrorPages {
		if ep.SourcePath != "" {
			errorPageSources[ep.SourcePath] = true
		}
	}

	plan := &BuildPlan{
		ExcludedPrefixes: slices.Clone(s.cfg.ExcludePrefixes),
	}
	var diags []Diagnostic

	addExcluded := func(r urls.RouteInfo) {
		plan.ExcludedRoutes = append(plan.ExcludedRoutes, r.Name)
		if len(urls.ParseParams(r.Path)) == 0 {
			plan.ExcludedPaths = append(plan.ExcludedPaths, r.Path)
		} else {
			prefix := staticPrefixForPattern(r.Path)
			if prefix != "" && prefix != "/" {
				plan.ExcludedPrefixes = append(plan.ExcludedPrefixes, prefix)
			}
		}
	}

	seenURL := make(map[string]bool)
	seenOutput := make(map[string]string)

	addPlanned := func(pr PlannedRoute) {
		if seenURL[pr.URLPath] {
			return
		}
		if prev, exists := seenOutput[pr.OutputPath]; exists && prev != pr.URLPath {
			diags = append(diags, Diagnostic{
				Layer:    LayerRoute,
				Severity: SeverityError,
				Code:     CodeRouteUnsafePath,
				Route:    pr.RouteName,
				File:     pr.OutputPath,
				Reason:   fmt.Sprintf("output path collision between %q and %q", prev, pr.URLPath),
				FixHint:  "Ensure every exported route maps to a unique output file path.",
			})
			return
		}
		seenURL[pr.URLPath] = true
		seenOutput[pr.OutputPath] = pr.URLPath
		plan.Routes = append(plan.Routes, pr)
	}

	for _, r := range s.app.Router.Routes() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		// Determine owning app.
		owner := routeApp[r.Name]
		if owner == "" {
			if ns, _, ok := strings.Cut(r.Name, ":"); ok {
				owner = ns
			}
		}

		if r.NoStatic || excludeRouteSet[r.Name] || (owner != "" && excludeAppSet[owner]) || hasExcludedPrefix(r.Path, s.cfg.ExcludePrefixes) {
			addExcluded(r)
			continue
		}

		// Skip routes that are rendered explicitly as ErrorPages (e.g. /404.html).
		if r.Method == http.MethodGet && errorPageSources[r.Path] {
			continue
		}

		// Layer 1: mutating HTTP methods.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			sev := SeverityWarning
			if s.cfg.FailOnMutatingRoutes {
				sev = SeverityError
			}
			diags = append(diags, Diagnostic{
				Layer:    LayerRoute,
				Severity: sev,
				Code:     CodeRouteMutatingMethod,
				Route:    fmt.Sprintf("%s (%s %s)", r.Name, r.Method, r.Path),
				Reason:   fmt.Sprintf("mutating %s route cannot be served by a static site", r.Method),
				FixHint:  "Mark this route with urls.NoStatic(...) or exclude it via ExcludeRoutes, ExcludePrefixes, or ExcludeApps.",
			})
			addExcluded(r)
			continue
		}
		if r.Method == http.MethodHead {
			// GET routes already serve HEAD; standalone HEAD routes emit no body.
			continue
		}

		// Layer 1: auth-gated routes.
		if s.cfg.RequireLoginNotRequired && !r.LoginNotRequired {
			diags = append(diags, Diagnostic{
				Layer:    LayerRoute,
				Severity: SeverityError,
				Code:     CodeRouteAuthRequired,
				Route:    r.Name,
				Reason:   fmt.Sprintf("route %q (%s) is not marked urls.LoginNotRequired", r.Name, r.Path),
				FixHint:  "Wrap the route with urls.LoginNotRequired(...) for public static export, or exclude it with urls.NoStatic(...).",
			})
			addExcluded(r)
			continue
		}

		params := urls.ParseParams(r.Path)
		if len(params) == 0 {
			outPath, err := OutputPathForRoute(r.Path)
			if err != nil {
				diags = append(diags, Diagnostic{
					Layer:    LayerRoute,
					Severity: SeverityError,
					Code:     CodeRouteUnsafePath,
					Route:    r.Name,
					Reason:   err.Error(),
					FixHint:  "Use a clean absolute URL path without traversal segments or query/fragment characters.",
				})
				continue
			}
			addPlanned(PlannedRoute{
				RouteName:  r.Name,
				Pattern:    r.Path,
				URLPath:    r.Path,
				OutputPath: outPath,
			})
			continue
		}

		// Parameterized route: require a ParamProvider (fail closed).
		provider := s.cfg.Params[r.Name]
		if provider == nil {
			provider = s.cfg.Params[r.Path]
		}
		if provider == nil {
			diags = append(diags, Diagnostic{
				Layer:    LayerRoute,
				Severity: SeverityError,
				Code:     CodeRouteMissingParams,
				Route:    r.Name,
				Reason:   fmt.Sprintf("parameterized route %q (%s) has no ParamProvider", r.Name, r.Path),
				FixHint:  fmt.Sprintf("Add a ParamProvider for %q in Config.Params, or mark the route urls.NoStatic(...).", r.Name),
			})
			continue
		}

		combos, err := provider(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("staticsite: param provider for route %q: %w", r.Name, err)
		}
		for _, combo := range combos {
			urlPath, revErr := s.app.Router.Reverse(r.Name, combo)
			if revErr != nil {
				diags = append(diags, Diagnostic{
					Layer:    LayerRoute,
					Severity: SeverityError,
					Code:     CodeRouteReverseError,
					Route:    r.Name,
					Reason:   fmt.Sprintf("reverse route %q with params %v: %v", r.Name, combo, revErr),
					FixHint:  "Return parameter maps matching every parameter name and converter on the route.",
				})
				continue
			}
			outPath, pathErr := OutputPathForRoute(urlPath)
			if pathErr != nil {
				diags = append(diags, Diagnostic{
					Layer:    LayerRoute,
					Severity: SeverityError,
					Code:     CodeRouteUnsafePath,
					Route:    r.Name,
					Reason:   fmt.Sprintf("unsafe output path for %q: %v", urlPath, pathErr),
					FixHint:  "Sanitize parameter values so generated URL paths stay within OutputDir.",
				})
				continue
			}
			clonedParams := make(map[string]string, len(combo))
			for k, v := range combo {
				clonedParams[k] = v
			}
			addPlanned(PlannedRoute{
				RouteName:  r.Name,
				Pattern:    r.Path,
				URLPath:    urlPath,
				OutputPath: outPath,
				Params:     clonedParams,
			})
		}
	}

	// Extra explicit concrete paths.
	for _, extra := range s.cfg.ExtraPaths {
		if strings.Contains(extra, "?") {
			diags = append(diags, Diagnostic{
				Layer:    LayerRuntime,
				Severity: SeverityError,
				Code:     CodeRuntimeQueryInspect,
				Route:    extra,
				Reason:   fmt.Sprintf("extra path %q contains a query string, which cannot be represented as a static file", extra),
				FixHint:  "Convert query-driven pages into clean path segments.",
			})
			continue
		}
		outPath, err := OutputPathForRoute(extra)
		if err != nil {
			diags = append(diags, Diagnostic{
				Layer:    LayerRoute,
				Severity: SeverityError,
				Code:     CodeRouteUnsafePath,
				Route:    extra,
				Reason:   err.Error(),
				FixHint:  "Provide clean absolute URL paths in ExtraPaths.",
			})
			continue
		}
		addPlanned(PlannedRoute{
			RouteName:  "extra:" + extra,
			Pattern:    extra,
			URLPath:    extra,
			OutputPath: outPath,
		})
	}

	// Deterministic ordering for reproducible builds.
	slices.SortFunc(plan.Routes, func(a, b PlannedRoute) int {
		if c := strings.Compare(a.OutputPath, b.OutputPath); c != 0 {
			return c
		}
		if c := strings.Compare(a.URLPath, b.URLPath); c != 0 {
			return c
		}
		return strings.Compare(a.RouteName, b.RouteName)
	})
	slices.Sort(plan.ExcludedRoutes)
	plan.ExcludedRoutes = slices.Compact(plan.ExcludedRoutes)
	slices.Sort(plan.ExcludedPaths)
	plan.ExcludedPaths = slices.Compact(plan.ExcludedPaths)
	slices.Sort(plan.ExcludedPrefixes)
	plan.ExcludedPrefixes = slices.Compact(plan.ExcludedPrefixes)
	sortDiagnostics(diags)

	return plan, diags, nil
}

// OutputPathForRoute maps an absolute URL path to a safe relative slash-separated
// file path inside OutputDir.
//
// Examples:
//   - "/" -> "index.html"
//   - "/en/dev/getting-started/" -> "en/dev/getting-started/index.html"
//   - "/404.html" -> "404.html"
//   - "/index.json" -> "index.json"
//   - "/en/dev/intro/tutorial/index.md" -> "en/dev/intro/tutorial/index.md"
//   - "/about" -> "about/index.html"
func OutputPathForRoute(urlPath string) (string, error) {
	if urlPath == "" || !strings.HasPrefix(urlPath, "/") {
		return "", fmt.Errorf("route path %q must be absolute", urlPath)
	}
	if strings.ContainsAny(urlPath, "\x00\\?#") {
		return "", fmt.Errorf("route path %q contains disallowed characters", urlPath)
	}
	for seg := range strings.SplitSeq(urlPath, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("route path %q contains path traversal segment %q", urlPath, seg)
		}
	}
	if urlPath == "/" {
		return "index.html", nil
	}
	trimmed := strings.TrimPrefix(urlPath, "/")
	var rel string
	if strings.HasSuffix(urlPath, "/") {
		rel = trimmed + "index.html"
	} else {
		base := path.Base(trimmed)
		if strings.Contains(base, ".") && !strings.HasPrefix(base, ".") {
			rel = trimmed
		} else {
			rel = trimmed + "/index.html"
		}
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("route path %q resolves outside output directory", urlPath)
	}
	return cleaned, nil
}

func hasExcludedPrefix(routePath string, prefixes []string) bool {
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		if strings.HasPrefix(routePath, p) {
			return true
		}
		trimmed := strings.TrimSuffix(p, "/")
		if trimmed != "" && routePath == trimmed {
			return true
		}
	}
	return false
}

func staticPrefixForPattern(pattern string) string {
	if i := strings.IndexByte(pattern, '{'); i >= 0 {
		prefix := pattern[:i]
		if idx := strings.LastIndexByte(prefix, '/'); idx >= 0 {
			return prefix[:idx+1]
		}
		return prefix
	}
	return pattern
}
