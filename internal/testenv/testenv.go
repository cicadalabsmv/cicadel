// Package testenv reads integration-test prerequisites from the environment.
// It has no dependencies, so every test helper package can share it.
package testenv

import (
	"os"
	"testing"
)

// Require returns the value of key. A missing value skips the test, or fails
// it when CICADEL_TEST_REQUIRE_INTEGRATION=1, as CI sets.
func Require(t testing.TB, key string) string {
	t.Helper()
	value := os.Getenv(key)
	if value == "" {
		if os.Getenv("CICADEL_TEST_REQUIRE_INTEGRATION") == "1" {
			t.Fatalf("integration prerequisite missing: set %s", key)
		}
		t.Skipf("integration prerequisite missing: set %s", key)
	}
	return value
}
