package apptest

import (
	"testing"

	"github.com/cicadalabsmv/cicadel/internal/testenv"
)

func requireEnv(t testing.TB, key string) string {
	t.Helper()
	return testenv.Require(t, key)
}
