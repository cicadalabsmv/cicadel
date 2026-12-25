package apptest

import (
	"context"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

// TestSecretKey is the fixed, public secret key Settings uses so tests can
// sign and verify tokens. Never use it outside tests.
const TestSecretKey = "cicadel-apptest-insecure-secret-key-for-tests-only"

// Settings returns fresh, environment-independent settings. Host validation and
// secure cookies stay enabled. The in-process client uses https://testserver.
// Signing uses TestSecretKey.
func Settings() settings.Settings {
	s := settings.Defaults()
	s.AllowedHosts = []string{"testserver"}
	s.SecretKey = TestSecretKey
	return s
}

// New starts an application and registers cleanup before starting it. Supply
// fresh app factories and dependencies for every test, including parallel tests.
// Register database fixtures before New so app cleanup precedes database cleanup.
func New(t testing.TB, s settings.Settings, apps []cicadel.App, middleware ...cicadel.Middleware) *cicadel.Application {
	t.Helper()
	app, err := cicadel.New(s, apps, middleware...)
	if err != nil {
		t.Fatalf("construct test application: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.Close(ctx); err != nil {
			t.Errorf("close test application: %v", err)
		}
	})
	if err := app.Start(t.Context()); err != nil {
		t.Fatalf("start test application: %v", err)
	}
	return app
}

// RequireEnv marks an explicit integration prerequisite. Missing prerequisites
// skip locally; CICADEL_TEST_REQUIRE_INTEGRATION=1 turns them into failures in CI.
// It never falls back to a production environment variable.
func RequireEnv(t testing.TB, key string) string {
	t.Helper()
	return requireEnv(t, key)
}
