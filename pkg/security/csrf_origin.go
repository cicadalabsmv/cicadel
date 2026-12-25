package security

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// CSRFOptions configures Sessions.CSRFWithOptions.
type CSRFOptions struct {
	// TrustedOrigins lists cross-origin browser origins permitted to submit
	// state-changing requests (alongside a valid session CSRF token), such as
	// "https://app.example.com" or wildcard subdomains "https://*.example.com".
	// Same-origin requests always match the request's own scheme and host.
	// When nil, Sessions.CSRFWithOptions uses SessionOptions.CSRFTrustedOrigins;
	// pass a non-nil empty slice ([]string{}) to disable trusted cross-origin
	// origins for a specific middleware instance.
	TrustedOrigins []string
	// FailureHandler overrides the default 403 plain-text CSRFFailureMessage
	// response when CSRF validation fails.
	FailureHandler http.HandlerFunc
	// Exempt optionally skips CSRF verification for requests authenticated by
	// another mechanism (for example HMAC-signed webhooks). Never return true
	// for cookie-authenticated browser endpoints.
	Exempt func(*http.Request) bool
}

// ValidateTrustedOrigin validates a CSRF trusted-origin pattern such as
// "https://app.example.com", "https://*.example.com", or (when allowHTTP is
// true, e.g. in development) "http://localhost:8000". Wildcards are permitted
// only as a single leftmost subdomain label ("*.domain").
func ValidateTrustedOrigin(raw string, allowHTTP bool) error {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\x00;,'\"") || raw != strings.ToLower(raw) {
		return fmt.Errorf("CSRF trusted origin must be a lowercase origin such as https://example.com")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("CSRF trusted origin must be scheme://host[:port] without path, query or credentials")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !allowHTTP) {
		return fmt.Errorf("CSRF trusted origin must use https (http is allowed only with Debug)")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("CSRF trusted origin requires a host")
	}
	if strings.Contains(host, "*") {
		if !strings.HasPrefix(host, "*.") || strings.Contains(host[2:], "*") || len(host) <= 3 || strings.HasPrefix(host[2:], ".") || strings.HasSuffix(host, ".") {
			return fmt.Errorf("CSRF trusted origin wildcard must be a leftmost subdomain such as https://*.example.com")
		}
		if net.ParseIP(host[2:]) != nil {
			return fmt.Errorf("CSRF trusted origin wildcard cannot target an IP address")
		}
	}
	if strings.HasSuffix(raw, "/") {
		return fmt.Errorf("CSRF trusted origin must not end with /")
	}
	return nil
}

type compiledOrigin struct {
	scheme   string
	host     string
	port     string
	suffix   string // ".example.com" when wildcard
	wildcard bool
}

func compileTrustedOrigins(patterns []string) []compiledOrigin {
	if len(patterns) == 0 {
		return nil
	}
	out := make([]compiledOrigin, 0, len(patterns))
	for _, pattern := range patterns {
		if err := ValidateTrustedOrigin(pattern, true); err != nil {
			continue
		}
		u, err := url.Parse(pattern)
		if err != nil {
			continue
		}
		pScheme := strings.ToLower(u.Scheme)
		pHost, pPort, err := normalizeHostPort(pScheme, u.Host)
		if err != nil {
			continue
		}
		co := compiledOrigin{
			scheme: pScheme,
			host:   pHost,
			port:   pPort,
		}
		if strings.HasPrefix(pHost, "*.") {
			co.wildcard = true
			co.suffix = pHost[1:]
		}
		out = append(out, co)
	}
	return out
}

// verifyOriginAndFetchSite enforces browser origin and Fetch Metadata
// defense-in-depth on state-changing requests.
func verifyOriginAndFetchSite(r *http.Request, trusted []compiledOrigin) bool {
	originHeader := strings.TrimSpace(r.Header.Get("Origin"))
	fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))

	var (
		oScheme, oHost, oPort string
		matchesReq            bool
		matchesTrusted        bool
		checkedTrusted        bool
	)
	if originHeader != "" {
		if strings.EqualFold(originHeader, "null") {
			return false
		}
		var ok bool
		oScheme, oHost, oPort, ok = parseConcreteOrigin(originHeader)
		if !ok {
			return false
		}
		matchesReq = originTupleMatchesRequest(r, oScheme, oHost, oPort)
		if !matchesReq {
			matchesTrusted = originTupleMatchesTrusted(oScheme, oHost, oPort, trusted)
			checkedTrusted = true
			if !matchesTrusted {
				return false
			}
		}
	}

	switch fetchSite {
	case "", "same-origin", "none":
		return true
	case "same-site":
		if originHeader == "" {
			return false
		}
		return matchesReq || matchesTrusted
	case "cross-site":
		if originHeader == "" {
			return false
		}
		if !checkedTrusted {
			matchesTrusted = originTupleMatchesTrusted(oScheme, oHost, oPort, trusted)
		}
		return matchesTrusted
	default:
		// Unknown Sec-Fetch-Site value fails closed.
		return false
	}
}

func requestOrigin(r *http.Request) (scheme, host, port string, ok bool) {
	if r.Host == "" {
		return "", "", "", false
	}
	scheme = "http"
	if IsHTTPS(r) {
		scheme = "https"
	}
	h, p, err := normalizeHostPort(scheme, r.Host)
	if err != nil {
		return "", "", "", false
	}
	return scheme, h, p, true
}

func parseConcreteOrigin(raw string) (scheme, host, port string, ok bool) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\x00*") {
		return "", "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", false
	}
	h, p, err := normalizeHostPort(strings.ToLower(u.Scheme), u.Host)
	if err != nil {
		return "", "", "", false
	}
	return strings.ToLower(u.Scheme), h, p, true
}

func normalizeHostPort(scheme, hostport string) (host, port string, err error) {
	if strings.Contains(hostport, ":") {
		h, p, splitErr := net.SplitHostPort(hostport)
		if splitErr == nil {
			host = strings.ToLower(h)
			port = p
		} else {
			// Bare IPv6 literal without port?
			if ip := net.ParseIP(strings.Trim(hostport, "[]")); ip != nil {
				host = strings.ToLower(ip.String())
			} else {
				return "", "", splitErr
			}
		}
	} else {
		host = strings.ToLower(hostport)
	}
	if host == "" {
		return "", "", fmt.Errorf("empty host")
	}
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return host, port, nil
}

func originTupleMatchesRequest(r *http.Request, oScheme, oHost, oPort string) bool {
	reqScheme, reqHost, reqPort, ok := requestOrigin(r)
	if !ok {
		return false
	}
	return reqScheme == oScheme && reqHost == oHost && reqPort == oPort
}

func originTupleMatchesTrusted(oScheme, oHost, oPort string, trusted []compiledOrigin) bool {
	for i := range trusted {
		p := &trusted[i]
		if p.scheme != oScheme || p.port != oPort {
			continue
		}
		if p.wildcard {
			if strings.HasSuffix(oHost, p.suffix) && len(oHost) > len(p.suffix) {
				return true
			}
			continue
		}
		if p.host == oHost {
			return true
		}
	}
	return false
}
