package security

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ValidateFormActionOrigin validates a single CSP form-action origin such as
// "https://checkout.stripe.com" or "http://localhost:3000" (or the literal
// keyword "'self'"). It rejects non-HTTP(S) schemes, paths, queries, fragments,
// credentials, wildcards, whitespace, semicolons, quotes, and control
// characters so untrusted input can never inject CSP directives.
func ValidateFormActionOrigin(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("security: form-action origin must not be empty")
	}
	if hasForbiddenCSPChars(raw) {
		return "", fmt.Errorf("security: form-action origin %q contains forbidden characters", raw)
	}
	if raw == "'self'" {
		return "'self'", nil
	}
	if strings.ContainsAny(raw, "'\"*,") {
		return "", fmt.Errorf("security: form-action origin %q must be an explicit https:// or http:// origin", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("security: invalid form-action origin %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("security: form-action origin %q must use https or http scheme", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("security: form-action origin %q must not contain credentials", raw)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("security: form-action origin %q must be scheme://host[:port] without path, query, or fragment", raw)
	}
	hostPort, err := canonicalOriginHostPort(u)
	if err != nil {
		return "", fmt.Errorf("security: invalid form-action origin %q: %w", raw, err)
	}
	return scheme + "://" + hostPort, nil
}

// UpdateCSPFormAction returns policy with only its form-action directive
// updated to "'self'" plus the validated origins, preserving every other CSP
// directive intact and in order. If policy does not contain a form-action
// directive, one is appended. All origins are validated strictly; on any error
// the original policy is not modified.
func UpdateCSPFormAction(policy string, origins ...string) (string, error) {
	if len(origins) == 0 {
		return "", fmt.Errorf("security: at least one form-action origin is required")
	}
	seen := map[string]bool{"'self'": true}
	sources := []string{"'self'"}
	for _, raw := range origins {
		norm, err := ValidateFormActionOrigin(raw)
		if err != nil {
			return "", err
		}
		if !seen[norm] {
			seen[norm] = true
			sources = append(sources, norm)
		}
	}
	directive := "form-action " + strings.Join(sources, " ")

	if strings.TrimSpace(policy) == "" {
		return directive, nil
	}

	rawParts := strings.Split(policy, ";")
	out := make([]string, 0, len(rawParts)+1)
	replaced := false
	for _, part := range rawParts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) > 0 && strings.EqualFold(fields[0], "form-action") {
			if !replaced {
				out = append(out, directive)
				replaced = true
			}
			continue
		}
		out = append(out, trimmed)
	}
	if !replaced {
		out = append(out, directive)
	}
	return strings.Join(out, "; "), nil
}

// SetFormAction updates only the form-action directive in w's
// Content-Security-Policy header to allow "'self'" plus the validated origins,
// preserving all other CSP directives untouched. It fails closed: if w is nil
// or any origin fails validation, w's headers are left unchanged and an error
// is returned.
func SetFormAction(w http.ResponseWriter, origins ...string) error {
	if w == nil {
		return fmt.Errorf("security: response writer is nil")
	}
	updated, err := UpdateCSPFormAction(w.Header().Get("Content-Security-Policy"), origins...)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Security-Policy", updated)
	return nil
}

// AllowFormRedirect permits a browser form POST redirect (302/303/307/308) to
// targetURL under CSP Level 3's form-action directive. For external https:// or
// http:// URLs (such as OAuth consent callbacks, Stripe Checkout, or SAML/SSO
// handoffs), it extracts only the validated scheme://host[:port] origin—never
// leaking path, query, or token parameters into Content-Security-Policy—and
// updates only the form-action directive on w. Same-origin relative paths
// starting with "/" (excluding protocol-relative "//") are already allowed by
// form-action 'self' and leave the header unchanged. Invalid, control-character,
// or non-HTTP(S) URLs fail closed without modifying headers.
func AllowFormRedirect(w http.ResponseWriter, targetURL string) error {
	if w == nil {
		return fmt.Errorf("security: response writer is nil")
	}
	origin, isLocal, err := extractFormRedirectOrigin(targetURL)
	if err != nil {
		return err
	}
	if isLocal {
		return nil
	}
	return SetFormAction(w, origin)
}

