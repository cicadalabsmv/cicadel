package kit

import (
	"fmt"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/form"
)

// ButtonProps configures Button. Label is required.
type ButtonProps struct {
	Label    string
	Type     string // "button" (default), "submit", "reset"
	Variant  string // "primary", "secondary", "outline", "ghost", "danger"
	Tone     Tone   // optional Tone used when Variant is empty
	Size     string // "sm", "md" (default), "lg"
	Disabled bool
	Name     string
	Value    string
}

// Button renders a styled HTML <button>.
var Button = ui.Definition[ButtonProps, ui.NoSlots]{
	Name:   "kit:button",
	Source: "ui/kit/forms.templ",
	Defaults: func(p ButtonProps) ButtonProps {
		if p.Type == "" {
			p.Type = "button"
		}
		if p.Variant == "" {
			p.Variant = variantFromTone(p.Tone, "primary")
		}
		if p.Size == "" {
			p.Size = "md"
		}
		return p
	},
	Validate: func(p ButtonProps, _ ui.NoSlots) error {
		if err := ui.Required("Label", p.Label); err != nil {
			return err
		}
		switch p.Type {
		case "button", "submit", "reset":
		default:
			return fmt.Errorf("kit: unknown button type %q", p.Type)
		}
		if err := validateButtonStyle(p.Variant, p.Size, p.Tone); err != nil {
			return err
		}
		return nil
	},
	Body: buttonBody,
}

// LinkButtonProps configures LinkButton. Label and Href are required.
type LinkButtonProps struct {
	Label   string
	Href    string
	Variant string // "primary", "secondary", "outline", "ghost", "danger"
	Tone    Tone
	Size    string // "sm", "md" (default), "lg"
}

// LinkButton renders an anchor styled identically to Button.
var LinkButton = ui.Definition[LinkButtonProps, ui.NoSlots]{
	Name:   "kit:link_button",
	Source: "ui/kit/forms.templ",
	Defaults: func(p LinkButtonProps) LinkButtonProps {
		if p.Variant == "" {
			p.Variant = variantFromTone(p.Tone, "primary")
		}
		if p.Size == "" {
			p.Size = "md"
		}
		return p
	},
	Validate: func(p LinkButtonProps, _ ui.NoSlots) error {
		if err := ui.Required("Label", p.Label); err != nil {
			return err
		}
		if err := ui.Required("Href", p.Href); err != nil {
			return err
		}
		return validateButtonStyle(p.Variant, p.Size, p.Tone)
	},
	Body: linkButtonBody,
}

// SubmitBarProps configures SubmitBar.
type SubmitBarProps struct {
	SubmitLabel string
	CancelHref  string
	CancelLabel string
	Variant     string
	Disabled    bool
}

// SubmitBarSlots provides an optional Extra slot for additional action buttons.
type SubmitBarSlots struct {
	Extra ui.Content
}

// SubmitBar renders form action buttons (submit, optional cancel link, extra actions).
var SubmitBar = ui.Definition[SubmitBarProps, SubmitBarSlots]{
	Name:   "kit:submit_bar",
	Source: "ui/kit/forms.templ",
	Defaults: func(p SubmitBarProps) SubmitBarProps {
		if p.SubmitLabel == "" {
			p.SubmitLabel = "Save"
		}
		if p.CancelLabel == "" {
			p.CancelLabel = "Cancel"
		}
		if p.Variant == "" {
			p.Variant = "primary"
		}
		return p
	},
	Validate: func(p SubmitBarProps, _ SubmitBarSlots) error {
		return validateButtonStyle(p.Variant, "md", "")
	},
	Body: submitBarBody,
}

// ModelFormProps configures ModelForm.
type ModelFormProps struct {
	Action          string
	Method          string // "post" (default) or "get"
	Enctype         string
	CSRFToken       string // required for POST forms
	Version         string
	Conflict        bool
	ConflictMessage string
	Error           string
	Fields          []form.FieldProps
	SubmitLabel     string
	CancelHref      string
	CancelLabel     string
	HXPost          string
	HXTarget        string
	HXSwap          string
	HXPushURL       string
}

