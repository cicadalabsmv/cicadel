package cicadeltest

import (
	"context"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func TestApplicationRenderHelpers(t *testing.T) {
	helper := ui.NewHelper[string, string]("example", "label")
	export := helper.Export(func(_ context.Context, value string) (string, error) { return "label: " + value, nil })
	contributions := []ui.HelperExport{export}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "example", RenderHelpers: contributions}})
	contributions[0] = ui.HelperExport{}
	app.Apps[0].RenderHelpers[0] = ui.HelperExport{}
	got, err := helper.Call(app.Context(context.Background()), "hello")
	if err != nil || got != "label: hello" {
		t.Fatalf("%q: %v", got, err)
	}
	for _, apps := range [][]cicadel.App{
		{{Name: "wrong", RenderHelpers: []ui.HelperExport{export}}},
		{{Name: "example", RenderHelpers: []ui.HelperExport{export, export}}},
	} {
		if _, err := cicadel.New(apptest.Settings(), apps); err == nil {
			t.Fatal("invalid helpers accepted")
		}
	}
}
