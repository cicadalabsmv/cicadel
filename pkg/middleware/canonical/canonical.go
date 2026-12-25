// Package canonical provides canonical host and trailing-slash redirect
// middleware with strict validation and open-redirect protection.
package canonical

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
)

// HostConfig configures the Host canonicalization middleware.
type HostConfig struct {
	// Host is the required canonical host (host or host:port), e.g.
	// "example.com" or "example.com:8443". Must not contain a scheme, path,
	// userinfo, whitespace, or control characters.
	Host string
	// Status is the redirect status code. Zero defaults to 308 Permanent
	// Redirect. Allowed values are 301, 302, 307, and 308.
	Status int
	// ExemptPaths lists exact URL paths (such as "/healthz") that bypass host
	// canonicalization.
	ExemptPaths []string
	// TrustForwardedProto trusts X-Forwarded-Proto: https in addition to
	// security.IsHTTPS(r) (direct TLS or trusted-proxy security.MarkHTTPS).
	// Leave false when running inside Cicadel's Application proxy handling or
	// directly exposed to untrusted clients.
	TrustForwardedProto bool
}

// Host returns middleware that redirects requests whose Host header does not
// match cfg.Host (case-insensitively) to the canonical host while preserving
// scheme, path, and query string. Configuration errors fail closed.
func Host(cfg HostConfig) (func(http.Handler) http.Handler, error) {
	if err := validateHost(cfg.Host); err != nil {
		return nil, err
	}
	status, err := validateRedirectStatus(cfg.Status)
	if err != nil {
		return nil, err
	}
	exempt := make(map[string]struct{}, len(cfg.ExemptPaths))
	for _, p := range cfg.ExemptPaths {
		exempt[p] = struct{}{}
	}
	canonicalHost := cfg.Host
	trustProto := cfg.TrustForwardedProto

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, skip := exempt[r.URL.Path]; skip {
				next.ServeHTTP(w, r)
				return
			}
			if strings.EqualFold(r.Host, canonicalHost) {
				next.ServeHTTP(w, r)
				return
			}

			scheme := "http"
			if isHTTPS(r, trustProto) {
				scheme = "https"
			}

			escapedPath := r.URL.EscapedPath()
			if escapedPath == "" {
				escapedPath = "/"
			} else if !strings.HasPrefix(escapedPath, "/") {
				escapedPath = "/" + escapedPath
			}
			if hasControlChars(escapedPath) || hasControlChars(r.URL.RawQuery) {
				http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
				return
			}

			target := scheme + "://" + canonicalHost + escapedPath
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, status)
		})
	}, nil
}

func isHTTPS(r *http.Request, trustForwardedProto bool) bool {
	if security.IsHTTPS(r) {
		return true
	}
	if !trustForwardedProto {
		return false
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if comma := strings.IndexByte(proto, ','); comma >= 0 {
		proto = proto[:comma]
	}
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

func validateHost(host string) error {
	if host == "" {
		return fmt.Errorf("canonical: Host must not be empty")
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if c <= 0x20 || c >= 0x7f {
			return fmt.Errorf("canonical: invalid character in Host %q", host)
		}
		switch c {
		case '/', '\\', '?', '#', '@', '%':
			return fmt.Errorf("canonical: Host %q must not contain path, query, fragment, userinfo, or percent-encoding", host)
		}
	}
	u, err := url.Parse("http://" + host)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Host != host || u.Hostname() == "" {
		return fmt.Errorf("canonical: invalid Host %q", host)
	}
	if strings.HasSuffix(host, ":") {
		return fmt.Errorf("canonical: invalid port in Host %q", host)
	}
	if _, port, err := net.SplitHostPort(host); err == nil {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("canonical: invalid port in Host %q", host)
		}
	}
	return nil
}

func validateRedirectStatus(status int) (int, error) {
	if status == 0 {
		return http.StatusPermanentRedirect, nil
	}
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return status, nil
	default:
		return 0, fmt.Errorf("canonical: unsupported redirect status %d (allowed: 301, 302, 307, 308)", status)
	}
}

// SlashMode selects how trailing slashes are canonicalized.
type SlashMode int

const (
	// AddTrailingSlash redirects paths without a trailing slash (other than "/")
	// to the same path with a trailing slash appended.
	AddTrailingSlash SlashMode = iota + 1
	// StripTrailingSlash redirects paths ending with a trailing slash (other
	// than "/") to the same path without trailing slashes.
	StripTrailingSlash
)

