package cicadeltest

import (
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
	"testing"
	"testing/fstest"
)

func TestComponentRegistration(t *testing.T) {
	def := layout.Page
	def.Name = "library:page"
	lib := cicadel.App{Name: "library", Components: []ui.Export{def.Export(1)}, Static: fstest.MapFS{"style.css": {Data: []byte("body{}")}}, ComponentAssets: []string{"style.css"}}
	project := cicadel.App{Name: "project", DependsOn: []string{"library"}, ComponentOverrides: []ui.Export{def.Override(1)}}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{project, lib})
	if _, e := ui.Resolve(app.Components, def); e != nil {
		t.Fatal(e)
	}
	lib.ComponentAssets[0] = "missing.css"
	if _, e := cicadel.New(apptest.Settings(), []cicadel.App{lib}); e == nil {
		t.Fatal("missing resource accepted")
	}
	project.Name = "other"
	if _, e := cicadel.ComponentRegistry([]cicadel.App{project}); e == nil {
		t.Fatal("package override accepted")
	}
}
