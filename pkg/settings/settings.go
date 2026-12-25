// Package settings loads explicit, typed application configuration.
package settings

import (
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Settings struct {
	Debug       bool
	Address     string
	DatabaseURL string
	// Databases declares additional PostgreSQL connections. The default alias
	// uses DatabaseURL and the pool limits below unless explicitly overridden.
	Databases map[string]DatabaseAlias
	// AccountsDatabaseAlias places account and browser-session tables together.
	// Empty selects default.
	AccountsDatabaseAlias                                   string
	AllowedHosts                                            []string
	SecureCookies                                           bool
	MaxBodyBytes                                            int64
	ReadTimeout, WriteTimeout, IdleTimeout, ShutdownTimeout time.Duration
	MaxOpenConns, MaxIdleConns                              int
	ConnMaxLifetime                                         time.Duration
	// ConnMaxIdleTime closes idle PostgreSQL connections after this duration
	// (0 disables idle-time expiry). Load from CICADEL_CONN_MAX_IDLE_TIME.
	ConnMaxIdleTime time.Duration
	// SkipDefaultTransaction defaults to true. Use database.Atomic for writes
	// involving multiple statements, hooks or associations. Set
	// CICADEL_SKIP_DEFAULT_TRANSACTION=false to restore GORM's wrapper.
	SkipDefaultTransaction bool
	// StaticURL prefixes app-owned static files. A local path ("/static/") is
	// served by the application; an absolute https URL points at a CDN or proxy
	// serving collectstatic output. Empty means static.DefaultURL.
	StaticURL string
	// HSTSSeconds is the Strict-Transport-Security max-age sent on HTTPS
	// responses when Debug is off. Zero sends no header. Generated projects
	// use one year.
	HSTSSeconds int
	// SecureRedirect permanently redirects plain-HTTP requests to HTTPS when
	// Debug is off.
	SecureRedirect bool
	// TrustedProxies lists the IP addresses or CIDR prefixes of reverse
	// proxies whose X-Forwarded-For and X-Forwarded-Proto headers are honored.
	// Requests from any other address cannot claim HTTPS or a client IP.
	TrustedProxies []string
	// ContentSecurityPolicy is sent on every response that does not set its
	// own. Empty sends none. Generated projects use
	// DefaultContentSecurityPolicy.
	ContentSecurityPolicy string
	// FrameSources lists the origins (https://host[:port]) that ui.Embed may
	// frame, such as "https://www.youtube-nocookie.com". They are added to the
	// policy as frame-src; ContentSecurityPolicy must not set frame-src too.
	// CICADEL_FRAME_SOURCES overrides them with a comma-separated list.
	FrameSources []string
	// StyleAttributes lets browsers apply style attributes, which components
	// emit only from validated ui.Style values, by adding
	// style-src-attr 'unsafe-inline' to the policy. Style elements and
	// stylesheets stay restricted.
	StyleAttributes bool
	// SecretKey signs tokens issued through the signing package. Load it from
	// CICADEL_SECRET_KEY; never commit it or print it. Empty disables signing.
	// Generate one with `cicadel secretkey`.
	SecretKey string
	// SecretKeyFallbacks are previous secret keys that still verify tokens
	// during a rotation. New tokens are always signed with SecretKey.
	SecretKeyFallbacks []string
	// CacheURL selects the backend Application.Cache returns. Empty uses a
	// process-local memory backend; redis:// or rediss:// selects the shared
	// Redis backend in cache/redis. Load it from CICADEL_CACHE_URL.
	CacheURL string
	// CSRFTrustedOrigins lists additional cross-origin browser origins permitted
	// by security.Sessions.CSRFWithOptions, such as "https://app.example.com" or
	// "https://*.example.com". Load from CICADEL_CSRF_TRUSTED_ORIGINS.
	CSRFTrustedOrigins []string
	// lookup is the environment Load or LoadWith read; nil for Defaults.
	lookup func(string) (string, bool)
}

// DatabaseAlias configures one named PostgreSQL connection. Named aliases
// use their own settings, including explicit zero idle time and false
// SkipDefaultTransaction. Copy s.DatabaseConfigs()["default"] to inherit them.
type DatabaseAlias struct {
	URL                        string
	MaxOpenConns, MaxIdleConns int
	ConnMaxLifetime            time.Duration
	ConnMaxIdleTime            time.Duration
	SkipDefaultTransaction     bool
}

// DatabaseConfigs returns independent configurations, including default.
func (s Settings) DatabaseConfigs() map[string]DatabaseAlias {
	result := map[string]DatabaseAlias{"default": {URL: s.DatabaseURL, MaxOpenConns: s.MaxOpenConns, MaxIdleConns: s.MaxIdleConns, ConnMaxLifetime: s.ConnMaxLifetime, ConnMaxIdleTime: s.ConnMaxIdleTime, SkipDefaultTransaction: s.SkipDefaultTransaction}}
	for name, config := range s.Databases {
		result[name] = config
	}
	return result
}

// DefaultContentSecurityPolicy allows only same-origin scripts, styles,
// images, fonts and connections, and forbids plugins, framing and foreign
// form targets. Add a static CDN origin when StaticURL is remote.
const DefaultContentSecurityPolicy = "default-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// HSTSYear is the recommended HSTSSeconds value.
const HSTSYear = 365 * 24 * 60 * 60

func Defaults() Settings {
	return Settings{
		Address: "127.0.0.1:8000", SecureCookies: true, MaxBodyBytes: 1 << 20,
		ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 60 * time.Second, ShutdownTimeout: 10 * time.Second,
		MaxOpenConns: 25, MaxIdleConns: 25,
		ConnMaxLifetime: 30 * time.Minute, ConnMaxIdleTime: 5 * time.Minute,
		SkipDefaultTransaction: true,
		StaticURL:              static.DefaultURL,
	}
}

// Load applies environment overrides to project settings. It never prints values.
func Load(s Settings) (Settings, error) { return LoadWith(s, os.LookupEnv) }

// LoadOffline loads settings like Load, relaxing production HTTP guards
// (SecureCookies and AllowedHosts) when unset or disabled so offline schema
// and introspection commands (makemigrations, sqlmigrate, models, apps,
// routes, describe, findstatic, openapi, check --skip-db) work in a fresh
// project before .env is created. Never use LoadOffline for online runtime
// commands (runserver, worker, migrate, check --deploy).
func LoadOffline(s Settings) (Settings, error) { return LoadOfflineWith(s, os.LookupEnv) }

// LoadOfflineWith loads settings from lookup with offline HTTP guard relaxation.
func LoadOfflineWith(s Settings, lookup func(string) (string, bool)) (Settings, error) {
	s, err := loadEnv(s, lookup)
	if err != nil {
		return s, err
	}
	if !s.Debug {
		if !s.SecureCookies {
			s.SecureCookies = true
		}
		if len(s.AllowedHosts) == 0 || (len(s.AllowedHosts) == 1 && s.AllowedHosts[0] == "") {
			s.AllowedHosts = []string{"localhost"}
		}
	}
	return s, s.Validate()
}

func LoadWith(s Settings, lookup func(string) (string, bool)) (Settings, error) {
	s, err := loadEnv(s, lookup)
	if err != nil {
		return s, err
	}
	return s, s.Validate()
}

func loadEnv(s Settings, lookup func(string) (string, bool)) (Settings, error) {
	// Own slice storage so test overrides cannot mutate project configuration.
	s.AllowedHosts = append([]string(nil), s.AllowedHosts...)
	s.TrustedProxies = append([]string(nil), s.TrustedProxies...)
	s.SecretKeyFallbacks = append([]string(nil), s.SecretKeyFallbacks...)
	s.FrameSources = append([]string(nil), s.FrameSources...)
	s.CSRFTrustedOrigins = append([]string(nil), s.CSRFTrustedOrigins...)
	if s.Databases != nil {
		aliases := make(map[string]DatabaseAlias, len(s.Databases))
		for name, config := range s.Databases {
			aliases[name] = config
		}
		s.Databases = aliases
	}
	if lookup == nil {
		return s, fmt.Errorf("environment lookup is required")
	}
	s.lookup = lookup
	for _, field := range []struct {
		key string
		dst *time.Duration
	}{
		{"CICADEL_READ_TIMEOUT", &s.ReadTimeout},
		{"CICADEL_WRITE_TIMEOUT", &s.WriteTimeout},
		{"CICADEL_IDLE_TIMEOUT", &s.IdleTimeout},
		{"CICADEL_SHUTDOWN_TIMEOUT", &s.ShutdownTimeout},
		{"CICADEL_CONN_MAX_LIFETIME", &s.ConnMaxLifetime},
		{"CICADEL_CONN_MAX_IDLE_TIME", &s.ConnMaxIdleTime},
	} {
		if value, ok := lookup(field.key); ok {
			parsed, err := time.ParseDuration(value)
			if err != nil {
				return s, fmt.Errorf("%s must be a duration", field.key)
			}
			*field.dst = parsed
		}
	}
	for _, field := range []struct {
		key string
		dst *int
	}{
		{"CICADEL_MAX_OPEN_CONNS", &s.MaxOpenConns},
		{"CICADEL_MAX_IDLE_CONNS", &s.MaxIdleConns},
		{"CICADEL_HSTS_SECONDS", &s.HSTSSeconds},
	} {
		if value, ok := lookup(field.key); ok {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				return s, fmt.Errorf("%s must be an integer", field.key)
			}
			*field.dst = parsed
		}
	}
	if value, ok := lookup("CICADEL_MAX_BODY_BYTES"); ok {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return s, fmt.Errorf("CICADEL_MAX_BODY_BYTES must be an integer")
		}
		s.MaxBodyBytes = parsed
	}
	for _, field := range []struct {
		key string
		dst *string
	}{{"CICADEL_ADDR", &s.Address}, {"CICADEL_ADDRESS", &s.Address}, {"CICADEL_DATABASE_URL", &s.DatabaseURL}, {"DATABASE_URL", &s.DatabaseURL}, {"CICADEL_ACCOUNTS_DATABASE_ALIAS", &s.AccountsDatabaseAlias}, {"CICADEL_STATIC_URL", &s.StaticURL}, {"CICADEL_CONTENT_SECURITY_POLICY", &s.ContentSecurityPolicy}, {"CICADEL_SECRET_KEY", &s.SecretKey}, {"CICADEL_CACHE_URL", &s.CacheURL}} {
		if v, ok := lookup(field.key); ok {
			*field.dst = v
		}
	}
	_, secureCookiesSet := lookup("CICADEL_SECURE_COOKIES")
	for _, field := range []struct {
		key string
		dst *bool
	}{{"CICADEL_DEBUG", &s.Debug}, {"CICADEL_SECURE_COOKIES", &s.SecureCookies}, {"CICADEL_SECURE_REDIRECT", &s.SecureRedirect}, {"CICADEL_STYLE_ATTRIBUTES", &s.StyleAttributes}, {"CICADEL_SKIP_DEFAULT_TRANSACTION", &s.SkipDefaultTransaction}} {
		key, dst := field.key, field.dst
		if v, ok := lookup(key); ok {
			b, e := strconv.ParseBool(v)
			if e != nil {
				return s, fmt.Errorf("%s must be a boolean", key)
			}
			*dst = b
		}
	}
	if v, ok := lookup("CICADEL_ALLOWED_HOSTS"); ok {
		s.AllowedHosts = nil
		for _, h := range strings.Split(v, ",") {
			s.AllowedHosts = append(s.AllowedHosts, strings.TrimSpace(h))
		}
	}
	if s.Debug && !secureCookiesSet {
		s.SecureCookies = false
	}
	if v, ok := lookup("CICADEL_FRAME_SOURCES"); ok {
		s.FrameSources = nil
		for _, o := range strings.Split(v, ",") {
			if o = strings.TrimSpace(o); o != "" {
				s.FrameSources = append(s.FrameSources, o)
			}
		}
	}
	if v, ok := lookup("CICADEL_TRUSTED_PROXIES"); ok {
		s.TrustedProxies = nil
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				s.TrustedProxies = append(s.TrustedProxies, p)
			}
		}
	}
	if v, ok := lookup("CICADEL_SECRET_KEY_FALLBACKS"); ok {
		s.SecretKeyFallbacks = nil
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				s.SecretKeyFallbacks = append(s.SecretKeyFallbacks, k)
			}
		}
	}
	if v, ok := lookup("CICADEL_CSRF_TRUSTED_ORIGINS"); ok {
		s.CSRFTrustedOrigins = nil
		for _, o := range strings.Split(v, ",") {
			if o = strings.TrimSpace(o); o != "" {
				s.CSRFTrustedOrigins = append(s.CSRFTrustedOrigins, o)
			}
		}
	}
	return s, nil
}

