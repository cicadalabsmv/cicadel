// Package urls declares named routes using Go's standard HTTP mux with typed
// parameter converters, multi-segment path parameters, and context-backed reversal.
//
// # Routes
//
// Path declares one route: an HTTP method, an absolute path pattern, a name
// and a handler. Include prefixes a group of routes and qualifies their names
// with a namespace, and New builds the Router that serves them:
//
//	routes := urls.Include("/blog", "blog",
//		urls.Path("GET", "/", "index", index),
//		urls.Path("GET", "/posts/{id:int}", "post", post),
//		urls.Path("GET", "/files/{name...}", "file", file),
//	)
//	router, err := urls.New(routes...)
//
// A path ending in "/" matches that exact path only, never a subtree.
//
// # Path parameters
//
// A parameter is written in braces inside the path. The grammar is:
//
//	{name}             one path segment, any non-empty text without "/"
//	{name:converter}   one path segment that the named converter accepts
//	{name...}          the rest of the path, one or more segments
//	{name:path}        the same as {name...}
//
// A name is a Go-style identifier: a letter or underscore followed by
// letters, digits or underscores. Each name may appear once in a path. A
// multi-segment parameter ({name...} or {name:path}) must be the whole final
// segment, as in "/files/{name...}". Converter names are lowercase.
//
// The built-in converters are:
//
//	str    any non-empty single segment except "." and ".."; no "/", "\",
//	       NUL, CR or LF. An untyped {name} accepts any segment the standard
//	       mux matches; write {name:str} to add these safety checks.
//	int    one or more ASCII digits that fit a non-negative int64, such as
//	       "42". Read it with Int.
//	slug   one or more ASCII letters, digits, "_" or "-".
//	uuid   a canonical 36-character hyphenated UUID. Read it with UUID.
//	path   one or more segments separated by "/", none of them empty, "." or
//	       "..". Only valid as a multi-segment parameter.
//
// Options.Converters registers project converters under other names; "path"
// is reserved. A request whose value fails its converter does not match the
// route: the router answers 404 Not Found (see Fallbacks below). Handlers
// read values with Param, Int and UUID, or with http.Request.PathValue.
// Reverse and Router.Reverse validate values with the same converters.
//
// # Fallbacks: custom 404 and 405 responses
//
// By default the router answers an unknown path with the standard library's
// plain-text "404 page not found" and a known path with the wrong method with
// "405 Method Not Allowed" and an Allow header. NotFound and MethodNotAllowed
// declare fallback routes that replace those responses for every request
// path at or below the fallback's path. The most specific fallback wins, so a
// JSON API prefix can answer differently from the rest of the site:
//
//	urls.Include("/api/v1", "api",
//		urls.Path("GET", "/tasks/{id:int}", "task", task),
//		urls.NotFound("/", "not-found", jsonNotFound),
//		urls.MethodNotAllowed("/", "method-not-allowed", jsonMethodNotAllowed),
//	)
//
// Here GET /api/v1/missing and GET /api/v1/tasks/abc (a converter mismatch)
// run jsonNotFound, POST /api/v1/tasks/7 runs jsonMethodNotAllowed with the
// Allow header already set, and paths outside /api/v1/ keep the default
// responses. A fallback at "/" covers the whole router. The api package
// provides ready JSON fallbacks in api.ErrorRoutes. Fallback handlers must
// write the status themselves. Fallbacks apply only to the router's own
// 404 and 405 responses, never to a status a matched handler writes.
package urls

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/internal/reqstate"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

// Route is one named route, or a fallback declared with NotFound or
// MethodNotAllowed. Build routes with Path rather than a struct literal.
type Route struct {
	Method, Path, Name string
	Handler            http.Handler
	// LoginNotRequired opts this route out of global LoginRequiredMiddleware.
	LoginNotRequired bool
	// Workflow attaches optional requirement metadata to this route.
	Workflow *workflows.Spec
	// NoStatic marks this route as dynamic-only and excluded from static site export.
	NoStatic bool
}

// RouteInfo describes a registered route for inspection.
type RouteInfo struct {
	Method           string          `json:"method"`
	Path             string          `json:"path"`
	Name             string          `json:"name"`
	LoginNotRequired bool            `json:"login_not_required,omitempty"`
	Workflow         *workflows.Spec `json:"workflow,omitempty"`
	NoStatic         bool            `json:"no_static,omitempty"`
}

