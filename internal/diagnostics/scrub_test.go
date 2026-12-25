package diagnostics

import (
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestSecretScrubberSkipsTrivialBooleanFlagEnvValues(t *testing.T) {
	t.Setenv("EXAMPLE_FORCE_FILE_TOKEN_STORAGE", "1")
	t.Setenv("EXAMPLE_AUTH_ENABLED", "true")
	t.Setenv("EXAMPLE_API_TOKEN", "tok_live_supersecret_98765")

	scrubber := NewSecretScrubber(t.TempDir())
	got := scrubber.Scrub("./manage.go:16:11: undefined: absent (true) tok_live_supersecret_98765")
	want := "./manage.go:16:11: undefined: absent (true) " + settings.Redacted
	if got != want {
		t.Fatalf("Scrub() = %q, want %q", got, want)
	}
}
