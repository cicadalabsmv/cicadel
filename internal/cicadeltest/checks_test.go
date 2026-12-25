package cicadeltest

import (
	"context"
	"errors"
	"github.com/cicadalabsmv/cicadel"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

func TestStructuredChecks(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	calls := []string{}
	definition := cicadel.SystemCheck{Run: func(context.Context) []cicadel.CheckMessage {
		calls = append(calls, "normal")
		return []cicadel.CheckMessage{{ID: "notice", Severity: cicadel.Warning, Message: "Review configuration.", Hint: "Choose an explicit value."}}
	}}
	apps := []cicadel.App{{Name: "plugin", SystemChecks: map[string]cicadel.SystemCheck{"normal": definition, "deploy": {Deployment: true, Run: func(context.Context) []cicadel.CheckMessage {
		calls = append(calls, "deploy")
		return []cicadel.CheckMessage{{ID: "bad", Severity: cicadel.Error, Message: "Missing production setting."}}
	}}}}}
	a, err := cicadel.New(s, apps)
	if err != nil {
		t.Fatal(err)
	}
	apps[0].SystemChecks["normal"] = cicadel.SystemCheck{}
	descriptors := a.InstalledApps()
	delete(descriptors[0].SystemChecks, "deploy")
	results, err := a.SystemChecks(context.Background(), false)
	if err != nil || len(results) != 1 || results[0].ID != "plugin:normal:notice" || !reflect.DeepEqual(calls, []string{"normal"}) {
		t.Fatal(results, calls, err)
	}
	if err = a.Start(context.Background()); err != nil {
		t.Fatal("warnings blocked startup", err)
	}
	calls = nil
	results, err = a.SystemChecks(context.Background(), true)
	if err != nil || len(results) != 9 || !reflect.DeepEqual(calls, []string{"deploy", "normal"}) {
		t.Fatal(results, calls, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = nil
	if _, err = a.SystemChecks(ctx, true); !errors.Is(err, context.Canceled) || len(calls) != 0 {
		t.Fatal(err, calls)
	}
}
func TestInvalidSystemChecks(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	for _, check := range []cicadel.SystemCheck{{}, {Run: func(context.Context) []cicadel.CheckMessage {
		return []cicadel.CheckMessage{{ID: "bad", Severity: "unknown", Message: "x"}}
	}}, {Run: func(context.Context) []cicadel.CheckMessage {
		return []cicadel.CheckMessage{{ID: "bad", Severity: cicadel.Error, Message: "x"}, {ID: "bad", Severity: cicadel.Info, Message: "x"}}
	}}} {
		a, err := cicadel.New(s, []cicadel.App{{Name: "plugin", SystemChecks: map[string]cicadel.SystemCheck{"configuration": check}}})
		if err == nil {
			_, err = a.SystemChecks(context.Background(), false)
		}
		if err == nil {
			t.Fatal("invalid check accepted")
		}
	}
	_, err := cicadel.New(s, []cicadel.App{{Name: "plugin", Checks: map[string]cicadel.Check{"same": func(context.Context) error { return nil }}, SystemChecks: map[string]cicadel.SystemCheck{"same": {Run: func(context.Context) []cicadel.CheckMessage { return nil }}}}})
	if err == nil {
		t.Fatal("duplicate check accepted")
	}
}
func TestApplicationOwnsAllowedHosts(t *testing.T) {
	s := settings.Defaults()
	s.AllowedHosts = []string{"example.com"}
	a, err := cicadel.New(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.AllowedHosts[0] = "mutated"
	if a.Settings.AllowedHosts[0] != "example.com" {
		t.Fatal("application aliases caller settings")
	}
}

func TestLegacyCheckPreservesCause(t *testing.T) {
	s := settings.Defaults()
	s.Debug = true
	failure := errors.New("invalid package configuration")
	a, err := cicadel.New(s, []cicadel.App{{Name: "plugin", Checks: map[string]cicadel.Check{"config": func(context.Context) error { return failure }}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Check(context.Background()); !errors.Is(err, failure) {
		t.Fatal("legacy error identity lost", err)
	}
}

func cleanDeploySettings() settings.Settings {
	s := settings.Defaults()
	s.AllowedHosts = []string{"example.com"}
	s.SecureCookies = true
	s.HSTSSeconds = settings.HSTSYear
	s.SecureRedirect = true
	s.TrustedProxies = []string{"10.0.0.0/8"}
	s.ContentSecurityPolicy = settings.DefaultContentSecurityPolicy
	s.SecretKey = signing.GenerateKey()
	return s
}

func TestDeploymentTransportChecks(t *testing.T) {
	base := cleanDeploySettings()
	app := &cicadel.Application{Settings: base}
	if msgs, err := app.SystemChecks(t.Context(), true); err != nil || len(msgs) != 0 {
		t.Fatalf("expected clean baseline: %v %v", msgs, err)
	}

	dbCases := []struct {
		name        string
		url         string
		wantWarn    bool
		wantContain string
	}{
		{name: "sslmode=disable", url: "postgres://user:supersecret@db.internal:5432/app?sslmode=disable", wantWarn: true, wantContain: "sslmode=disable"},
		{name: "omitted sslmode", url: "postgres://user:supersecret@db.internal:5432/app", wantWarn: true, wantContain: "sslmode=verify-full"},
		{name: "sslmode=require", url: "postgres://user:supersecret@db.internal:5432/app?sslmode=require", wantWarn: true, wantContain: "sslmode=verify-full"},
		{name: "sslmode=verify-ca", url: "postgres://user:supersecret@db.internal:5432/app?sslmode=verify-ca", wantWarn: true, wantContain: "sslmode=verify-full"},
		{name: "duplicate sslmode with disable", url: "postgres://user:supersecret@db.internal:5432/app?sslmode=verify-full&sslmode=disable", wantWarn: true, wantContain: "sslmode=disable"},
		{name: "sslmode=verify-full postgres", url: "postgres://user:supersecret@db.internal:5432/app?sslmode=verify-full", wantWarn: false},
		{name: "sslmode=verify-full postgresql", url: "postgresql://user:supersecret@db.internal:5432/app?sslmode=verify-full", wantWarn: false},
	}
	for _, tc := range dbCases {
		t.Run("db/"+tc.name, func(t *testing.T) {
			s := cleanDeploySettings()
			s.DatabaseURL = tc.url
			msgs, err := (&cicadel.Application{Settings: s}).SystemChecks(t.Context(), true)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantWarn {
				if len(msgs) != 0 {
					t.Fatalf("expected no diagnostics, got %+v", msgs)
				}
				return
			}
			if len(msgs) != 1 || msgs[0].ID != "settings:database_tls" || msgs[0].Severity != cicadel.Warning {
				t.Fatalf("unexpected diagnostics: %+v", msgs)
			}
			if !strings.Contains(msgs[0].Message, tc.wantContain) {
				t.Fatalf("message %q does not mention %q", msgs[0].Message, tc.wantContain)
			}
			if strings.Contains(msgs[0].Message, "supersecret") || strings.Contains(msgs[0].Hint, "supersecret") || strings.Contains(msgs[0].Message, "db.internal") {
				t.Fatalf("diagnostic leaked database URL details: %+v", msgs[0])
			}
		})
	}

	t.Run("db/aliases", func(t *testing.T) {
		s := cleanDeploySettings()
		s.DatabaseURL = "postgres://user:secret@primary.internal/app?sslmode=verify-full"
		aliasBase := settings.DatabaseAlias{MaxOpenConns: 5, MaxIdleConns: 2, ConnMaxLifetime: time.Minute}
		replica := aliasBase
		replica.URL = "postgres://user:secret@replica.internal/app?sslmode=require"
		analytics := aliasBase
		analytics.URL = "postgres://user:secret@analytics.internal/app?sslmode=disable"
		secure := aliasBase
		secure.URL = "postgres://user:secret@secure.internal/app?sslmode=verify-full"
		s.Databases = map[string]settings.DatabaseAlias{
			"replica":   replica,
			"analytics": analytics,
			"secure":    secure,
		}
		msgs, err := (&cicadel.Application{Settings: s}).SystemChecks(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 {
			t.Fatalf("expected 2 alias warnings, got %+v", msgs)
		}
		if msgs[0].ID != "settings:database_tls:analytics" || msgs[0].Severity != cicadel.Warning || !strings.Contains(msgs[0].Message, "sslmode=disable") {
			t.Fatalf("first alias warning = %+v", msgs[0])
		}
		if msgs[1].ID != "settings:database_tls:replica" || msgs[1].Severity != cicadel.Warning || !strings.Contains(msgs[1].Message, "sslmode=verify-full") {
			t.Fatalf("second alias warning = %+v", msgs[1])
		}
		for _, m := range msgs {
			if strings.Contains(m.Message, "secret") || strings.Contains(m.Hint, "secret") {
				t.Fatalf("diagnostic leaked secret: %+v", m)
			}
		}
	})

	t.Run("cache/redis_plaintext", func(t *testing.T) {
		s := cleanDeploySettings()
		s.CacheURL = "redis://u:cachesecret@cache.internal:6379/0"
		msgs, err := (&cicadel.Application{Settings: s}).SystemChecks(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].ID != "settings:cache_tls" || msgs[0].Severity != cicadel.Warning {
			t.Fatalf("unexpected diagnostics: %+v", msgs)
		}
		if !strings.Contains(msgs[0].Hint, "rediss://") || !strings.Contains(msgs[0].Hint, "TLS 1.3") {
			t.Fatalf("hint %q should recommend rediss:// and TLS 1.3", msgs[0].Hint)
		}
		if strings.Contains(msgs[0].Message, "cachesecret") || strings.Contains(msgs[0].Hint, "cachesecret") || strings.Contains(msgs[0].Message, "cache.internal") {
			t.Fatalf("diagnostic leaked cache URL details: %+v", msgs[0])
		}
	})

	t.Run("cache/rediss_tls", func(t *testing.T) {
		s := cleanDeploySettings()
		s.CacheURL = "rediss://u:cachesecret@cache.internal:6380/0"
		msgs, err := (&cicadel.Application{Settings: s}).SystemChecks(t.Context(), true)
		if err != nil || len(msgs) != 0 {
			t.Fatalf("expected no diagnostics for rediss://, got %+v %v", msgs, err)
		}
	})

	t.Run("non_deployment_mode", func(t *testing.T) {
		s := settings.Defaults()
		s.Debug = true
		s.DatabaseURL = "postgres://user:secret@localhost:5432/app?sslmode=disable"
		s.Databases = map[string]settings.DatabaseAlias{
			"replica": {URL: "postgres://user:secret@localhost:5432/replica?sslmode=disable", MaxOpenConns: 5, MaxIdleConns: 2, ConnMaxLifetime: time.Minute},
		}
		s.CacheURL = "redis://localhost:6379/0"
		msgs, err := (&cicadel.Application{Settings: s}).SystemChecks(t.Context(), false)
		if err != nil || len(msgs) != 0 {
			t.Fatalf("expected no diagnostics outside deployment mode, got %+v %v", msgs, err)
		}
	})
}