// Env returns the environment lookup Load or LoadWith read, so installed
// apps resolve their package settings from the same source. Settings that
// were never loaded (Defaults, apptest.Settings) report every key as unset.
func (s Settings) Env() func(string) (string, bool) {
	if s.lookup == nil {
		return func(string) (string, bool) { return "", false }
	}
	return s.lookup
}

// SigningKeys returns the secret keys in the form the signing package uses.
func (s Settings) SigningKeys() signing.Keys {
	return signing.Keys{Current: s.SecretKey, Fallbacks: append([]string(nil), s.SecretKeyFallbacks...)}
}

// Proxies parses TrustedProxies. Single addresses become full-length prefixes.
func (s Settings) Proxies() ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(s.TrustedProxies))
	for _, p := range s.TrustedProxies {
		if prefix, err := netip.ParsePrefix(p); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(p)
		if err != nil || addr.Zone() != "" {
			return nil, fmt.Errorf("trusted proxies must be IP addresses or CIDR prefixes")
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}
func (s Settings) Validate() error {
	if _, _, e := net.SplitHostPort(s.Address); e != nil {
		return fmt.Errorf("address must be host:port")
	}
	if s.MaxBodyBytes <= 0 || s.ReadTimeout <= 0 || s.WriteTimeout <= 0 || s.IdleTimeout <= 0 || s.ShutdownTimeout <= 0 {
		return fmt.Errorf("request limits and timeouts must be positive")
	}
	if s.MaxOpenConns < 1 || s.MaxIdleConns < 0 || s.MaxIdleConns > s.MaxOpenConns || s.ConnMaxLifetime <= 0 || s.ConnMaxIdleTime < 0 {
		return fmt.Errorf("invalid database pool limits")
	}
	for name, config := range s.Databases {
		if name == "default" {
			return fmt.Errorf("database alias default is configured with DatabaseURL and default pool limits")
		}
		if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" || name[0] < 'a' || name[0] > 'z' {
			return fmt.Errorf("invalid database alias %q", name)
		}
		if config.URL == "" || (!strings.HasPrefix(config.URL, "postgres://") && !strings.HasPrefix(config.URL, "postgresql://") && !IsSQLiteURL(config.URL)) {
			return fmt.Errorf("database alias %q requires a PostgreSQL or SQLite URL", name)
		}
		if config.MaxOpenConns < 1 || config.MaxIdleConns < 0 || config.MaxIdleConns > config.MaxOpenConns || config.ConnMaxLifetime <= 0 || config.ConnMaxIdleTime < 0 {
			return fmt.Errorf("invalid database pool limits for alias %q", name)
		}
	}
	if s.AccountsDatabaseAlias != "" {
		if _, ok := s.DatabaseConfigs()[s.AccountsDatabaseAlias]; !ok {
			return fmt.Errorf("accounts use undeclared database alias %q", s.AccountsDatabaseAlias)
		}
	}
	if !s.Debug && (!s.SecureCookies || len(s.AllowedHosts) == 0) {
		return fmt.Errorf("production requires secure cookies and explicit allowed hosts (for local development set CICADEL_DEBUG=true)")
	}
	if _, local, e := static.ParseURL(s.StaticURL); e != nil {
		return e
	} else if !local && !s.Debug && !strings.HasPrefix(s.StaticURL, "https://") {
		return fmt.Errorf("production static URL must be local or https")
	}
	if s.CacheURL != "" && !strings.HasPrefix(s.CacheURL, "redis://") && !strings.HasPrefix(s.CacheURL, "rediss://") {
		return fmt.Errorf("cache URL must be empty or use redis:// or rediss://")
	}
	if s.HSTSSeconds < 0 {
		return fmt.Errorf("HSTS seconds must not be negative")
	}
	if strings.ContainsAny(s.ContentSecurityPolicy, "\r\n\x00") {
		return fmt.Errorf("content security policy must be a single line")
	}
	if e := s.validatePolicyAdditions(); e != nil {
		return e
	}
	if s.SecretKey != "" || len(s.SecretKeyFallbacks) > 0 {
		if e := s.SigningKeys().Validate(); e != nil {
			return e
		}
	}
	if _, e := s.Proxies(); e != nil {
		return e
	}
	for _, o := range s.CSRFTrustedOrigins {
		if e := security.ValidateTrustedOrigin(o, s.Debug); e != nil {
			return e
		}
	}
	for _, h := range s.AllowedHosts {
		if e := ValidateAllowedHost(h); e != nil {
			return e
		}
	}
	return nil
}

