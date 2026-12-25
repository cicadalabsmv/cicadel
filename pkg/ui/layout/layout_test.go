package layout_test

import (
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
)

func render(t *testing.T, p layout.Props) (string, error) {
	t.Helper()
	b, err := (ui.Renderer{}).Render(t.Context(), layout.Page.Call(p, layout.Slots{Children: ui.Text("body")}))
	return string(b), err
}

func TestPageDefaults(t *testing.T) {
	out, err := render(t, layout.Props{Title: "Home"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `<html lang="en" dir="ltr">`) || !strings.Contains(out, "<body><main>body</main></body>") || strings.Contains(out, "hx-headers") {
		t.Fatal(out)
	}
}

func TestPageLanguageDirectionAndCSRF(t *testing.T) {
	token := strings.Repeat("ab", 32)
	out, err := render(t, layout.Props{Title: "ފުރަތަމަ", Lang: "dv", Dir: "rtl", CSRFToken: token})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `<html lang="dv" dir="rtl">`) || !strings.Contains(out, `<body hx-headers:inherited="{&#34;X-CSRF-Token&#34;:&#34;`+token+`&#34;}">`) {
		t.Fatal(out)
	}
	for _, bad := range []layout.Props{{Title: "x", Dir: "sideways"}, {Title: "x", Lang: `en" onload="x`}, {Title: "x", Lang: "e"}} {
		if _, err := render(t, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	// A hostile token stays inside the attribute value.
	out, err = render(t, layout.Props{Title: "x", CSRFToken: `"><script>alert(1)</script>`})
	if err != nil || strings.Contains(out, "<script>") {
		t.Fatal(out, err)
	}
}

func TestPageMessages(t *testing.T) {
	out, err := render(t, layout.Props{Title: "Notes", Messages: []flash.Message{{Level: flash.Success, Text: "Saved <b>"}, {Level: flash.Error, Text: "Check the title"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := `<main><ul aria-label="Messages"><li role="status" data-level="success">Saved &lt;b&gt;</li><li role="alert" data-level="error">Check the title</li></ul>body</main>`
	if !strings.Contains(out, want) {
		t.Fatalf("missing %s in %s", want, out)
	}
	if _, err := render(t, layout.Props{Title: "Notes", Messages: []flash.Message{{Level: "loud", Text: "x"}}}); err == nil {
		t.Fatal("accepted an unknown message level")
	}
}