// AllowCrossOriginFormAction returns middleware that updates only the
// form-action CSP directive on responses passing through it to include "'self'"
// plus origins. All origins are validated eagerly at construction time; if
// origins is empty or any entry is invalid, the middleware fails closed and
// leaves Content-Security-Policy untouched.
func AllowCrossOriginFormAction(origins ...string) func(http.Handler) http.Handler {
	if len(origins) == 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	validated := make([]string, 0, len(origins))
	for _, raw := range origins {
		norm, err := ValidateFormActionOrigin(raw)
		if err != nil {
			// Fail closed: reject the entire origin list rather than relaxing CSP.
			return func(next http.Handler) http.Handler { return next }
		}
		validated = append(validated, norm)
	}
	return func(next http.Handler) http.Handler {
		if next == nil {
			return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = SetFormAction(w, validated...)
			next.ServeHTTP(w, r)
		})
	}
}

// WithFormAction wraps next so only the response Content-Security-Policy
// form-action directive is expanded to include "'self'" plus origins. Invalid
// or empty origins fail closed and leave Content-Security-Policy untouched.
func WithFormAction(next http.Handler, origins ...string) http.Handler {
	return AllowCrossOriginFormAction(origins...)(next)
}

// WithFormActionFunc wraps an http.HandlerFunc for direct use with urls.Path
// so only the response Content-Security-Policy form-action directive is
// expanded to include "'self'" plus origins.
func WithFormActionFunc(next http.HandlerFunc, origins ...string) http.HandlerFunc {
	if next == nil {
		return nil
	}
	wrapped := AllowCrossOriginFormAction(origins...)(next)
	return wrapped.ServeHTTP
}

func extractFormRedirectOrigin(targetURL string) (origin string, isLocal bool, err error) {
	if targetURL == "" {
		return "", false, fmt.Errorf("security: redirect target URL must not be empty")
	}
	if hasForbiddenCSPChars(targetURL) {
		return "", false, fmt.Errorf("security: redirect target URL contains forbidden characters")
	}
	if strings.HasPrefix(targetURL, "/") {
		if strings.HasPrefix(targetURL, "//") || strings.HasPrefix(targetURL, "/\\") {
			return "", false, fmt.Errorf("security: protocol-relative redirect target %q is not allowed", targetURL)
		}
		return "", true, nil
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", false, fmt.Errorf("security: invalid redirect target URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", false, fmt.Errorf("security: redirect target URL must use https or http scheme (got %q)", u.Scheme)
	}
	if u.User != nil {
		return "", false, fmt.Errorf("security: redirect target URL must not contain credentials")
	}
	hostPort, err := canonicalOriginHostPort(u)
	if err != nil {
		return "", false, fmt.Errorf("security: invalid redirect target URL: %w", err)
	}
	return scheme + "://" + hostPort, false, nil
}

func canonicalOriginHostPort(u *url.URL) (string, error) {
	if u.Host == "" {
		return "", fmt.Errorf("host is required")
	}
	if strings.ContainsAny(u.Host, " \t\r\n\x00;,'\"*\\") {
		return "", fmt.Errorf("host contains forbidden characters")
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", fmt.Errorf("hostname is required")
	}
	if strings.ContainsAny(hostname, " \t\r\n\x00;,'\"*\\") {
		return "", fmt.Errorf("hostname contains forbidden characters")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid port %q", port)
		}
		return net.JoinHostPort(hostname, port), nil
	}
	if strings.Contains(hostname, ":") {
		// Bare IPv6 literal without port.
		if ip := net.ParseIP(hostname); ip == nil {
			return "", fmt.Errorf("invalid IPv6 host %q", hostname)
		}
		return "[" + hostname + "]", nil
	}
	return hostname, nil
}

func hasForbiddenCSPChars(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= 0x1f || b == 0x7f || b == ' ' || b == ';' || b == '\\' {
			return true
		}
	}
	return false
}
