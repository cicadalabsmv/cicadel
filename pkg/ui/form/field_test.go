package form

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

func checkFieldHTML(t *testing.T, p FieldProps, want string) {
	t.Helper()
	got, err := (ui.Renderer{}).Render(t.Context(), Field.Call(p, ui.NoSlots{}))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestFieldDescriptions(t *testing.T) {
	for _, tc := range []struct {
		name, help, problem, ids, invalid, spans string
	}{
		{"none", "", "", "", "false", ""},
		{"help", "Hint", "", "x-help", "false", `<span id="x-help">Hint</span> `},
		{"error", "", "Oops", "x-error", "true", `<span id="x-error" role="alert">Oops</span>`},
		{"both", "Hint", "Oops", "x-help x-error", "true", `<span id="x-help">Hint</span> <span id="x-error" role="alert">Oops</span>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := FieldProps{ID: "x", Name: "x", Label: "X", Help: tc.help, Error: tc.problem}
			checkFieldHTML(t, p, `<div><label for="x">X</label> <input id="x" name="x" type="text" aria-describedby="`+
				tc.ids+`" aria-invalid="`+tc.invalid+`" value=""> `+tc.spans+`</div>`)
		})
	}
}

func TestSingleSelectAndRadioHTML(t *testing.T) {
	p := FieldProps{
		ID: "mode", Name: "delivery", Label: "Delivery", Type: "select", Value: "b", Required: true,
		Choices: []forms.Choice{{Value: "a", Label: "A & A"}, {Value: "b", Label: "B"}},
	}
	checkFieldHTML(t, p, `<div><label for="mode">Delivery</label> <select id="mode" name="delivery" required aria-describedby="" aria-invalid="false">`+
		`<option value="a">A &amp; A</option><option value="b" selected>B</option></select> </div>`)

	p.Type = "radio"
	p.Value, p.Values = "", []string{"b"}
	checkFieldHTML(t, p, `<div><fieldset id="mode" aria-describedby="" aria-invalid="false"><legend>Delivery</legend> `+
		`<input type="radio" id="mode-0" name="delivery" value="a" required> <label for="mode-0">A &amp; A</label>`+
		`<input type="radio" id="mode-1" name="delivery" value="b" checked required> <label for="mode-1">B</label></fieldset></div>`)
}

func TestLargeMultiSelectHTML(t *testing.T) {
	// Value must still select an option even if it isn't in Values.
	p := FieldProps{ID: "tags", Name: "tags", Label: "Tags", Type: "select", Multiple: true, Value: "249"}
	var want strings.Builder
	want.WriteString(`<div><label for="tags">Tags</label> <select id="tags" name="tags" multiple aria-describedby="" aria-invalid="false">`)
	for i := range 250 {
		value := strconv.Itoa(i)
		p.Choices = append(p.Choices, forms.Choice{Value: value, Label: "Tag " + value})
		if i%13 == 0 {
			p.Values = append(p.Values, value)
		}
		attr := ""
		if i%13 == 0 || i == 249 {
			attr = " selected"
		}
		fmt.Fprintf(&want, `<option value="%d"%s>Tag %d</option>`, i, attr, i)
	}
	want.WriteString(`</select> </div>`)
	checkFieldHTML(t, p, want.String())
}

func TestBoundHTML(t *testing.T) {
	f := forms.BoundField{
		Options: forms.Options{Name: "tags", Label: "Tags", Widget: "select", Help: "Pick two",
			Choices: []forms.Choice{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}, {Value: "c", Label: "C"}}},
		Multiple: true, Values: []string{"c", "a"}, Error: "Try again",
	}
	values, choices := slices.Clone(f.Values), slices.Clone(f.Choices)
	p := Bound(f, "id-tags")
	if p.Value != "c" {
		t.Fatalf("first bound value = %q, want c", p.Value)
	}
	checkFieldHTML(t, p, `<div><label for="id-tags">Tags</label> <select id="id-tags" name="tags" multiple aria-describedby="id-tags-help id-tags-error" aria-invalid="true">`+
		`<option value="a" selected>A</option><option value="b">B</option><option value="c" selected>C</option></select> `+
		`<span id="id-tags-help">Pick two</span> <span id="id-tags-error" role="alert">Try again</span></div>`)
	if !slices.Equal(f.Values, values) || !slices.Equal(f.Choices, choices) {
		t.Fatal("binding or rendering modified the field snapshot")
	}
}