// RouteParam describes a named path parameter and its optional converter.
type RouteParam struct {
	Name      string `json:"name"`
	Converter string `json:"converter,omitempty"`
	Wildcard  bool   `json:"wildcard,omitempty"`
}

// ParseParams extracts path parameters and converters from a route pattern.
func ParseParams(path string) []RouteParam {
	matches := paramToken.FindAllStringSubmatchIndex(path, -1)
	if len(matches) == 0 {
		return nil
	}
	params := make([]RouteParam, 0, len(matches))
	for _, idx := range matches {
		name := path[idx[2]:idx[3]]
		conv := ""
		if idx[4] >= 0 {
			conv = path[idx[4]:idx[5]]
		}
		dots := idx[6] >= 0
		wildcard := dots || conv == "path"
		if wildcard {
			conv = "path"
		}
		params = append(params, RouteParam{
			Name:      name,
			Converter: conv,
			Wildcard:  wildcard,
		})
	}
	return params
}

// Converter validates and optionally formats a single-segment URL parameter.
// Match must return true only for valid parameter values. When Format is nil,
// Reverse validates with Match and escapes with url.PathEscape.
type Converter struct {
	Match  func(value string) bool
	Format func(value string) (string, error)
}

// Options configures Router construction in NewWith.
type Options struct {
	// Converters registers custom single-segment converters keyed by lowercase
	// identifier (e.g. "year"), used in a path as {name:year}. Built-in
	// converters are "str", "int", "slug", "uuid", and "path"; the package
	// documentation describes what each accepts.
	Converters map[string]Converter
}

// Path declares a route: h serves requests with the HTTP method whose URL
// path matches the pattern path. name identifies the route for Reverse and
// Current and must be unique in the router.
//
// method is one HTTP method such as "GET" or "POST"; a "GET" route also
// serves HEAD. An empty method is rejected: declare one route per method, or
// a NotFound / MethodNotAllowed fallback for the methods a path does not
// accept. path is absolute and may contain parameters:
//
//	{name}             one path segment
//	{name:converter}   one segment accepted by a converter: str, int, slug,
//	                   uuid, or a custom converter from Options.Converters
//	{name...}          the rest of the path (one or more segments)
//	{name:path}        the same as {name...}
//
// For example:
//
//	urls.Path("GET", "/posts/{id:int}", "post", post)
//	urls.Path("POST", "/api/v1/tasks/{id:int}/complete", "task-complete", complete)
//	urls.Path("GET", "/tags/{slug:slug}", "tag", tag)
//	urls.Path("GET", "/objects/{id:uuid}", "object", object)
//	urls.Path("GET", "/docs/{file...}", "doc", doc)
//
// A multi-segment parameter must be the whole final segment. A path ending
// in "/" matches exactly that path. A value its converter rejects is answered
// with 404 Not Found, by the nearest NotFound fallback when one is declared.
// The package documentation describes each converter.
func Path(method, path, name string, h http.HandlerFunc) Route {
	return Route{Method: method, Path: path, Name: name, Handler: h}
}

// LoginNotRequired marks route as intentionally accessible without
// authentication when global LoginRequiredMiddleware is enabled.
func LoginNotRequired(route Route) Route {
	route.LoginNotRequired = true
	route.Workflow = workflows.CloneSpec(route.Workflow)
	return route
}

// LoginNotRequiredRoutes marks each route in routes as intentionally accessible
// without authentication when global LoginRequiredMiddleware is enabled.
func LoginNotRequiredRoutes(routes ...Route) []Route {
	out := make([]Route, len(routes))
	for i, r := range routes {
		r.LoginNotRequired = true
		r.Workflow = workflows.CloneSpec(r.Workflow)
		out[i] = r
	}
	return out
}

// WithWorkflow attaches a workflow specification to route and returns the
// updated Route.
func WithWorkflow(route Route, spec workflows.Spec) Route {
	cp := spec.Clone()
	route.Workflow = &cp
	return route
}

// WithWorkflowPart links route to an existing multi-view workflow identified by
// workflowID, with an optional step description.
func WithWorkflowPart(route Route, workflowID string, step ...string) Route {
	spec := workflows.PartSpec(workflowID, step...)
	route.Workflow = &spec
	return route
}

