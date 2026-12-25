package form

import (
	"bytes"
	"context"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"strings"
	"testing"
)

func TestAccessibleWidgets(t *testing.T) {
	for _, kind := range []string{"select", "radio", "checkbox", "date", "file", "password", "text"} {
		p := FieldProps{ID: "field", Name: "choice", Label: "<label>", Type: kind, Value: "secret", Checked: true, Multiple: true, Help: "Choose a value", Error: "<invalid>", Choices: []forms.Choice{{Value: "secret", Label: "<option>"}}}
		var out bytes.Buffer
		if err := Field.Call(p, ui.NoSlots{}).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		for _, text := range []string{"&lt;label&gt;", "field-help", "field-error", "role=\"alert\"", "aria-describedby=\"field-help field-error\""} {
			if !strings.Contains(html, text) {
				t.Fatalf("%s missing %s: %s", kind, text, html)
			}
		}
		if strings.Contains(html, "<invalid>") {
			t.Fatal("unescaped error")
		}
		if (kind == "password" || kind == "file") && strings.Contains(html, "value=\"secret\"") {
			t.Fatal("sensitive redisplay")
		}
		if kind == "select" && (!strings.Contains(html, " selected") || !strings.Contains(html, " multiple")) {
			t.Fatal(html)
		}
		if kind == "radio" && !strings.Contains(html, "for=\"field-0\"") {
			t.Fatal(html)
		}
	}
}

func TestNumberStepRenderingAndBound(t *testing.T) {
	render := func(p FieldProps) string {
		t.Helper()
		var out bytes.Buffer
		if err := Field.Call(p, ui.NoSlots{}).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	floatHTML := render(FieldProps{ID: "price", Name: "price", Label: "Price", Type: "number", Step: "any", Value: "19.99"})
	if !strings.Contains(floatHTML, `type="number"`) || !strings.Contains(floatHTML, `step="any"`) {
		t.Fatalf("expected number input with step=any, got: %s", floatHTML)
	}

	intHTML := render(FieldProps{ID: "qty", Name: "qty", Label: "Quantity", Type: "number", Value: "3"})
	if !strings.Contains(intHTML, `type="number"`) || strings.Contains(intHTML, `step=`) {
		t.Fatalf("expected integer number input without step attr, got: %s", intHTML)
	}

	def, err := forms.New([]forms.Field{
		forms.Number(forms.Options{Name: "price", Label: "Price"}),
		forms.Number(forms.Options{Name: "discount", Label: "Discount", Step: "0.01"}),
		forms.Integer(forms.Options{Name: "qty", Label: "Quantity"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	bf := def.Initial().Fields()
	if got := Bound(bf[0], "id-price"); got.Type != "number" || got.Step != "any" {
		t.Fatalf("Bound float field = %+v, want Type=number Step=any", got)
	}
	if got := Bound(bf[1], "id-discount"); got.Type != "number" || got.Step != "0.01" {
		t.Fatalf("Bound custom-step float field = %+v, want Type=number Step=0.01", got)
	}
	if got := Bound(bf[2], "id-qty"); got.Type != "number" || got.Step != "" {
		t.Fatalf("Bound integer field = %+v, want Type=number Step=\"\"", got)
	}
	if boundHTML := render(Bound(bf[0], "id-price")); !strings.Contains(boundHTML, `step="any"`) {
		t.Fatalf("rendered Bound float field missing step=any: %s", boundHTML)
	}
}
