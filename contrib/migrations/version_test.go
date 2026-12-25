package migrations

import (
	"runtime/debug"
	"testing"
)

func TestModuleVersionFromBuildInfo(t *testing.T) {
	selected := &debug.BuildInfo{Main: debug.Module{Path: "example.com/host", Version: "(devel)"}, Deps: []*debug.Module{{Path: modulePath, Version: "v0.2.6", Replace: &debug.Module{Path: "../local"}}}}
	for _, tc := range []struct {
		info *debug.BuildInfo
		ok   bool
		want string
	}{
		{selected, true, "v0.2.6"},
		{&debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "v0.3.0"}}, true, "v0.3.0"},
		{&debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "(devel)"}}, true, "v0.0.0"},
		{nil, false, "v0.0.0"},
	} {
		if got := versionIn(tc.info, tc.ok); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
}