func (s Settings) validatePolicyAdditions() error {
	directives := map[string]bool{}
	for _, d := range strings.Split(s.ContentSecurityPolicy, ";") {
		if f := strings.Fields(d); len(f) > 0 {
			directives[strings.ToLower(f[0])] = true
		}
	}
	if len(s.FrameSources) > 0 && directives["frame-src"] {
		return fmt.Errorf("set frame-src through FrameSources or ContentSecurityPolicy, not both")
	}
	if s.StyleAttributes && directives["style-src-attr"] {
		return fmt.Errorf("set style-src-attr through StyleAttributes or ContentSecurityPolicy, not both")
	}
	for _, o := range s.FrameSources {
		u, e := url.Parse(o)
		if e != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(o, " \t\r\n;,'*") || o != strings.ToLower(o) {
			return fmt.Errorf("frame sources must be lowercase origins such as https://www.youtube-nocookie.com")
		}
		if u.Scheme != "https" && (u.Scheme != "http" || !s.Debug) {
			return fmt.Errorf("frame sources must use https (http is allowed only with Debug)")
		}
	}
	return nil
}

// FrameOrigins returns FrameSources normalized to scheme://host[:port].
func (s Settings) FrameOrigins() []string {
	out := make([]string, 0, len(s.FrameSources))
	for _, o := range s.FrameSources {
		out = append(out, strings.TrimSuffix(o, "/"))
	}
	return out
}

// Policy returns the Content-Security-Policy header value: ContentSecurityPolicy
// plus frame-src for FrameSources and style-src-attr for StyleAttributes. It
// is empty when ContentSecurityPolicy is empty.
func (s Settings) Policy() string {
	policy := s.ContentSecurityPolicy
	if strings.TrimSpace(policy) == "" || (len(s.FrameSources) == 0 && !s.StyleAttributes) {
		return policy
	}
	policy = strings.TrimRight(policy, "; \t")
	if len(s.FrameSources) > 0 {
		policy += "; frame-src " + strings.Join(s.FrameOrigins(), " ")
	}
	if s.StyleAttributes {
		policy += "; style-src-attr 'unsafe-inline'"
	}
	return policy
}

// IsSQLiteURL recognizes Cicadel SQLite locations without treating arbitrary
// filenames or malformed PostgreSQL DSNs as local databases.
func IsSQLiteURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	return raw == ":memory:" || strings.HasPrefix(raw, "sqlite://") || strings.HasPrefix(raw, "file:")
}
