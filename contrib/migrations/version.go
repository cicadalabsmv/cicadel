package migrations

import (
	"runtime/debug"

	"golang.org/x/mod/semver"
)

// modulePath is this module's import path; its manifest reports the version
// of it that the Go build selected.
const modulePath = "github.com/cicadalabsmv/cicadel/contrib/migrations"

// moduleVersion returns the version of this module recorded in the binary's
// build information: the version a host's go.mod selected, including through a
// replace directive. Checkout builds without a released version, such as this
// module's own tests or a Go workspace, report v0.0.0.
func moduleVersion() string {
	return versionIn(debug.ReadBuildInfo())
}

func versionIn(info *debug.BuildInfo, ok bool) string {
	if !ok {
		return "v0.0.0"
	}
	if info.Main.Path == modulePath && semver.IsValid(info.Main.Version) {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path == modulePath && semver.IsValid(dep.Version) {
			return dep.Version
		}
	}
	return "v0.0.0"
}