// InternalRoute marks route as intentionally internal (not a user-facing
// workflow) with an explanatory reason.
func InternalRoute(route Route, reason string) Route {
	var spec workflows.Spec
	if route.Workflow != nil {
		spec = route.Workflow.Clone()
	}
	spec.Internal = true
	spec.InternalReason = reason
	route.Workflow = &spec
	return route
}

// NoStatic marks route as dynamic-only so static site exporters skip it.
func NoStatic(route Route) Route {
	route.NoStatic = true
	route.Workflow = workflows.CloneSpec(route.Workflow)
	return route
}

// NoStaticRoutes marks each route in routes as dynamic-only so static site
// exporters skip them.
func NoStaticRoutes(routes ...Route) []Route {
	out := make([]Route, len(routes))
	for i, r := range routes {
		r.NoStatic = true
		r.Workflow = workflows.CloneSpec(r.Workflow)
		out[i] = r
	}
	return out
}

// Reserved Route.Method values marking fallback routes. They contain a
// character no HTTP method may contain, so they never collide with one.
const (
	notFoundMethod         = "@not-found"
	methodNotAllowedMethod = "@method-not-allowed"
)

// NotFound declares a fallback route: h answers every request at or below
// path that matches no route, and every request whose path parameter fails
// its converter on a route at or below path. path is a static prefix such as
// "/" or "/api/v1/"; inside Include it is relative to the prefix, so
// NotFound("/", ...) covers the included group. When fallbacks nest, the
// longest matching path wins. name must be unique in the router and is
// reported by Current while h runs; it cannot be reversed. h must write the
// 404 status itself.
func NotFound(path, name string, h http.HandlerFunc) Route {
	return Route{Method: notFoundMethod, Path: path, Name: name, Handler: h}
}

// MethodNotAllowed declares a fallback route: h answers every request at or
// below path whose path matches a route but whose method does not. The router
// sets the Allow header to the methods the path accepts before calling h,
// and h must write the 405 status itself. path, name and nesting follow the
// rules of NotFound.
func MethodNotAllowed(path, name string, h http.HandlerFunc) Route {
	return Route{Method: methodNotAllowedMethod, Path: path, Name: name, Handler: h}
}

// Include prefixes paths and qualifies names with namespace:name, preserving
// route metadata such as LoginNotRequired, Workflow, and NoStatic. Fallback
// routes declared with NotFound and MethodNotAllowed are prefixed the same
// way, so they scope to the included group.
func Include(prefix, namespace string, routes ...Route) []Route {
	out := make([]Route, len(routes))
	for i, r := range routes {
		r.Path = strings.TrimSuffix(prefix, "/") + r.Path
		if namespace != "" {
			r.Name = namespace + ":" + r.Name
		}
		r.Workflow = workflows.CloneSpec(r.Workflow)
		out[i] = r
	}
	return out
}

type paramSpec struct {
	token     string
	name      string
	converter string
	wildcard  bool
	check     Converter
}

type compiledRoute struct {
	route           Route
	muxPath         string
	params          []paramSpec
	literals        []string // len(literals) == len(params)+1
	escapedLiterals []string // EscapedPath forms of literals for Match
}

type Router struct {
	mux       *http.ServeMux
	named     map[string]compiledRoute
	byPattern map[string]compiledRoute
	order     []RouteInfo
	// notFound and methodNotAllowed hold the declared fallbacks, longest
	// scope first. Both are empty for a router without fallbacks, which then
	// serves straight from the mux.
	notFound         []fallback
	methodNotAllowed []fallback
}

// fallback is a NotFound or MethodNotAllowed handler scoped to the request
// paths at or below base ("" for the whole router, "/api/v1" for /api/v1/).
type fallback struct {
	base      string
	baseSlash string
	handler   http.Handler
}

func (f fallback) covers(path string) bool {
	return f.base == "" || path == f.base || strings.HasPrefix(path, f.baseSlash)
}

// nearest returns the most specific fallback covering path, or nil.
func nearest(fallbacks []fallback, path string) http.Handler {
	for _, f := range fallbacks {
		if f.covers(path) {
			return f.handler
		}
	}
	return nil
}

