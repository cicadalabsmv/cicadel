package form

import (
	"fmt"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func BenchmarkLargeForm(b *testing.B) {
	var fields []forms.BoundField
	add := func(widget string, choices []forms.Choice, values ...string) {
		name := fmt.Sprintf("field%d", len(fields))
		fields = append(fields, forms.BoundField{
			Options: forms.Options{Name: name, Label: "Edit " + name, Widget: widget, Choices: choices},
			Values:  values, Multiple: len(values) > 1,
		})
	}
	for range 5 {
		add("text", nil, "Acme & Co")
		add("text", nil, "London")
		add("checkbox", nil, "on")
		add("date", nil, "2026-01-01")
	}
	choices := make([]forms.Choice, 250)
	for i := range choices {
		choices[i] = forms.Choice{Value: fmt.Sprintf("id-%03d", i), Label: fmt.Sprintf("Record %d", i)}
	}
	for i := range 4 {
		add("select", choices, choices[50*i].Value)
	}
	values := make([]string, 20)
	for i := range values {
		values[i] = choices[12*i].Value
	}
	add("select", choices, values...)
	for i := range 5 {
		add("radio", choices[:10], choices[i].Value)
	}

	// Use identical props in both cases, timing only the adapter in addition
	// to component construction and rendering in the Bound case.
	props := make([]FieldProps, len(fields))
	for i, f := range fields {
		props[i] = Bound(f, f.Name)
	}
	for _, mode := range []string{"Field", "Bound"} {
		b.Run(mode, func(b *testing.B) {
			children := make([]ui.Content, len(fields))
			b.ReportAllocs()
			for b.Loop() {
				for i := range fields {
					p := props[i]
					if mode == "Bound" {
						p = Bound(fields[i], fields[i].Name)
					}
					children[i] = Field.Call(p, ui.NoSlots{})
				}
				if _, err := (ui.Renderer{}).Render(b.Context(), ui.Group(children...)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
