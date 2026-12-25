package settings

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// ValidateAllowedHost validates a single Settings.AllowedHosts entry.
//
// Supported forms:
//   - an exact hostname such as "example.com" or "localhost" (matched case-insensitively);
//   - an IPv4 or IPv6 literal such as "127.0.0.1" or "::1";
//   - a Django-style subdomain wildcard starting with a single leading dot,
//     such as ".example.com", which matches "example.com" and any subdomain
//     such as "app.example.com" without matching "evil-example.com".
//
// Bare wildcards ("*", "."), ports, schemes, paths, whitespace, control
// characters and empty labels are rejected.
func ValidateAllowedHost(pattern string) error {
	if pattern == "" || strings.ContainsAny(pattern, "/*\\ \t\r\n\x00") {
		return fmt.Errorf("allowed hosts must be explicit hostnames, .domain patterns or IP addresses")
	}
	if strings.HasPrefix(pattern, ".") {
		suffix := pattern[1:]
		if suffix == "" || strings.HasPrefix(suffix, ".") || strings.HasSuffix(suffix, ".") || strings.Contains(suffix, "..") {
			return fmt.Errorf("allowed host subdomain pattern must be like .example.com")
		}
		if _, err := netip.ParseAddr(suffix); err == nil {
			return fmt.Errorf("allowed host subdomain pattern cannot be an IP address")
		}
		if !validHostname(suffix) {
			return fmt.Errorf("allowed hosts must be explicit hostnames, .domain patterns or IP addresses")
		}
		return nil
	}
	if addr, err := netip.ParseAddr(pattern); err == nil && addr.Zone() == "" {
		return nil
	}
	if !validHostname(pattern) {
		return fmt.Errorf("allowed hosts must be explicit hostnames, .domain patterns or IP addresses")
	}
	return nil
}

// HostMatcher is a precompiled matcher for Settings.AllowedHosts. It is
// immutable and safe for concurrent use without per-request allocations.
type HostMatcher struct {
	exactSlice []string
	exactMap   map[string]struct{}
	suffixes   []string // normalized leading-dot patterns, e.g. ".example.com"
}

// NewHostMatcher compiles valid AllowedHosts entries into a reusable matcher.
func NewHostMatcher(allowed []string) *HostMatcher {
	m := &HostMatcher{}
	var exact []string
	for _, raw := range allowed {
		if ValidateAllowedHost(raw) != nil {
			continue
		}
		p := asciiLower(raw)
		if strings.HasPrefix(p, ".") {
			m.suffixes = append(m.suffixes, p)
		} else {
			exact = append(exact, p)
		}
	}
	if len(exact) > 4 {
		m.exactMap = make(map[string]struct{}, len(exact))
		for _, e := range exact {
			m.exactMap[e] = struct{}{}
		}
	} else {
		m.exactSlice = exact
	}
	return m
}

// Match reports whether requestHost (from r.Host, with optional :port or
// bracketed IPv6 literal) matches any compiled host entry.
func (m *HostMatcher) Match(requestHost string) bool {
	if m == nil {
		return false
	}
	host, ok := normalizeRequestHost(requestHost)
	if !ok {
		return false
	}
	if m.exactMap != nil {
		if _, ok := m.exactMap[host]; ok {
			return true
		}
	} else {
		for _, e := range m.exactSlice {
			if host == e {
				return true
			}
		}
	}
	for _, p := range m.suffixes {
		suffix := p[1:]
		if host == suffix || strings.HasSuffix(host, p) {
			return true
		}
	}
	return false
}

// MatchAllowedHost reports whether requestHost (from r.Host, with optional
// :port or bracketed IPv6 literal) matches any entry in allowed.
func MatchAllowedHost(requestHost string, allowed []string) bool {
	host, ok := normalizeRequestHost(requestHost)
	if !ok {
		return false
	}
	for _, raw := range allowed {
		if ValidateAllowedHost(raw) != nil {
			continue
		}
		p := asciiLower(raw)
		if strings.HasPrefix(p, ".") {
			suffix := p[1:]
			if host == suffix || strings.HasSuffix(host, p) {
				return true
			}
			continue
		}
		if host == p {
			return true
		}
	}
	return false
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

func normalizeRequestHost(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	colonIdx := -1
	colonCount := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '/', '*', '\\', ' ', '\t', '\r', '\n', 0, '@':
			return "", false
		case ':':
			colonCount++
			colonIdx = i
		}
	}
	host := raw
	if raw[0] == '[' {
		if h, _, err := net.SplitHostPort(raw); err == nil {
			host = h
		} else if raw[len(raw)-1] == ']' {
			host = raw[1 : len(raw)-1]
		} else {
			return "", false
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || addr.Zone() != "" {
			return "", false
		}
		return asciiLower(addr.Unmap().String()), true
	}
	if colonCount == 1 {
		port := raw[colonIdx+1:]
		if port == "" {
			return "", false
		}
		for i := 0; i < len(port); i++ {
			if port[i] < '0' || port[i] > '9' {
				return "", false
			}
		}
		host = raw[:colonIdx]
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", false
		}
		if addr.Is4() {
			return host, true
		}
		return asciiLower(addr.Unmap().String()), true
	}
	if !validHostname(host) {
		return "", false
	}
	return asciiLower(host), true
}

func validHostname(h string) bool {
	n := len(h)
	if n == 0 || n > 253 || h[0] == '.' || h[n-1] == '.' {
		return false
	}
	labelStart := 0
	for i := 0; i <= n; i++ {
		if i == n || h[i] == '.' {
			labelLen := i - labelStart
			if labelLen == 0 || labelLen > 63 {
				return false
			}
			if h[labelStart] == '-' || h[i-1] == '-' {
				return false
			}
			labelStart = i + 1
			continue
		}
		c := h[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
