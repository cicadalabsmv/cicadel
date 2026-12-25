package cicadeltest

import (
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

// testManifest and testApp are shared by the blackbox tests of the root
// cicadel package.
func testManifest(name string) *cicadel.Manifest {
	return &cicadel.Manifest{Module: "example.com/" + name, Version: "v1.2.0", API: cicadel.AppAPIVersion}
}
func testApp(t *testing.T, apps ...cicadel.App) *cicadel.Application {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	a, e := cicadel.New(s, apps)
	if e != nil {
		t.Fatal(e)
	}
	return a
}
