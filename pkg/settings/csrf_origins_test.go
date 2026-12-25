package settings_test

import (
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestCSRFTrustedOriginsLoadingAndValidation(t *testing.T) {
	t.Parallel()
	base := settings.Defaults()
	base.AllowedHosts = []string{"app.example.com"}

	env := map[string]string{
		"CICADEL_CSRF_TRUSTED_ORIGINS": "https://portal.example.com, https://*.partner.example.com",
	}
	loaded, err := settings.LoadWith(base, func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("LoadWith valid CSRF origins: %v", err)
	}
	if len(loaded.CSRFTrustedOrigins) != 2 || loaded.CSRFTrustedOrigins[0] != "https://portal.example.com" || loaded.CSRFTrustedOrigins[1] != "https://*.partner.example.com" {
		t.Fatalf("unexpected CSRFTrustedOrigins: %#v", loaded.CSRFTrustedOrigins)
	}

	// HTTP origin is rejected in production (Debug=false).
	badProd := map[string]string{"CICADEL_CSRF_TRUSTED_ORIGINS": "http://localhost:8000"}
	if _, err := settings.LoadWith(base, func(k string) (string, bool) { v, ok := badProd[k]; return v, ok }); err == nil {
		t.Fatal("expected http CSRF trusted origin to fail when Debug is false")
	}

	// HTTP origin is accepted when Debug=true.
	debugBase := base
	debugBase.Debug = true
	if _, err := settings.LoadWith(debugBase, func(k string) (string, bool) { v, ok := badProd[k]; return v, ok }); err != nil {
		t.Fatalf("expected http CSRF trusted origin in Debug mode: %v", err)
	}

	// Path or trailing slash is rejected.
	badPath := map[string]string{"CICADEL_CSRF_TRUSTED_ORIGINS": "https://example.com/"}
	if _, err := settings.LoadWith(debugBase, func(k string) (string, bool) { v, ok := badPath[k]; return v, ok }); err == nil {
		t.Fatal("expected trailing slash in CSRF trusted origin to fail")
	}
}