// SlashConfig configures trailing-slash canonicalization middleware.
type SlashConfig struct {
	// Mode must be AddTrailingSlash or StripTrailingSlash.
	Mode SlashMode
	// Status is the redirect status code. Zero defaults to 308 Permanent
	// Redirect. Allowed values are 301, 302, 307, and 308.
	Status int
	// SkipExtensions skips AddTrailingSlash redirects when the last path
	// segment contains a file extension (such as "/robots.txt" or "/app.css").
	// Note: because Go's bool zero value is false, set SkipExtensions: true
	// when enabling AddTrailingSlash if file-like paths should be skipped.
	SkipExtensions bool
	// ExemptPrefixes lists path prefixes (such as "/api/") that bypass
	// trailing-slash redirection.
	ExemptPrefixes []string
}

// Slash returns middleware that canonicalizes trailing slashes for GET and HEAD
// requests. It never redirects "/", preserves query strings, and refuses to
// emit protocol-relative or otherwise unsafe redirect targets.
func Slash(cfg SlashConfig) (func(http.Handler) http.Handler, error) {
	if cfg.Mode != AddTrailingSlash && cfg.Mode != StripTrailingSlash {
		return nil, fmt.Errorf("canonical: invalid SlashMode %d", cfg.Mode)
	}
	status, err := validateRedirectStatus(cfg.Status)
	if err != nil {
		return nil, err
	}
	prefixes := make([]string, 0, len(cfg.ExemptPrefixes))
	for _, p := range cfg.ExemptPrefixes {
		if p != "" {
			prefixes = append(prefixes, p)
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			rawPath := r.URL.Path
			if rawPath == "" || rawPath == "/" {
				next.ServeHTTP(w, r)
				return
			}
			// Fast path: when RawPath is empty and the path is already in canonical
			// trailing-slash form, skip control-char scanning and EscapedPath().
			if r.URL.RawPath == "" {
				hasSlash := rawPath[len(rawPath)-1] == '/'
				if (cfg.Mode == AddTrailingSlash && hasSlash) || (cfg.Mode == StripTrailingSlash && !hasSlash) {
					next.ServeHTTP(w, r)
					return
				}
			}
			if strings.HasPrefix(rawPath, "//") || strings.Contains(rawPath, "\\") || hasControlChars(rawPath) {
				next.ServeHTTP(w, r)
				return
			}
			for _, prefix := range prefixes {
				if strings.HasPrefix(rawPath, prefix) {
					next.ServeHTTP(w, r)
					return
				}
			}

			escaped := r.URL.EscapedPath()
			if escaped == "" || escaped == "/" || strings.HasPrefix(escaped, "//") {
				next.ServeHTTP(w, r)
				return
			}

			var newPath string
			switch cfg.Mode {
			case AddTrailingSlash:
				if strings.HasSuffix(escaped, "/") {
					next.ServeHTTP(w, r)
					return
				}
				if cfg.SkipExtensions && hasFileExtension(rawPath) {
					next.ServeHTTP(w, r)
					return
				}
				newPath = escaped + "/"
			case StripTrailingSlash:
				if !strings.HasSuffix(escaped, "/") {
					next.ServeHTTP(w, r)
					return
				}
				trimmed := strings.TrimRight(escaped, "/")
				if trimmed == "" {
					next.ServeHTTP(w, r)
					return
				}
				newPath = trimmed
			}

			// Guard against protocol-relative ("//evil.test"), backslash, and
			// control-character open redirects.
			if !response.LocalPath(newPath) || hasControlChars(r.URL.RawQuery) {
				next.ServeHTTP(w, r)
				return
			}

			target := newPath
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, status)
		})
	}, nil
}

func hasFileExtension(p string) bool {
	base := path.Base(p)
	dot := strings.LastIndexByte(base, '.')
	return dot > 0 && dot < len(base)-1
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x80 {
			if b < 0x20 || b == 0x7f {
				return true
			}
			continue
		}
		for _, c := range s[i:] {
			if c < 0x20 || c == 0x7f || c == 0x85 || c == 0x2028 || c == 0x2029 {
				return true
			}
		}
		return false
	}
	return false
}
