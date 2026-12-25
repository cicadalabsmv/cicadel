package settings

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	s := Defaults()
	s.Debug = true
	s.DatabaseURL = "secret"
	s, e := LoadWith(s, func(k string) (string, bool) {
		v, ok := map[string]string{"CICADEL_DEBUG": "false", "CICADEL_ALLOWED_HOSTS": "example.com"}[k]
		return v, ok
	})
	if e != nil || s.Debug || s.DatabaseURL != "secret" {
		t.Fatalf("load failed: %v", e)
	}
	_, e = LoadWith(s, func(k string) (string, bool) { return "secret", k == "CICADEL_DEBUG" })
	if e == nil || strings.Contains(e.Error(), "secret") {
		t.Fatal("invalid override must fail without revealing value")
	}
}
func TestProduction(t *testing.T) {
	s := Defaults()
	if s.Validate() == nil {
		t.Fatal("missing allowed hosts accepted")
	}
	s.AllowedHosts = []string{"example.com"}
	s.SecureCookies = false
	if s.Validate() == nil {
		t.Fatal("insecure production cookies accepted")
	}
}

func FuzzSettings(f *testing.F) {
	f.Add("true", "localhost")
	f.Fuzz(func(t *testing.T, debug, hosts string) {
		s := Defaults()
		_, _ = LoadWith(s, func(k string) (string, bool) {
			switch k {
			case "CICADEL_DEBUG":
				return debug, true
			case "CICADEL_ALLOWED_HOSTS":
				return hosts, true
			}
			return "", false
		})
	})
}

func TestDatabaseDefaults(t *testing.T) {
	s := Defaults()
	cfg := s.DatabaseConfigs()["default"]
	if cfg.MaxOpenConns != 25 || cfg.MaxIdleConns != 25 || cfg.ConnMaxIdleTime != 5*time.Minute || !cfg.SkipDefaultTransaction {
		t.Fatal("unexpected default database pool or transaction settings")
	}
}

