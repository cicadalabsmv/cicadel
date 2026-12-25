package cards_test

import (
	cards "example.com/cicadel-cards"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"testing"
)

func TestLibrary(t *testing.T) {
	app := apptest.New(t, apptest.Settings(), []cicadel.App{cards.New()})
	stylesheet, e := app.Static().URL("cards", "card.css")
	if e != nil {
		t.Fatal(e)
	}
	apptest.NewClient(app).Get(t, stylesheet).Status(t, 200).Contains(t, "padding")
	c, e := ui.Resolve(app.Components, cards.Card)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = (ui.Renderer{}).Render(t.Context(), c.Call(cards.Props{Title: "x"}, cards.Slots{Children: ui.Text("body"), Footer: ui.Text("footer")})); e != nil {
		t.Fatal(e)
	}
}
