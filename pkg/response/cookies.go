package response

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

// Text writes a plain-text UTF-8 response with X-Content-Type-Options: nosniff.
func Text(w http.ResponseWriter, status int, text string) error {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, err := io.WriteString(w, text)
	return err
}

// NoContent writes a 204 No Content response with no body.
func NoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

func validRedirectStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// RedirectStatus redirects to a local absolute path with an explicit 3xx status
// code (301, 302, 303, 307 or 308). It rejects non-local targets and invalid
// status codes before writing headers.
func RedirectStatus(w http.ResponseWriter, r *http.Request, target string, status int) error {
	if !validRedirectStatus(status) {
		return fmt.Errorf("response: invalid redirect status %d", status)
	}
	if !LocalPath(target) {
		return fmt.Errorf("redirect must be a local absolute path")
	}
	http.Redirect(w, r, target, status)
	return nil
}

// SafeURL reports whether target is either a safe local absolute path (see
// LocalPath) or an https:// URL whose hostname matches an entry in allowedHosts.
// Allowed host entries match exact hostnames (case-insensitively), IP literals,
// or Django-style subdomain patterns starting with a dot (".example.com"
// matches "example.com" and "app.example.com", never "evil-example.com").
// Wildcards ("*"), userinfo, backslashes, whitespace, control characters and
// non-https schemes are rejected.
func SafeURL(target string, allowedHosts []string) bool {
	if LocalPath(target) {
		return true
	}
	if len(allowedHosts) == 0 || target == "" {
		return false
	}
	if !validRedirectText(target) {
		return false
	}
	u, err := url.Parse(target)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	return matchHostPattern(host, allowedHosts)
}

// SafeRedirect redirects to target when SafeURL(target, allowedHosts) passes.
// A zero status defaults to 303 See Other.
func SafeRedirect(w http.ResponseWriter, r *http.Request, target string, allowedHosts []string, status int) error {
	if status == 0 {
		status = http.StatusSeeOther
	}
	if !validRedirectStatus(status) {
		return fmt.Errorf("response: invalid redirect status %d", status)
	}
	if !SafeURL(target, allowedHosts) {
		return fmt.Errorf("response: redirect target is not local or in allowed hosts")
	}
	http.Redirect(w, r, target, status)
	return nil
}