// ModelFormSlots provides optional Header, Children, Actions, and Footer slots.
type ModelFormSlots struct {
	Header   ui.Content
	Children ui.Content
	Actions  ui.Content
	Footer   ui.Content
}

func defaultModelForm(p ModelFormProps) ModelFormProps {
	if p.Method == "" {
		p.Method = "post"
	} else {
		p.Method = strings.ToLower(p.Method)
	}
	if p.ConflictMessage == "" {
		p.ConflictMessage = "This record changed while you were editing it. Review the latest values and submit again."
	}
	if p.SubmitLabel == "" {
		p.SubmitLabel = "Save"
	}
	if p.CancelLabel == "" {
		p.CancelLabel = "Cancel"
	}
	return p
}

func validateModelForm(p ModelFormProps, _ ModelFormSlots) error {
	switch p.Method {
	case "post", "get":
	default:
		return fmt.Errorf("kit: form Method must be \"post\" or \"get\", got %q", p.Method)
	}
	if p.Method == "post" {
		if err := ui.Required("CSRFToken", p.CSRFToken); err != nil {
			return err
		}
	}
	return nil
}

// ModelForm renders an accessible form with CSRF protection, optional optimistic
// lock _version token, conflict/error alerts, form.Field controls, and SubmitBar.
var ModelForm = ui.Definition[ModelFormProps, ModelFormSlots]{
	Name:     "kit:model_form",
	Source:   "ui/kit/forms.templ",
	Defaults: defaultModelForm,
	Validate: validateModelForm,
	Body:     modelFormBody,
}

// FormCardProps wraps ModelForm inside Card. Title is required.
type FormCardProps struct {
	Title    string
	Subtitle string
	Compact  bool
	Form     ModelFormProps
}

// FormCardSlots provides Card and ModelForm extension slots.
type FormCardSlots struct {
	Header   ui.Content
	Children ui.Content
	Actions  ui.Content
	Footer   ui.Content
}

// FormCard renders ModelForm inside a titled Card container.
var FormCard = ui.Definition[FormCardProps, FormCardSlots]{
	Name:   "kit:form_card",
	Source: "ui/kit/forms.templ",
	Defaults: func(p FormCardProps) FormCardProps {
		p.Form = defaultModelForm(p.Form)
		return p
	},
	Validate: func(p FormCardProps, s FormCardSlots) error {
		if err := ui.Required("Title", p.Title); err != nil {
			return err
		}
		return validateModelForm(p.Form, ModelFormSlots{Children: s.Children, Actions: s.Actions})
	},
	Body: formCardBody,
}

// ConfirmActionProps configures ConfirmAction. Action, CSRFToken, and TriggerLabel
// are required.
type ConfirmActionProps struct {
	Action       string
	CSRFToken    string
	Version      string
	Hidden       []HiddenInput
	TriggerLabel string
	Title        string
	Message      string
	ConfirmLabel string
	CancelLabel  string
	Tone         Tone
	Size         string
	HXPost       string
	HXTarget     string
	HXSwap       string
}

// ConfirmAction renders a zero-JS progressive-enhancement POST confirmation
// control using native HTML <details>/<summary> with CSRF and optional _version.
var ConfirmAction = ui.Definition[ConfirmActionProps, ui.NoSlots]{
	Name:   "kit:confirm_action",
	Source: "ui/kit/forms.templ",
	Defaults: func(p ConfirmActionProps) ConfirmActionProps {
		if p.Title == "" {
			p.Title = "Confirm action"
		}
		if p.ConfirmLabel == "" {
			p.ConfirmLabel = "Confirm"
		}
		if p.Size == "" {
			p.Size = "md"
		}
		p.Tone = normalizeTone(p.Tone, ToneDanger)
		return p
	},
	Validate: func(p ConfirmActionProps, _ ui.NoSlots) error {
		if err := ui.Required("Action", p.Action); err != nil {
			return err
		}
		if err := ui.Required("CSRFToken", p.CSRFToken); err != nil {
			return err
		}
		if err := ui.Required("TriggerLabel", p.TriggerLabel); err != nil {
			return err
		}
		return validateButtonStyle(variantFromTone(p.Tone, "danger"), p.Size, p.Tone)
	},
	Body: confirmActionBody,
}

