package uic

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCheckEnvGoWork(t *testing.T) {
	// Ensure GOWORK is unset for the default-behavior assertions.
	if orig, ok := os.LookupEnv("GOWORK"); ok {
		if err := os.Unsetenv("GOWORK"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Setenv("GOWORK", orig) })
	}

	ws := t.TempDir()
	included := filepath.Join(ws, "contrib", "included")
	excluded := filepath.Join(ws, "contrib", "excluded")
	for _, dir := range []string{included, excluded} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	goWork := "go 1.26.12\n\nuse (\n\t./contrib/included\n)\n"
	if err := os.WriteFile(filepath.Join(ws, "go.work"), []byte(goWork), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("nested module listed in ancestor go.work keeps workspace active", func(t *testing.T) {
		if !coveredByGoWork(included) {
			t.Fatalf("expected %s to be covered by ancestor go.work", included)
		}
		env := checkEnv(included)
		if slices.Contains(env, "GOWORK=off") {
			t.Fatalf("expected go.work to stay active for %s, got GOWORK=off", included)
		}
	})

	t.Run("standalone module not listed in ancestor go.work gets GOWORK=off", func(t *testing.T) {
		if coveredByGoWork(excluded) {
			t.Fatalf("expected %s NOT to be covered by ancestor go.work", excluded)
		}
		env := checkEnv(excluded)
		if !slices.Contains(env, "GOWORK=off") {
			t.Fatalf("expected GOWORK=off for %s", excluded)
		}
	})

	t.Run("standalone module with no ancestor go.work gets GOWORK=off", func(t *testing.T) {
		standalone := t.TempDir()
		if coveredByGoWork(standalone) {
			t.Fatalf("expected %s NOT to be covered by go.work", standalone)
		}
		env := checkEnv(standalone)
		if !slices.Contains(env, "GOWORK=off") {
			t.Fatalf("expected GOWORK=off for %s", standalone)
		}
	})

	t.Run("explicit GOWORK in env is preserved", func(t *testing.T) {
		t.Setenv("GOWORK", "/custom/go.work")
		env := checkEnv(excluded)
		if slices.Contains(env, "GOWORK=off") {
			t.Fatalf("expected explicit GOWORK to be preserved, got GOWORK=off")
		}
		if !slices.Contains(env, "GOWORK=/custom/go.work") {
			t.Fatalf("expected GOWORK=/custom/go.work in env")
		}
	})
}