func matchHostPattern(host string, patterns []string) bool {
	normalized := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if normalized == "" {
		return false
	}
	for _, raw := range patterns {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" || strings.ContainsAny(p, "/*\\ \t\r\n") {
			continue
		}
		if strings.HasPrefix(p, ".") {
			suffix := p[1:]
			if suffix == "" || strings.HasPrefix(suffix, ".") || strings.HasSuffix(suffix, ".") || strings.Contains(suffix, "..") {
				continue
			}
			// Do not treat IP literals as wildcard domains.
			if _, err := netip.ParseAddr(suffix); err == nil {
				continue
			}
			if normalized == suffix || strings.HasSuffix(normalized, p) {
				return true
			}
			continue
		}
		if normalized == p {
			return true
		}
	}
	return false
}

// ClientIP returns the client's IP address parsed from r.RemoteAddr (unmapping
// IPv4-mapped IPv6 addresses). When the request arrived through Application's
// TrustedProxies configuration, r.RemoteAddr already holds the validated
// client IP.
func ClientIP(r *http.Request) (netip.Addr, bool) {
	if r == nil || r.RemoteAddr == "" {
		return netip.Addr{}, false
	}
	raw := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// CookieOptions configures SetCookie, ClearCookie and SetSignedCookie.
// Zero values apply secure defaults: Path="/", HttpOnly=true, Secure=true,
// SameSite=http.SameSiteLaxMode.
type CookieOptions struct {
	Path          string
	Domain        string
	MaxAge        time.Duration
	Expires       time.Time
	SameSite      http.SameSite
	AllowJS       bool
	AllowInsecure bool
	Partitioned   bool
}

// SetCookie writes a cookie with secure defaults (HttpOnly, Secure,
// SameSite=Lax, Path="/"). It rejects invalid cookie names, control characters
// in values, and SameSite=None without Secure.
func SetCookie(w http.ResponseWriter, name, value string, opts CookieOptions) error {
	if !validCookieName(name) {
		return fmt.Errorf("response: invalid cookie name")
	}
	if !validCookieValue(value) {
		return fmt.Errorf("response: invalid cookie value")
	}
	c, err := buildCookie(name, value, opts)
	if err != nil {
		return err
	}
	http.SetCookie(w, c)
	return nil
}

// ClearCookie expires cookie name immediately using the same Path, Domain and
// security attributes as opts.
func ClearCookie(w http.ResponseWriter, name string, opts CookieOptions) error {
	if !validCookieName(name) {
		return fmt.Errorf("response: invalid cookie name")
	}
	opts.MaxAge = -time.Second
	opts.Expires = time.Unix(1, 0).UTC()
	c, err := buildCookie(name, "", opts)
	if err != nil {
		return err
	}
	c.MaxAge = -1
	http.SetCookie(w, c)
	return nil
}

func buildCookie(name, value string, opts CookieOptions) (*http.Cookie, error) {
	path := opts.Path
	if path == "" {
		path = "/"
	}
	if strings.ContainsAny(path, "\r\n\x00;") {
		return nil, fmt.Errorf("response: invalid cookie path")
	}
	if strings.ContainsAny(opts.Domain, "\r\n\x00; \t") {
		return nil, fmt.Errorf("response: invalid cookie domain")
	}
	sameSite := opts.SameSite
	if sameSite == 0 {
		sameSite = http.SameSiteLaxMode
	}
	secure := !opts.AllowInsecure
	if sameSite == http.SameSiteNoneMode && !secure {
		return nil, fmt.Errorf("response: SameSite=None cookies require Secure")
	}
	if opts.Partitioned && !secure {
		return nil, fmt.Errorf("response: Partitioned cookies require Secure")
	}
	c := &http.Cookie{
		Name:        name,
		Value:       value,
		Path:        path,
		Domain:      opts.Domain,
		Expires:     opts.Expires,
		Secure:      secure,
		HttpOnly:    !opts.AllowJS,
		SameSite:    sameSite,
		Partitioned: opts.Partitioned,
	}
	if opts.MaxAge > 0 {
		secs := int(opts.MaxAge / time.Second)
		if secs < 1 {
			secs = 1
		}
		c.MaxAge = secs
	} else if opts.MaxAge < 0 {
		c.MaxAge = -1
	}
	// Validate before net/http can silently drop an invalid domain or
	// strip bytes from the path and change the scope of the cookie.
	if err := c.Valid(); err != nil {
		return nil, fmt.Errorf("response: invalid cookie attributes")
	}
	return c, nil
}

// SetSignedCookie signs value using the request's signing keyring
// (signing.For) bound to purpose and the cookie name, then writes it with
// SetCookie's secure defaults. Signed cookies are tamper-evident, not
// encrypted: do not store secrets in value.
func SetSignedCookie(w http.ResponseWriter, r *http.Request, purpose, name, value string, opts CookieOptions) error {
	if !validCookieName(name) {
		return fmt.Errorf("response: invalid cookie name")
	}
	derived, err := cookieSigningPurpose(purpose, name)
	if err != nil {
		return err
	}
	signer, err := signing.For(r.Context(), derived)
	if err != nil {
		return err
	}
	token, err := signer.Sign([]byte(value))
	if err != nil {
		return err
	}
	return SetCookie(w, name, token, opts)
}

// SignedCookie reads and verifies a cookie written by SetSignedCookie,
// enforcing maxAge and supporting secret-key rotation through
// Settings.SecretKeyFallbacks. It returns http.ErrNoCookie when the cookie is
// absent, signing.ErrNoKey when no secret key is configured, and
// signing.ErrInvalid / signing.ErrExpired when verification fails.
func SignedCookie(r *http.Request, purpose, name string, maxAge time.Duration) (string, error) {
	if !validCookieName(name) {
		return "", fmt.Errorf("response: invalid cookie name")
	}
	c, err := r.Cookie(name)
	if err != nil {
		return "", err
	}
	derived, err := cookieSigningPurpose(purpose, name)
	if err != nil {
		return "", err
	}
	signer, err := signing.For(r.Context(), derived)
	if err != nil {
		return "", err
	}
	payload, err := signer.Verify(c.Value, maxAge)
	if err != nil {
		return "", err
	}
	return string(payload), nil
}

func cookieSigningPurpose(purpose, name string) (string, error) {
	if purpose == "" {
		return "", fmt.Errorf("response: signing purpose is required")
	}
	derived := "cookie:" + purpose + ":" + name
	if len(derived) > signing.MaxPurposeLength {
		return "", fmt.Errorf("response: cookie signing purpose exceeds %d bytes", signing.MaxPurposeLength)
	}
	return derived, nil
}

func validCookieName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isTokenChar(name[i]) {
			return false
		}
	}
	return true
}

func validCookieValue(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		// RFC 6265 cookie-octet: US-ASCII characters excluding CTLs, whitespace,
		// DQUOTE, comma, semicolon, and backslash.
		if c <= 0x20 || c >= 0x7f || c == '"' || c == ',' || c == ';' || c == '\\' {
			return false
		}
	}
	return true
}
