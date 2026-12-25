package cicadeltest

import (
	"context"
	"github.com/cicadalabsmv/cicadel"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// TestContributionValidation covers each App contribution rejected by New, so
// a package cannot install an ill-formed or foreign contribution.
func TestContributionValidation(t *testing.T) {
	command := func(context.Context, []string) error { return nil }
	handler := func(http.ResponseWriter, *http.Request) {}
	run := func(context.Context) []cicadel.CheckMessage { return nil }
	cases := []struct {
		name, match string
		app         cicadel.App
		extra       []cicadel.App
	}{
		{"app name", "lowercase identifier", cicadel.App{Name: "Blog"}, nil},
		{"command name", "invalid command", cicadel.App{Name: "blog", Commands: map[string]cicadel.Command{"Bad Name": command}}, nil},
		{"nil command", "invalid command", cicadel.App{Name: "blog", Commands: map[string]cicadel.Command{"sync": nil}}, nil},
		{"build command name", "invalid build command", cicadel.App{Name: "blog", BuildCommands: map[string]cicadel.Command{"x y": command}}, nil},
		{"runtime/build clash", "duplicate runtime/build command", cicadel.App{Name: "blog", Commands: map[string]cicadel.Command{"sync": command}, BuildCommands: map[string]cicadel.Command{"sync": command}}, nil},
		{"help", "help for unknown command", cicadel.App{Name: "blog", CommandHelp: map[string]string{"sync": "Sync posts."}}, nil},
		{"nil check", "invalid check", cicadel.App{Name: "blog", Checks: map[string]cicadel.Check{"db": nil}}, nil},
		{"system check name", "invalid system check", cicadel.App{Name: "blog", SystemChecks: map[string]cicadel.SystemCheck{"DB": {Run: run}}}, nil},
		{"nil system check", "invalid system check", cicadel.App{Name: "blog", SystemChecks: map[string]cicadel.SystemCheck{"db": {}}}, nil},
		{"check clash", "duplicate check", cicadel.App{Name: "blog", Checks: map[string]cicadel.Check{"db": func(context.Context) error { return nil }}, SystemChecks: map[string]cicadel.SystemCheck{"db": {Run: run}}}, nil},
		{"reserved settings check", "reserved for package settings", cicadel.App{Name: "blog", Settings: settings.NewPackage(struct{}{}), SystemChecks: map[string]cicadel.SystemCheck{"settings": {Run: run}}}, nil},
		{"route handler", "has no handler", cicadel.App{Name: "blog", Routes: []urls.Route{{Method: "GET", Path: "/", Name: "blog:home"}}}, nil},
		{"middleware", "nil middleware", cicadel.App{Name: "blog", Middleware: []cicadel.Middleware{nil}}, nil},
		{"route namespace", "must use its own namespace", cicadel.App{Name: "blog", Manifest: testManifest("blog"), Routes: []urls.Route{urls.Path("GET", "/", "home", handler)}}, nil},
		{"foreign namespace", "uses namespace owned by shop", cicadel.App{Name: "blog", Routes: []urls.Route{urls.Path("GET", "/", "shop:home", handler)}}, []cicadel.App{{Name: "shop"}}},
		{"route conflict", `conflicts with route "`, cicadel.App{Name: "blog", Routes: []urls.Route{urls.Path("GET", "/{id}", "blog:detail", handler)}}, []cicadel.App{{Name: "shop", Routes: []urls.Route{urls.Path("GET", "/{slug}", "shop:detail", handler)}}}},
		{"duplicate route name", "duplicate route name", cicadel.App{Name: "blog", Routes: []urls.Route{urls.Path("GET", "/a", "blog:home", handler), urls.Path("GET", "/b", "blog:home", handler)}}, nil},
		{"release version", "invalid release version", cicadel.App{Name: "blog", Manifest: &cicadel.Manifest{Module: "example.com/blog", Version: "1.0", API: cicadel.AppAPIVersion}}, nil},
		{"provider", "invalid or duplicate database provider", cicadel.App{Name: "blog", Manifest: &cicadel.Manifest{Module: "example.com/blog", Version: "v1.0.0", API: cicadel.AppAPIVersion, Providers: []string{"postgres", "postgres"}}}, nil},
		{"duplicate requirement", "duplicate requirement", cicadel.App{Name: "blog", Manifest: &cicadel.Manifest{Module: "example.com/blog", Version: "v1.0.0", API: cicadel.AppAPIVersion, Requires: []cicadel.Requirement{{Name: "shop", Version: cicadel.VersionRange{Min: "v1.0.0", Before: "v2.0.0"}}, {Name: "shop", Version: cicadel.VersionRange{Min: "v1.0.0", Before: "v2.0.0"}}}}}, []cicadel.App{{Name: "shop", Manifest: testManifest("shop")}}},
		{"unknown dependency", "unknown app dependency", cicadel.App{Name: "blog", DependsOn: []string{"shop"}}, nil},
		{"component asset", "missing static filesystem", cicadel.App{Name: "blog", ComponentAssets: []string{"blog.css"}}, nil},
		{"component asset file", "component asset blog:blog.css", cicadel.App{Name: "blog", ComponentAssets: []string{"blog.css"}, Static: fstest.MapFS{}}, nil},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := settings.Defaults()
			s.Debug = true
			_, err := cicadel.New(s, append(tt.extra, tt.app))
			if err == nil || !strings.Contains(err.Error(), tt.match) {
				t.Fatalf("expected %q, got %v", tt.match, err)
			}
		})
	}
}