var (
	paramToken    = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(?::([a-z][a-z0-9_]*)|(\.\.\.))?\}`)
	converterName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

func isDigits(v string) bool {
	if len(v) == 0 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func isSlug(v string) bool {
	if len(v) == 0 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func builtinConverters() map[string]Converter {
	return map[string]Converter{
		"str": {
			Match: isSafeSingleSegment,
		},
		"int": {
			Match: func(v string) bool {
				if !isDigits(v) {
					return false
				}
				_, err := strconv.ParseInt(v, 10, 64)
				return err == nil
			},
		},
		"slug": {
			Match: isSlug,
		},
		"uuid": {
			Match: func(v string) bool {
				if len(v) != 36 {
					return false
				}
				_, err := fields.ParseUUID(v)
				return err == nil
			},
		},
	}
}

func isSafeSingleSegment(v string) bool {
	return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, "/\\\x00\r\n")
}

func isSafeMultiSegment(v string) bool {
	if v == "" || strings.HasPrefix(v, "/") || strings.HasSuffix(v, "/") || strings.ContainsAny(v, "\\\x00\r\n") {
		return false
	}
	for _, seg := range strings.Split(v, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func escapeMultiSegment(v string) (string, error) {
	if !isSafeMultiSegment(v) {
		return "", fmt.Errorf("invalid multi-segment path")
	}
	parts := strings.Split(v, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/"), nil
}

// New builds a Router with the built-in converters ("str", "int", "slug",
// "uuid", and "path" / "{name...}").
func New(routes ...Route) (*Router, error) {
	return NewWith(Options{}, routes...)
}

// NewWith builds a Router with built-in and custom converters.
func NewWith(opts Options, routes ...Route) (r *Router, err error) {
	converters := builtinConverters()
	for name, conv := range opts.Converters {
		if !converterName.MatchString(name) {
			return nil, fmt.Errorf("invalid URL converter name %q", name)
		}
		if name == "path" {
			return nil, fmt.Errorf("URL converter %q is reserved for multi-segment paths", name)
		}
		if conv.Match == nil {
			return nil, fmt.Errorf("URL converter %q requires a Match function", name)
		}
		converters[name] = conv
	}

	current := ""
	var registered []compiledRoute
	defer func() {
		if v := recover(); v != nil {
			r = nil
			err = fmt.Errorf("route %q: invalid or conflicting URL configuration: %v", current, v)
			// Name the route that already owns the conflicting pattern, so
			// a clash between two apps identifies both of them.
			message := fmt.Sprint(v)
			for _, earlier := range registered {
				if strings.Contains(message, fmt.Sprintf("%q", earlier.route.Method+" "+earlier.muxPath)) {
					err = fmt.Errorf("route %q conflicts with route %q: %v", current, earlier.route.Name, v)
					break
				}
			}
		}
	}()

	r = &Router{mux: http.NewServeMux(), named: map[string]compiledRoute{}, byPattern: map[string]compiledRoute{}}
	// Fallbacks are collected first: a route's converter guard needs the
	// NotFound fallback that covers it, wherever it was declared.
	names := map[string]bool{}
	scopes := map[string]bool{}
	for _, route := range routes {
		if route.Method != notFoundMethod && route.Method != methodNotAllowedMethod {
			continue
		}
		if route.Name == "" || route.Handler == nil || !strings.HasPrefix(route.Path, "/") {
			return nil, fmt.Errorf("fallback route requires name, absolute path, and handler")
		}
		if names[route.Name] {
			return nil, fmt.Errorf("duplicate route name %q", route.Name)
		}
		names[route.Name] = true
		if strings.ContainsAny(route.Path, "{}?#") {
			return nil, fmt.Errorf("fallback route %q: path %q must be a static prefix without parameters", route.Name, route.Path)
		}
		base := strings.TrimRight(route.Path, "/")
		if scopes[route.Method+" "+base] {
			return nil, fmt.Errorf("fallback route %q: path %q already has this fallback", route.Name, route.Path)
		}
		scopes[route.Method+" "+base] = true
		entry := fallback{base: base, baseSlash: base + "/", handler: matched(route.Name, route.Handler)}
		if route.Method == notFoundMethod {
			r.notFound = append(r.notFound, entry)
		} else {
			r.methodNotAllowed = append(r.methodNotAllowed, entry)
		}
	}
	for _, list := range [][]fallback{r.notFound, r.methodNotAllowed} {
		sort.SliceStable(list, func(i, j int) bool { return len(list[i].base) > len(list[j].base) })
	}
	for _, route := range routes {
		if route.Method == notFoundMethod || route.Method == methodNotAllowedMethod {
			continue
		}
		if route.Name == "" || route.Handler == nil || !strings.HasPrefix(route.Path, "/") {
			return nil, fmt.Errorf("route requires name, absolute path, and handler")
		}
		if names[route.Name] {
			return nil, fmt.Errorf("duplicate route name %q", route.Name)
		}
		names[route.Name] = true
		if strings.ContainsAny(route.Method, " \t\r\n@") || route.Method == "" {
			return nil, fmt.Errorf("route %q requires an HTTP method", route.Name)
		}

		route.Workflow = workflows.CloneSpec(route.Workflow)
		compiled, compileErr := compileRoute(route, converters)
		if compileErr != nil {
			return nil, compileErr
		}
		current = route.Name
		handler := matched(route.Name, route.Handler)
		if needsConverterGuard(compiled.params) {
			handler = guardConverters(compiled.params, handler, nearest(r.notFound, staticPrefix(route.Path)))
		}
		pattern := route.Method + " " + compiled.muxPath
		r.mux.Handle(pattern, handler)
		r.named[route.Name] = compiled
		r.byPattern[pattern] = compiled
		r.order = append(r.order, RouteInfo{
			Method:           route.Method,
			Path:             route.Path,
			Name:             route.Name,
			LoginNotRequired: route.LoginNotRequired,
			Workflow:         workflows.CloneSpec(route.Workflow),
			NoStatic:         route.NoStatic,
		})
		registered = append(registered, compiled)
	}
	return r, nil
}

func compileRoute(route Route, converters map[string]Converter) (compiledRoute, error) {
	remainder := paramToken.ReplaceAllString(route.Path, "")
	if strings.ContainsAny(remainder, "{}?#") {
		return compiledRoute{}, fmt.Errorf("route %q: invalid URL parameter syntax in %q", route.Name, route.Path)
	}

	matches := paramToken.FindAllStringSubmatchIndex(route.Path, -1)
	seen := map[string]bool{}
	var params []paramSpec
	literals := make([]string, 0, len(matches)+1)
	var muxBuilder strings.Builder
	last := 0
	for _, idx := range matches {
		token := route.Path[idx[0]:idx[1]]
		name := route.Path[idx[2]:idx[3]]
		conv := ""
		if idx[4] >= 0 {
			conv = route.Path[idx[4]:idx[5]]
		}
		dots := idx[6] >= 0
		if seen[name] {
			return compiledRoute{}, fmt.Errorf("route %q: duplicate URL parameter %q", route.Name, name)
		}
		seen[name] = true
		literals = append(literals, route.Path[last:idx[0]])

		isWildcard := dots || conv == "path"
		if isWildcard {
			if idx[1] != len(route.Path) || idx[0] == 0 || route.Path[idx[0]-1] != '/' {
				return compiledRoute{}, fmt.Errorf("route %q: multi-segment parameter %q must be the final path segment", route.Name, name)
			}
			params = append(params, paramSpec{
				token:     token,
				name:      name,
				converter: "path",
				wildcard:  true,
				check:     Converter{Match: isSafeMultiSegment, Format: escapeMultiSegment},
			})
			muxBuilder.WriteString(route.Path[last:idx[0]])
			muxBuilder.WriteString("{" + name + "...}")
		} else {
			spec := paramSpec{token: token, name: name, converter: conv}
			if conv != "" {
				c, ok := converters[conv]
				if !ok {
					return compiledRoute{}, fmt.Errorf("route %q: unknown URL converter %q", route.Name, conv)
				}
				spec.check = c
			}
			params = append(params, spec)
			muxBuilder.WriteString(route.Path[last:idx[0]])
			muxBuilder.WriteString("{" + name + "}")
		}
		last = idx[1]
	}
	literals = append(literals, route.Path[last:])
	muxBuilder.WriteString(route.Path[last:])
	muxPattern := muxPath(muxBuilder.String())
	escapedLiterals := make([]string, len(literals))
	for i, lit := range literals {
		escapedLiterals[i] = (&url.URL{Path: lit}).EscapedPath()
	}
	return compiledRoute{route: route, muxPath: muxPattern, params: params, literals: literals, escapedLiterals: escapedLiterals}, nil
}

func (c compiledRoute) matchPath(req *http.Request) bool {
	p := req.URL.EscapedPath()
	if len(c.params) == 0 {
		return p == c.escapedLiterals[0]
	}
	for i, spec := range c.params {
		lit := c.escapedLiterals[i]
		if !strings.HasPrefix(p, lit) {
			return false
		}
		p = p[len(lit):]
		var raw string
		if spec.wildcard {
			raw = p
			p = ""
		} else if c.escapedLiterals[i+1] == "" {
			if strings.ContainsRune(p, '/') {
				return false
			}
			raw = p
			p = ""
		} else {
			idx := strings.IndexByte(p, '/')
			if idx < 0 {
				return false
			}
			raw = p[:idx]
			p = p[idx:]
		}
		val, err := url.PathUnescape(raw)
		if err != nil {
			return false
		}
		if spec.check.Match != nil && !spec.check.Match(val) {
			return false
		}
	}
	return p == c.escapedLiterals[len(c.params)]
}

func needsConverterGuard(params []paramSpec) bool {
	for _, p := range params {
		if p.wildcard || p.converter != "" {
			return true
		}
	}
	return false
}

// guardConverters answers a request whose parameter fails its converter with
// notFound, the NotFound fallback covering the route, or the standard 404.
func guardConverters(params []paramSpec, next, notFound http.Handler) http.Handler {
	if notFound == nil {
		notFound = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fw, ok := w.(*fallbackWriter); ok {
			fw.matched = true
			w = fw.w
		}
		for _, p := range params {
			if p.check.Match == nil {
				continue
			}
			val := r.PathValue(p.name)
			if !p.check.Match(val) {
				notFound.ServeHTTP(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// staticPrefix returns the part of a route path before its first parameter,
// which is what decides the fallback scope a route belongs to.
func staticPrefix(path string) string {
	if i := strings.IndexByte(path, '{'); i >= 0 {
		return strings.TrimRight(path[:i], "/")
	}
	return strings.TrimRight(path, "/")
}

// muxPath matches a trailing-slash path exactly instead of as a subtree.
func muxPath(path string) string {
	if strings.HasSuffix(path, "/") {
		return path + "{$}"
	}
	return path
}

var fallbackWriterPool = sync.Pool{
	New: func() any {
		return &fallbackWriter{header: make(http.Header, 4)}
	},
}

// fallbackWriter intercepts ServeMux's built-in 404, 405, and clean-path
// redirect responses in a single ServeMux dispatch pass. Matched routes
// immediately unwrap w = fw.w before running their handler so normal requests
// incur zero wrapper overhead and preserve all ResponseWriter interfaces.
type fallbackWriter struct {
	w       http.ResponseWriter
	header  http.Header
	body    bytes.Buffer
	status  int
	matched bool
}

func (f *fallbackWriter) Header() http.Header { return f.header }
func (f *fallbackWriter) WriteHeader(status int) {
	if f.status == 0 {
		f.status = status
	}
}
func (f *fallbackWriter) Write(data []byte) (int, error) {
	if f.status == 0 {
		f.status = http.StatusOK
	}
	return f.body.Write(data)
}

func releaseFallbackWriter(fw *fallbackWriter) {
	fw.w = nil
	fw.status = 0
	fw.matched = false
	if len(fw.header) > 0 {
		clear(fw.header)
	}
	if fw.body.Cap() <= 4096 {
		fw.body.Reset()
	} else {
		fw.body = bytes.Buffer{}
	}
	fallbackWriterPool.Put(fw)
}

// ServeHTTP dispatches req to its route. Requests no route serves get the
// nearest NotFound or MethodNotAllowed fallback, or the standard library's
// plain-text 404 and 405 responses when none covers the path.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if len(r.notFound) == 0 && len(r.methodNotAllowed) == 0 {
		r.mux.ServeHTTP(w, req)
		return
	}
	notFound := nearest(r.notFound, req.URL.Path)
	methodNotAllowed := nearest(r.methodNotAllowed, req.URL.Path)
	if notFound == nil && methodNotAllowed == nil {
		r.mux.ServeHTTP(w, req)
		return
	}
	fw := fallbackWriterPool.Get().(*fallbackWriter)
	fw.w = w
	r.mux.ServeHTTP(fw, req)
	if fw.matched {
		releaseFallbackWriter(fw)
		return
	}
	status := fw.status
	switch {
	case status == http.StatusNotFound && notFound != nil:
		releaseFallbackWriter(fw)
		notFound.ServeHTTP(w, req)
	case status == http.StatusMethodNotAllowed && methodNotAllowed != nil:
		if allow := fw.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		releaseFallbackWriter(fw)
		methodNotAllowed.ServeHTTP(w, req)
	default:
		dst := w.Header()
		for k, vals := range fw.header {
			dst[k] = append([]string(nil), vals...)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		if fw.body.Len() > 0 {
			_, _ = w.Write(fw.body.Bytes())
		}
		releaseFallbackWriter(fw)
	}
}

// Match reports whether req matches a registered route without executing its
// handler. It respects HTTP methods (including HEAD matching GET), exact
// trailing-slash patterns, and typed path parameter converters. Unmatched
// paths, wrong methods (405), converter mismatches, and clean-path redirects
// return (RouteInfo{}, false).
func (r *Router) Match(req *http.Request) (RouteInfo, bool) {
	if r == nil || req == nil {
		return RouteInfo{}, false
	}
	_, pattern := r.mux.Handler(req)
	if pattern == "" {
		return RouteInfo{}, false
	}
	compiled, ok := r.byPattern[pattern]
	if !ok {
		return RouteInfo{}, false
	}
	if !compiled.matchPath(req) {
		return RouteInfo{}, false
	}
	return RouteInfo{
		Method:           compiled.route.Method,
		Path:             compiled.route.Path,
		Name:             compiled.route.Name,
		LoginNotRequired: compiled.route.LoginNotRequired,
		Workflow:         workflows.CloneSpec(compiled.route.Workflow),
		NoStatic:         compiled.route.NoStatic,
	}, true
}

// Routes returns registered route metadata in registration order.
func (r *Router) Routes() []RouteInfo {
	out := make([]RouteInfo, len(r.order))
	for i, info := range r.order {
		info.Workflow = workflows.CloneSpec(info.Workflow)
		out[i] = info
	}
	return out
}

func formatParamValue(spec paramSpec, v string) (string, error) {
	if spec.wildcard {
		escaped, err := escapeMultiSegment(v)
		if err != nil {
			return "", fmt.Errorf("invalid URL parameter %q: %w", spec.name, err)
		}
		return escaped, nil
	}
	if !isSafeSingleSegment(v) {
		return "", fmt.Errorf("invalid or missing URL parameter %q", spec.name)
	}
	if spec.check.Match != nil && !spec.check.Match(v) {
		return "", fmt.Errorf("invalid URL parameter %q for converter %q", spec.name, spec.converter)
	}
	if spec.check.Format != nil {
		formatted, err := spec.check.Format(v)
		if err != nil {
			return "", fmt.Errorf("invalid URL parameter %q for converter %q: %w", spec.name, spec.converter, err)
		}
		return formatted, nil
	}
	return url.PathEscape(v), nil
}

func (r *Router) Reverse(name string, params map[string]string) (string, error) {
	compiled, ok := r.named[name]
	if !ok {
		return "", fmt.Errorf("unknown route %q", name)
	}
	if len(compiled.params) == 0 {
		if len(params) != 0 {
			return "", fmt.Errorf("unexpected URL parameters")
		}
		return compiled.route.Path, nil
	}
	var b strings.Builder
	b.Grow(len(compiled.route.Path) + 16)
	for i, spec := range compiled.params {
		b.WriteString(compiled.literals[i])
		v, ok := params[spec.name]
		if !ok {
			return "", fmt.Errorf("invalid or missing URL parameter %q", spec.name)
		}
		formatted, err := formatParamValue(spec, v)
		if err != nil {
			return "", err
		}
		b.WriteString(formatted)
	}
	b.WriteString(compiled.literals[len(compiled.params)])
	if len(params) != len(compiled.params) {
		return "", fmt.Errorf("unexpected URL parameters")
	}
	return b.String(), nil
}

func (r *Router) reversePairs(name string, pairs []string) (string, error) {
	compiled, ok := r.named[name]
	if !ok {
		return "", fmt.Errorf("unknown route %q", name)
	}
	nPairs := len(pairs) / 2
	// Check for duplicate parameter names.
	if nPairs <= 8 {
		for i := 0; i < len(pairs); i += 2 {
			for j := i + 2; j < len(pairs); j += 2 {
				if pairs[i] == pairs[j] {
					return "", fmt.Errorf("repeated parameter %q", pairs[i])
				}
			}
		}
	} else {
		values := make(map[string]string, nPairs)
		for i := 0; i < len(pairs); i += 2 {
			if _, dup := values[pairs[i]]; dup {
				return "", fmt.Errorf("repeated parameter %q", pairs[i])
			}
			values[pairs[i]] = pairs[i+1]
		}
		return r.Reverse(name, values)
	}
	if len(compiled.params) == 0 {
		if nPairs != 0 {
			return "", fmt.Errorf("unexpected URL parameters")
		}
		return compiled.route.Path, nil
	}
	var b strings.Builder
	b.Grow(len(compiled.route.Path) + 16)
	for i, spec := range compiled.params {
		b.WriteString(compiled.literals[i])
		found := false
		var v string
		for j := 0; j < len(pairs); j += 2 {
			if pairs[j] == spec.name {
				v = pairs[j+1]
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("invalid or missing URL parameter %q", spec.name)
		}
		formatted, err := formatParamValue(spec, v)
		if err != nil {
			return "", err
		}
		b.WriteString(formatted)
	}
	b.WriteString(compiled.literals[len(compiled.params)])
	if nPairs != len(compiled.params) {
		return "", fmt.Errorf("unexpected URL parameters")
	}
	return b.String(), nil
}

// Param returns the raw path parameter value from req.
func Param(req *http.Request, name string) string {
	return req.PathValue(name)
}

// Int parses a non-negative base-10 integer path parameter from req.
func Int(req *http.Request, name string) (int64, error) {
	raw := req.PathValue(name)
	if !isDigits(raw) {
		return 0, fmt.Errorf("urls: parameter %q is not a non-negative integer", name)
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("urls: parameter %q out of range: %w", name, err)
	}
	return n, nil
}

// UUID parses a canonical hyphenated UUID path parameter from req.
func UUID(req *http.Request, name string) (fields.UUID, error) {
	raw := req.PathValue(name)
	if len(raw) != 36 {
		return fields.UUID{}, fmt.Errorf("urls: parameter %q is not a canonical UUID", name)
	}
	return fields.ParseUUID(raw)
}

type routerKey struct{}
type currentKey struct{}

// matched records the route name in the request context for Current.
func matched(name string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if fw, ok := w.(*fallbackWriter); ok {
			fw.matched = true
			w = fw.w
		}
		if st := reqstate.From(req.Context()); st != nil {
			st.RouteName = name
			next.ServeHTTP(w, req)
			return
		}
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), currentKey{}, name)))
	})
}

// WithRouter returns ctx carrying r for Reverse. The application installs its
// router into every request, its commands, Start hooks and Application.Context.
func WithRouter(ctx context.Context, r *Router) context.Context {
	return context.WithValue(ctx, routerKey{}, r)
}

// RouterFrom returns the router installed with WithRouter, or nil.
func RouterFrom(ctx context.Context) *Router {
	r, _ := ctx.Value(routerKey{}).(*Router)
	return r
}

// Reverse builds the path of a named route from the router in ctx, with
// parameters given as name, value pairs:
//
//	urls.Reverse(ctx, "blog:post", "slug", post.Slug)
//
// It returns an error for an unknown name, a missing, extra, repeated or
// unsafe parameter, or a context without a router. In a .templ component use
// it directly as an attribute value: href={ urls.Reverse(ctx, "home") }.
func Reverse(ctx context.Context, name string, params ...string) (string, error) {
	r := RouterFrom(ctx)
	if r == nil {
		return "", fmt.Errorf("reverse %q: no router in context; use the request context or Application.Context", name)
	}
	if len(params)%2 != 0 {
		return "", fmt.Errorf("reverse %q: parameters must be name, value pairs", name)
	}
	path, err := r.reversePairs(name, params)
	if err != nil {
		return "", fmt.Errorf("reverse %q: %w", name, err)
	}
	return path, nil
}

// Current returns the name of the route serving the request whose context is
// ctx, such as "blog:post", or "" before routing (global middleware) and for
// unmatched requests.
func Current(ctx context.Context) string {
	if name, ok := ctx.Value(currentKey{}).(string); ok {
		return name
	}
	if st := reqstate.From(ctx); st != nil {
		return st.RouteName
	}
	return ""
}

// Namespace returns the namespace of the current route ("blog" for
// "blog:post"), or "". Navigation uses it to mark the active section.
func Namespace(ctx context.Context) string {
	name := Current(ctx)
	if i := strings.LastIndex(name, ":"); i >= 0 {
		return name[:i]
	}
	return ""
}
