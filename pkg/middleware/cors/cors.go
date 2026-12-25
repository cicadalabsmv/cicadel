// Package cors provides Cross-Origin Resource Sharing (CORS) middleware with
// fail-closed origin validation, preflight handling, and Vary management.
package cors

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

// Config configures a CORS Policy.
type Config struct {
	// AllowedOrigins lists exact origins ("https://app.example.com") or "*"
	// (only permitted when AllowCredentials is false).
	AllowedOrigins []string
	// AllowedMethods lists HTTP methods permitted for CORS preflight requests.
	// Empty defaults to GET, HEAD, POST.
	AllowedMethods []string
	// AllowedHeaders lists request header names permitted in preflight
	// Access-Control-Request-Headers (matched case-insensitively), or "*" when
	// AllowCredentials is false.
	AllowedHeaders []string
	// ExposedHeaders lists response headers exposed to browsers via
	// Access-Control-Expose-Headers. "*" is forbidden when AllowCredentials is true.
	ExposedHeaders []string
	// AllowCredentials sets Access-Control-Allow-Credentials: true for allowed
	// origins. Cannot be combined with wildcard "*" origins or headers.
	AllowCredentials bool
	// MaxAge sets Access-Control-Max-Age for preflight responses. Negative
	// durations are rejected.
	MaxAge time.Duration
}

// Policy is a validated, immutable CORS policy safe for concurrent use.
type Policy struct {
	allowAllOrigins  bool
	allowedOrigins   map[string]string // lowercased origin -> canonical origin
	allowAllMethods  bool
	allowedMethods   map[string]struct{}
	allowMethodsHdr  string
	allowAllHeaders  bool
	allowedHeaders   map[string]struct{} // lowercased header names
	allowHeadersHdr  string
	exposedHeaders   string
	allowCredentials bool
	maxAgeHdr        string
}

// New validates cfg and returns an immutable CORS Policy. Any malformed origin,
// header, method, negative MaxAge, or unsafe wildcard/credentials combination
// fails closed with an error.
func New(cfg Config) (*Policy, error) {
	if cfg.MaxAge < 0 {
		return nil, fmt.Errorf("cors: MaxAge must be non-negative, got %v", cfg.MaxAge)
	}

	p := &Policy{
		allowedOrigins:   make(map[string]string, len(cfg.AllowedOrigins)),
		allowedMethods:   make(map[string]struct{}),
		allowedHeaders:   make(map[string]struct{}),
		allowCredentials: cfg.AllowCredentials,
	}

	for _, raw := range cfg.AllowedOrigins {
		if raw == "*" {
			if cfg.AllowCredentials {
				return nil, fmt.Errorf("cors: wildcard origin \"*\" cannot be used with AllowCredentials")
			}
			p.allowAllOrigins = true
			continue
		}
		norm, err := validateOrigin(raw)
		if err != nil {
			return nil, err
		}
		p.allowedOrigins[norm] = norm
	}

	methods := cfg.AllowedMethods
	if len(methods) == 0 {
		methods = []string{http.MethodGet, http.MethodHead, http.MethodPost}
	}
	methodList := make([]string, 0, len(methods))
	for _, raw := range methods {
		if raw == "*" {
			if cfg.AllowCredentials {
				return nil, fmt.Errorf("cors: wildcard method \"*\" cannot be used with AllowCredentials")
			}
			p.allowAllMethods = true
			methodList = append(methodList, "*")
			continue
		}
		if !isHTTPMethod(raw) {
			return nil, fmt.Errorf("cors: invalid method %q", raw)
		}
		if _, dup := p.allowedMethods[raw]; !dup {
			p.allowedMethods[raw] = struct{}{}
			methodList = append(methodList, raw)
		}
	}
	p.allowMethodsHdr = strings.Join(methodList, ", ")

	if len(cfg.AllowedHeaders) > 0 {
		hdrList := make([]string, 0, len(cfg.AllowedHeaders))
		for _, raw := range cfg.AllowedHeaders {
			if raw == "*" {
				if cfg.AllowCredentials {
					return nil, fmt.Errorf("cors: wildcard AllowedHeaders \"*\" cannot be used with AllowCredentials")
				}
				p.allowAllHeaders = true
				hdrList = append(hdrList, "*")
				continue
			}
			if !isHeaderToken(raw) {
				return nil, fmt.Errorf("cors: invalid allowed header %q", raw)
			}
			lower := strings.ToLower(raw)
			if _, dup := p.allowedHeaders[lower]; !dup {
				p.allowedHeaders[lower] = struct{}{}
				hdrList = append(hdrList, raw)
			}
		}
		p.allowHeadersHdr = strings.Join(hdrList, ", ")
	}

	if len(cfg.ExposedHeaders) > 0 {
		expList := make([]string, 0, len(cfg.ExposedHeaders))
		seen := make(map[string]struct{}, len(cfg.ExposedHeaders))
		for _, raw := range cfg.ExposedHeaders {
			if raw == "*" {
				if cfg.AllowCredentials {
					return nil, fmt.Errorf("cors: wildcard ExposedHeaders \"*\" cannot be used with AllowCredentials")
				}
				if _, dup := seen["*"]; !dup {
					seen["*"] = struct{}{}
					expList = append(expList, "*")
				}
				continue
			}
			if !isHeaderToken(raw) {
				return nil, fmt.Errorf("cors: invalid exposed header %q", raw)
			}
			lower := strings.ToLower(raw)
			if _, dup := seen[lower]; !dup {
				seen[lower] = struct{}{}
				expList = append(expList, raw)
			}
		}
		p.exposedHeaders = strings.Join(expList, ", ")
	}

	if cfg.MaxAge > 0 {
		p.maxAgeHdr = strconv.FormatInt(int64(cfg.MaxAge/time.Second), 10)
	}

	return p, nil
}