func TestOperationalOverrides(t *testing.T) {
	base := Defaults()
	base.Debug = true
	base.AllowedHosts = []string{"localhost"}
	values := map[string]string{
		"CICADEL_READ_TIMEOUT": "2s", "CICADEL_WRITE_TIMEOUT": "3s",
		"CICADEL_IDLE_TIMEOUT": "4s", "CICADEL_SHUTDOWN_TIMEOUT": "5s",
		"CICADEL_CONN_MAX_LIFETIME": "6s", "CICADEL_MAX_OPEN_CONNS": "20",
		"CICADEL_MAX_IDLE_CONNS": "8", "CICADEL_MAX_BODY_BYTES": "2048",
		"CICADEL_CONN_MAX_IDLE_TIME": "0", "CICADEL_SKIP_DEFAULT_TRANSACTION": "false",
	}
	got, err := LoadWith(base, func(k string) (string, bool) { v, ok := values[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if got.ReadTimeout.Seconds() != 2 || got.WriteTimeout.Seconds() != 3 || got.IdleTimeout.Seconds() != 4 || got.ShutdownTimeout.Seconds() != 5 || got.ConnMaxLifetime.Seconds() != 6 || got.MaxOpenConns != 20 || got.MaxIdleConns != 8 || got.MaxBodyBytes != 2048 {
		t.Fatalf("unexpected limits: %+v", got)
	}
	if cfg := got.DatabaseConfigs()["default"]; cfg.ConnMaxIdleTime != 0 || cfg.SkipDefaultTransaction {
		t.Fatal("database overrides did not disable idle expiry and restore implicit transactions")
	}
	got.AllowedHosts[0] = "changed"
	if base.AllowedHosts[0] != "localhost" {
		t.Fatal("load aliases project hosts")
	}
	for key := range values {
		t.Run(key, func(t *testing.T) {
			_, err := LoadWith(base, func(k string) (string, bool) { return "secret-value", k == key })
			if err == nil || strings.Contains(err.Error(), "secret-value") || !strings.Contains(err.Error(), key) {
				t.Fatalf("unsafe diagnostic: %v", err)
			}
		})
	}
	if _, err := LoadWith(base, nil); err == nil {
		t.Fatal("nil lookup accepted")
	}
}

func TestSecretSafeFormatting(t *testing.T) {
	s := Defaults()
	s.DatabaseURL = "postgres://secret-user:secret-password@localhost/private"
	for _, format := range []string{"%v", "%+v", "%#v"} {
		got := fmt.Sprintf(format, s)
		if strings.Contains(got, "secret-") || strings.Contains(got, "private") || !strings.Contains(got, "[REDACTED]") {
			t.Fatal(got)
		}
	}
	if strings.Contains(s.LogValue().String(), "secret-") {
		t.Fatal("structured log leaked URL")
	}
}

func TestStaticURL(t *testing.T) {
	base := Defaults()
	base.AllowedHosts = []string{"example.com"}
	if base.StaticURL != "/static/" {
		t.Fatal(base.StaticURL)
	}
	lookup := func(value string) func(string) (string, bool) {
		return func(k string) (string, bool) {
			if k == "CICADEL_STATIC_URL" {
				return value, true
			}
			return "", false
		}
	}
	for value, ok := range map[string]bool{"/assets/": true, "https://cdn.example.com/static/": true, "http://cdn.example.com/static/": false, "/": false, "assets/": false, "https://cdn.example.com/x?y=1/": false} {
		s, err := LoadWith(base, lookup(value))
		if (err == nil) != ok || (ok && s.StaticURL != value) {
			t.Fatalf("%q: %v", value, err)
		}
	}
	debug := base
	debug.Debug = true
	if _, err := LoadWith(debug, lookup("http://localhost:9000/static/")); err != nil {
		t.Fatal(err)
	}
	empty := base
	empty.StaticURL = ""
	if err := empty.Validate(); err != nil {
		t.Fatal(err)
	}
}

func FuzzStaticURL(f *testing.F) {
	for _, seed := range []string{"/static/", "https://cdn.example.com/", "//x/", "/a/../"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		s := Defaults()
		s.Debug = true
		s.StaticURL = value
		if s.Validate() == nil && value != "" && value[len(value)-1] != '/' {
			t.Fatalf("accepted %q", value)
		}
	})
}

func TestSecuritySettings(t *testing.T) {
	env := map[string]string{"CICADEL_DEBUG": "true", "CICADEL_HSTS_SECONDS": "60", "CICADEL_SECURE_REDIRECT": "true", "CICADEL_TRUSTED_PROXIES": "10.0.0.0/8, 192.0.2.1,::ffff:192.0.2.2", "CICADEL_CONTENT_SECURITY_POLICY": "default-src 'self'"}
	s, err := LoadWith(Defaults(), func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil || s.HSTSSeconds != 60 || !s.SecureRedirect || len(s.TrustedProxies) != 3 || s.ContentSecurityPolicy != "default-src 'self'" {
		t.Fatalf("%+v %v", s, err)
	}
	p, err := s.Proxies()
	if err != nil || p[1].String() != "192.0.2.1/32" || p[2].String() != "192.0.2.2/32" {
		t.Fatalf("%v %v", p, err)
	}
	for _, bad := range []func(*Settings){
		func(s *Settings) { s.HSTSSeconds = -1 },
		func(s *Settings) { s.TrustedProxies = []string{"proxy.local"} },
		func(s *Settings) { s.TrustedProxies = []string{"fe80::1%eth0"} },
		func(s *Settings) { s.ContentSecurityPolicy = "a\r\nX-Evil: 1" },
	} {
		c := s
		bad(&c)
		if c.Validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestLoadOfflineRelaxesHTTPGuardsOnly(t *testing.T) {
	empty := func(string) (string, bool) { return "", false }

	// Normal Load strictly fails closed without Debug or AllowedHosts.
	if _, err := LoadWith(Defaults(), empty); err == nil {
		t.Fatal("LoadWith accepted missing AllowedHosts in production mode")
	}

	// LoadOffline succeeds with no .env / empty env.
	s, err := LoadOfflineWith(Defaults(), empty)
	if err != nil {
		t.Fatalf("LoadOfflineWith empty env: %v", err)
	}
	if s.Debug || !s.SecureCookies || len(s.AllowedHosts) == 0 {
		t.Fatalf("unexpected offline settings: %+v", s)
	}

	// LoadOffline also tolerates CICADEL_SECURE_COOKIES=false and empty CICADEL_ALLOWED_HOSTS.
	partial := map[string]string{
		"CICADEL_SECURE_COOKIES": "false",
		"CICADEL_ALLOWED_HOSTS":  "",
		"CICADEL_SECRET_KEY":     "",
	}
	if _, err := LoadOfflineWith(Defaults(), func(k string) (string, bool) { v, ok := partial[k]; return v, ok }); err != nil {
		t.Fatalf("LoadOfflineWith partial env: %v", err)
	}

	// Invalid syntax or malformed settings still fail in LoadOfflineWith.
	badBool := map[string]string{"CICADEL_DEBUG": "notabool"}
	if _, err := LoadOfflineWith(Defaults(), func(k string) (string, bool) { v, ok := badBool[k]; return v, ok }); err == nil {
		t.Fatal("LoadOfflineWith accepted invalid CICADEL_DEBUG")
	}
	badKey := map[string]string{"CICADEL_SECRET_KEY": "too-short"}
	if _, err := LoadOfflineWith(Defaults(), func(k string) (string, bool) { v, ok := badKey[k]; return v, ok }); err == nil {
		t.Fatal("LoadOfflineWith accepted invalid CICADEL_SECRET_KEY")
	}
}

func TestSQLiteLocations(t *testing.T) {
	for _, raw := range []string{":memory:", "file:test.db", "sqlite://app.db"} {
		s := Defaults()
		s.Debug = true
		s.DatabaseURL = raw
		alias := s.DatabaseConfigs()["default"]
		s.Databases = map[string]DatabaseAlias{"reports": alias}
		if err := s.Validate(); err != nil || !IsSQLiteURL(alias.URL) {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

func TestDebugLocalDevDefaults(t *testing.T) {
	// CICADEL_DEBUG=true alone yields local-dev defaults for SecureCookies and AllowedHosts.
	s, err := LoadWith(Defaults(), func(k string) (string, bool) {
		if k == "CICADEL_DEBUG" {
			return "true", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("CICADEL_DEBUG=true failed: %v", err)
	}
	if !s.Debug {
		t.Fatal("expected Debug=true")
	}
	if s.SecureCookies {
		t.Fatal("expected SecureCookies=false when CICADEL_DEBUG=true and CICADEL_SECURE_COOKIES is unset")
	}
	if len(s.AllowedHosts) != 0 {
		t.Fatalf("expected empty AllowedHosts in debug mode when unset, got: %v", s.AllowedHosts)
	}

	// Explicit overrides in debug mode are respected.
	s, err = LoadWith(Defaults(), func(k string) (string, bool) {
		v, ok := map[string]string{
			"CICADEL_DEBUG":          "true",
			"CICADEL_SECURE_COOKIES": "true",
			"CICADEL_ALLOWED_HOSTS":  "dev.local",
		}[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("debug with explicit overrides failed: %v", err)
	}
	if !s.SecureCookies || len(s.AllowedHosts) != 1 || s.AllowedHosts[0] != "dev.local" {
		t.Fatalf("explicit debug overrides not respected: SecureCookies=%v AllowedHosts=%v", s.SecureCookies, s.AllowedHosts)
	}

	// Production remains strictly fail-closed and includes local-dev hint.
	_, err = LoadWith(Defaults(), func(string) (string, bool) { return "", false })
	if err == nil || !strings.Contains(err.Error(), "production requires secure cookies and explicit allowed hosts") || !strings.Contains(err.Error(), "CICADEL_DEBUG=true") {
		t.Fatalf("unexpected production error: %v", err)
	}

	// CICADEL_ADDR and CICADEL_DATABASE_URL work as fallbacks; CICADEL_ADDRESS and DATABASE_URL take precedence.
	s, err = LoadWith(Defaults(), func(k string) (string, bool) {
		v, ok := map[string]string{
			"CICADEL_DEBUG":        "true",
			"CICADEL_ADDR":         "127.0.0.1:8101",
			"CICADEL_DATABASE_URL": "sqlite://fallback.db",
		}[k]
		return v, ok
	})
	if err != nil || s.Address != "127.0.0.1:8101" || s.DatabaseURL != "sqlite://fallback.db" {
		t.Fatalf("fallback env vars failed: addr=%q db=%q err=%v", s.Address, s.DatabaseURL, err)
	}
	s, err = LoadWith(Defaults(), func(k string) (string, bool) {
		v, ok := map[string]string{
			"CICADEL_DEBUG":        "true",
			"CICADEL_ADDR":         "127.0.0.1:8101",
			"CICADEL_ADDRESS":      "127.0.0.1:8102",
			"CICADEL_DATABASE_URL": "sqlite://fallback.db",
			"DATABASE_URL":         "sqlite://primary.db",
		}[k]
		return v, ok
	})
	if err != nil || s.Address != "127.0.0.1:8102" || s.DatabaseURL != "sqlite://primary.db" {
		t.Fatalf("primary env var precedence failed: addr=%q db=%q err=%v", s.Address, s.DatabaseURL, err)
	}
}
