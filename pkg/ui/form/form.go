// Package form provides accessible rendering only; binding/validation remains in
// forms or the application. CSRF tokens must be supplied by session middleware.
package form

import (
	"fmt"
	"slices"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type FieldProps struct {
	ID, Name, Label, Value, Error, Type, Autocomplete, Step string
	Required, Multiline                                     bool
	MaxLength                                               int
	Help                                                    string
	Values                                                  []string
	Choices                                                 []forms.Choice
	Checked, Multiple, Disabled                             bool
}

var Field = ui.Definition[FieldProps, ui.NoSlots]{Name: "form:field", Source: "ui/form/form.templ", Defaults: func(p FieldProps) FieldProps {
	if p.Type == "" {
		p.Type = "text"
	}
	return p
}, Validate: func(p FieldProps, _ ui.NoSlots) error {
	if err := ui.Required("ID", p.ID); err != nil {
		return err
	}
	if err := ui.Required("Name", p.Name); err != nil {
		return err
	}
	if err := ui.Required("Label", p.Label); err != nil {
		return err
	}
	switch p.Type {
	case "text", "password", "email", "number", "search", "tel", "url", "select", "checkbox", "radio", "date", "datetime-local", "time", "file", "hidden":
	default:
		return fmt.Errorf("unsupported field type %q", p.Type)
	}
	return nil
}, Body: field}

type CSRFProps struct{ Token string }

var CSRF = ui.Definition[CSRFProps, ui.NoSlots]{Name: "form:csrf", Source: "ui/form/form.templ", Validate: func(p CSRFProps, _ ui.NoSlots) error { return ui.Required("Token", p.Token) }, Body: csrf}

// Bound connects standalone form values/errors to the shared accessible widget.
// It borrows the Values and Choices snapshots returned by forms.Bound.Fields.
// Treat both slices as read-only or clone them before editing.
func Bound(f forms.BoundField, id string) FieldProps {
	p := FieldProps{
		ID: id, Name: f.Name, Label: f.Label, Type: f.Widget, Step: f.Step,
		Help: f.Help, Required: f.Required, Error: f.Error, Multiple: f.Multiple,
	}
	if n := len(f.Choices); n > 0 {
		p.Choices = f.Choices[:n:n]
	}
	if n := len(f.Values); n > 0 {
		p.Values = f.Values[:n:n]
		p.Value = f.Values[0]
		p.Checked = p.Value == "on" || p.Value == "true" || p.Value == "1"
	}
	return p
}

// Index only large selections. Small widgets are cheaper to scan directly.
func selectionSet(p *FieldProps) map[string]struct{} {
	if len(p.Values) <= 8 || len(p.Choices) <= 16 {
		return nil
	}
	set := make(map[string]struct{}, len(p.Values)+1)
	set[p.Value] = struct{}{}
	for _, v := range p.Values {
		set[v] = struct{}{}
	}
	return set
}

func selected(p *FieldProps, set map[string]struct{}, value string) bool {
	if set != nil {
		_, ok := set[value]
		return ok
	}
	return p.Value == value || slices.Contains(p.Values, value)
}

func described(id, help, err string) string {
	switch {
	case help != "" && err != "":
		return id + "-help " + id + "-error"
	case help != "":
		return id + "-help"
	case err != "":
		return id + "-error"
	default:
		return ""
	}
}