// Middleware applies the CORS policy to next. It always sets Vary: Origin,
// handles OPTIONS preflight requests directly without invoking next (returning
// 204 on match and 403 without ACAO on rejection), and never reflects an
// unapproved Origin header.
func (p *Policy) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response.AddVary(w, "Origin")

		origin := r.Header.Get("Origin")
		reqMethod := r.Header.Get("Access-Control-Request-Method")
		isPreflight := r.Method == http.MethodOptions && origin != "" && reqMethod != ""

		if isPreflight {
			response.AddVary(w, "Access-Control-Request-Method", "Access-Control-Request-Headers")
			p.handlePreflight(w, r, origin, reqMethod)
			return
		}

		if origin != "" {
			if allowed, ok := p.matchOrigin(origin); ok {
				h := w.Header()
				h.Set("Access-Control-Allow-Origin", allowed)
				if p.allowCredentials {
					h.Set("Access-Control-Allow-Credentials", "true")
				}
				if p.exposedHeaders != "" {
					h.Set("Access-Control-Expose-Headers", p.exposedHeaders)
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (p *Policy) handlePreflight(w http.ResponseWriter, r *http.Request, origin, reqMethod string) {
	allowedOrigin, ok := p.matchOrigin(origin)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if !p.matchMethod(strings.TrimSpace(reqMethod)) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if !p.matchRequestHeaders(r.Header.Values("Access-Control-Request-Headers")) {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	h := w.Header()
	h.Set("Access-Control-Allow-Origin", allowedOrigin)
	if p.allowCredentials {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	if p.allowMethodsHdr != "" {
		h.Set("Access-Control-Allow-Methods", p.allowMethodsHdr)
	}
	if p.allowHeadersHdr != "" {
		h.Set("Access-Control-Allow-Headers", p.allowHeadersHdr)
	}
	if p.maxAgeHdr != "" {
		h.Set("Access-Control-Max-Age", p.maxAgeHdr)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *Policy) matchOrigin(origin string) (string, bool) {
	// Fast path: p.allowedOrigins contains only validated canonical origins.
	if canonical, ok := p.allowedOrigins[origin]; ok {
		return canonical, true
	}
	norm, err := validateOrigin(origin)
	if err != nil {
		// Even with wildcard "*", reject malformed/CRLF origins cleanly; for
		// valid non-allowlisted origins with wildcard, return literal "*".
		return "", false
	}
	if canonical, ok := p.allowedOrigins[norm]; ok {
		return canonical, true
	}
	if p.allowAllOrigins {
		return "*", true
	}
	return "", false
}

func (p *Policy) matchMethod(method string) bool {
	if !isHTTPMethod(method) {
		return false
	}
	if p.allowAllMethods {
		return true
	}
	_, ok := p.allowedMethods[method]
	return ok
}

func (p *Policy) matchRequestHeaders(values []string) bool {
	for _, line := range values {
		rest := line
		for {
			part, after, hasComma := strings.Cut(rest, ",")
			name := strings.Trim(part, " \t")
			if name != "" {
				if !isHeaderToken(name) {
					return false
				}
				if !p.allowAllHeaders {
					if _, ok := p.allowedHeaders[strings.ToLower(name)]; !ok {
						return false
					}
				}
			}
			if !hasComma {
				break
			}
			rest = after
		}
	}
	return true
}

// validateOrigin enforces strict RFC 6454 / Fetch HTTP(S) origin syntax:
// scheme "://" host [ ":" port ], with no path, query, fragment, userinfo,
// whitespace, or control characters.
func validateOrigin(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("cors: origin must not be empty")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c <= 0x20 || c >= 0x7f {
			return "", fmt.Errorf("cors: invalid character in origin %q", raw)
		}
		if c == '\\' || c == '?' || c == '#' || c == '@' || c == '%' {
			return "", fmt.Errorf("cors: origin %q must not contain userinfo, query, fragment, backslash, or percent-encoding", raw)
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("cors: invalid origin %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("cors: origin %q must use http or https scheme", raw)
	}
	if u.User != nil || u.Host == "" || u.Hostname() == "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("cors: invalid origin %q", raw)
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("cors: invalid port in origin %q", raw)
	}
	if _, port, err := net.SplitHostPort(u.Host); err == nil {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("cors: invalid port in origin %q", raw)
		}
	}
	norm := scheme + "://" + strings.ToLower(u.Host)
	if strings.ToLower(raw) != norm {
		return "", fmt.Errorf("cors: invalid origin %q", raw)
	}
	return norm, nil
}

func isHTTPMethod(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

func isHeaderToken(s string) bool {
	if s == "" || s == "*" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return true
}

func isTokenChar(c byte) bool {
	if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
