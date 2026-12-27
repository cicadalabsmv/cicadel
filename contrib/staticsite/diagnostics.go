package staticsite

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Diagnostic severity levels.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// Diagnostic detection layers.
const (
	LayerRoute   = "route"
	LayerRuntime = "runtime"
	LayerHTML    = "html"
)

// Stable diagnostic codes across all 3 detection layers.
const (
	CodeRouteMutatingMethod = "route_mutating_method"
	CodeRouteAuthRequired   = "route_auth_required"
	CodeRouteMissingParams  = "route_missing_params"
	CodeRouteUnsafePath     = "route_unsafe_path"
	CodeRouteReverseError   = "route_reverse_error"

	CodeRuntimeDBWrite          = "runtime_db_write"
	CodeRuntimeSetCookie        = "runtime_set_cookie"
	CodeRuntimeDynamicVary      = "runtime_dynamic_vary"
	CodeRuntimeUnexpectedStatus = "runtime_unexpected_status"
	CodeRuntimePanic            = "runtime_panic"
	CodeRuntimeNoStore          = "runtime_no_store"
	CodeRuntimeQueryInspect     = "runtime_query_inspect"

	CodeHTMLPostForm       = "html_post_form"
	CodeHTMLCSRFToken      = "html_csrf_token"
	CodeHTMLHTMXMutation   = "html_htmx_mutation"
	CodeHTMLHTMXDynamic    = "html_htmx_dynamic"
	CodeHTMLBrokenLink     = "html_broken_link"
	CodeHTMLBrokenFragment = "html_broken_fragment"
	CodeHTMLDevRouteLink   = "html_dev_route_link"
)

// Diagnostic reports a single static-compatibility finding from Layer 1
// (route metadata), Layer 2 (runtime render traps), or Layer 3 (HTML/link audit).
type Diagnostic struct {
	Layer    string `json:"layer"`
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Route    string `json:"route,omitempty"`
	File     string `json:"file,omitempty"`
	Reason   string `json:"reason"`
	FixHint  string `json:"fix_hint,omitempty"`
}

func (d Diagnostic) String() string {
	loc := d.Route
	if d.File != "" {
		if loc != "" {
			loc += " (" + d.File + ")"
		} else {
			loc = d.File
		}
	}
	if loc != "" {
		return fmt.Sprintf("[%s/%s] %s %s: %s", d.Layer, d.Severity, d.Code, loc, d.Reason)
	}
	return fmt.Sprintf("[%s/%s] %s: %s", d.Layer, d.Severity, d.Code, d.Reason)
}

// PlannedRoute is one concrete URL path and its destination file inside OutputDir.
type PlannedRoute struct {
	RouteName  string            `json:"route_name,omitempty"`
	Pattern    string            `json:"pattern,omitempty"`
	URLPath    string            `json:"url_path"`
	OutputPath string            `json:"output_path"`
	Params     map[string]string `json:"params,omitempty"`
}

// BuildPlan is the deterministic expansion of all routes to render.
type BuildPlan struct {
	Routes           []PlannedRoute `json:"routes"`
	ExcludedRoutes   []string       `json:"excluded_routes,omitempty"`
	ExcludedPaths    []string       `json:"excluded_paths,omitempty"`
	ExcludedPrefixes []string       `json:"excluded_prefixes,omitempty"`
}

// Report summarizes a static site Build or Check run.
type Report struct {
	OK          bool         `json:"ok"`
	OutputDir   string       `json:"output_dir,omitempty"`
	BaseURL     string       `json:"base_url,omitempty"`
	Pages       int          `json:"pages"`
	Assets      int          `json:"assets"`
	Redirects   int          `json:"redirects"`
	ErrorPages  int          `json:"error_pages"`
	Files       []string     `json:"files,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// HasErrors reports whether any diagnostic has severity "error".
func (r *Report) HasErrors() bool {
	if r == nil {
		return false
	}
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Errors returns all diagnostics with severity "error".
func (r *Report) Errors() []Diagnostic {
	if r == nil {
		return nil
	}
	var out []Diagnostic
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityError {
			out = append(out, d)
		}
	}
	return out
}

// Warnings returns all diagnostics with severity "warning".
func (r *Report) Warnings() []Diagnostic {
	if r == nil {
		return nil
	}
	var out []Diagnostic
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityWarning {
			out = append(out, d)
		}
	}
	return out
}

// WriteJSON encodes the report as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// FormatText writes a concise human-readable summary of the report.
func (r *Report) FormatText(w io.Writer) error {
	status := "OK"
	if !r.OK {
		status = "FAILED"
	}
	if _, err := fmt.Fprintf(w, "staticsite %s: %d pages, %d assets, %d redirects, %d error pages", status, r.Pages, r.Assets, r.Redirects, r.ErrorPages); err != nil {
		return err
	}
	if r.OutputDir != "" {
		if _, err := fmt.Fprintf(w, " -> %s", r.OutputDir); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	for _, d := range r.Diagnostics {
		if _, err := fmt.Fprintf(w, "  %s\n", d.String()); err != nil {
			return err
		}
		if d.FixHint != "" {
			if _, err := fmt.Fprintf(w, "    hint: %s\n", d.FixHint); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortDiagnostics(diags []Diagnostic) {
	slices.SortFunc(diags, func(a, b Diagnostic) int {
		if c := strings.Compare(a.Layer, b.Layer); c != 0 {
			return c
		}
		if c := strings.Compare(a.Severity, b.Severity); c != 0 {
			return c
		}
		if c := strings.Compare(a.Code, b.Code); c != 0 {
			return c
		}
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		if c := strings.Compare(a.Route, b.Route); c != 0 {
			return c
		}
		return strings.Compare(a.Reason, b.Reason)
	})
}

func hasDiagnosticErrors(diags []Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}