func variantFromTone(t Tone, fallback string) string {
	switch t {
	case ToneDanger:
		return "danger"
	case ToneNeutral:
		return "secondary"
	case ToneBrand:
		return "primary"
	default:
		return fallback
	}
}

func validateButtonStyle(variant, size string, t Tone) error {
	switch variant {
	case "primary", "secondary", "outline", "ghost", "danger":
	default:
		return fmt.Errorf("kit: unknown button variant %q", variant)
	}
	switch size {
	case "sm", "md", "lg":
	default:
		return fmt.Errorf("kit: unknown button size %q", size)
	}
	return validateTone(t)
}

func buttonClass(variant, size string) string {
	switch size {
	case "sm":
		switch variant {
		case "secondary":
			return "inline-flex items-center justify-center gap-1.5 rounded-lg border border-border bg-surface-muted px-3 py-1.5 text-xs font-medium text-ink hover:bg-border/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "outline":
			return "inline-flex items-center justify-center gap-1.5 rounded-lg border border-border bg-surface px-3 py-1.5 text-xs font-medium text-ink hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "ghost":
			return "inline-flex items-center justify-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium text-ink-muted hover:bg-surface-muted hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "danger":
			return "inline-flex items-center justify-center gap-1.5 rounded-lg bg-danger px-3 py-1.5 text-xs font-medium text-danger-fg hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-danger disabled:opacity-50 transition-opacity cursor-pointer"
		default:
			return "inline-flex items-center justify-center gap-1.5 rounded-lg bg-brand px-3 py-1.5 text-xs font-medium text-brand-fg hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-opacity cursor-pointer"
		}
	case "lg":
		switch variant {
		case "secondary":
			return "inline-flex items-center justify-center gap-2 rounded-lg border border-border bg-surface-muted px-5 py-2.5 text-base font-medium text-ink hover:bg-border/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "outline":
			return "inline-flex items-center justify-center gap-2 rounded-lg border border-border bg-surface px-5 py-2.5 text-base font-medium text-ink hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "ghost":
			return "inline-flex items-center justify-center gap-2 rounded-lg px-5 py-2.5 text-base font-medium text-ink-muted hover:bg-surface-muted hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "danger":
			return "inline-flex items-center justify-center gap-2 rounded-lg bg-danger px-5 py-2.5 text-base font-medium text-danger-fg hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-danger disabled:opacity-50 transition-opacity cursor-pointer"
		default:
			return "inline-flex items-center justify-center gap-2 rounded-lg bg-brand px-5 py-2.5 text-base font-medium text-brand-fg hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-opacity cursor-pointer"
		}
	default:
		switch variant {
		case "secondary":
			return "inline-flex items-center justify-center gap-2 rounded-lg border border-border bg-surface-muted px-4 py-2 text-sm font-medium text-ink hover:bg-border/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "outline":
			return "inline-flex items-center justify-center gap-2 rounded-lg border border-border bg-surface px-4 py-2 text-sm font-medium text-ink hover:bg-surface-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "ghost":
			return "inline-flex items-center justify-center gap-2 rounded-lg px-4 py-2 text-sm font-medium text-ink-muted hover:bg-surface-muted hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-colors cursor-pointer"
		case "danger":
			return "inline-flex items-center justify-center gap-2 rounded-lg bg-danger px-4 py-2 text-sm font-medium text-danger-fg hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-danger disabled:opacity-50 transition-opacity cursor-pointer"
		default:
			return "inline-flex items-center justify-center gap-2 rounded-lg bg-brand px-4 py-2 text-sm font-medium text-brand-fg hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand disabled:opacity-50 transition-opacity cursor-pointer"
		}
	}
}
