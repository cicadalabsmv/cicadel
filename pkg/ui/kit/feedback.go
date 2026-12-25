package kit

import (
	"fmt"

	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// AlertProps configures Alert. At least one of Title, Message, or Children
// must be supplied.
type AlertProps struct {
	Tone    Tone
	Title   string
	Message string
}

// AlertSlots provides optional rich body content and action buttons for Alert.
type AlertSlots struct {
	Children ui.Content
	Actions  ui.Content
}

// Alert renders a semantic feedback banner with accessible live-region roles.
var Alert = ui.Definition[AlertProps, AlertSlots]{
	Name:   "kit:alert",
	Source: "ui/kit/feedback.templ",
	Defaults: func(p AlertProps) AlertProps {
		p.Tone = normalizeTone(p.Tone, ToneNeutral)
		return p
	},
	Validate: func(p AlertProps, s AlertSlots) error {
		if err := validateTone(p.Tone); err != nil {
			return err
		}
		if p.Title == "" && p.Message == "" && s.Children.Empty() {
			return ui.Required("Message", "")
		}
		return nil
	},
	Body: alertBody,
}

// BadgeProps configures a compact status pill.
type BadgeProps struct {
	Label string
	Tone  Tone
}

// Badge renders a semantic pill label.
var Badge = ui.Definition[BadgeProps, ui.NoSlots]{
	Name:   "kit:badge",
	Source: "ui/kit/feedback.templ",
	Defaults: func(p BadgeProps) BadgeProps {
		p.Tone = normalizeTone(p.Tone, ToneNeutral)
		return p
	},
	Validate: func(p BadgeProps, _ ui.NoSlots) error {
		if err := ui.Required("Label", p.Label); err != nil {
			return err
		}
		return validateTone(p.Tone)
	},
	Body: badgeBody,
}

// FlashBannerProps holds session flash messages for FlashBanner.
type FlashBannerProps struct {
	Label    string
	Messages []flash.Message
}

// FlashBanner renders []flash.Message with semantic tone styling and roles.
var FlashBanner = ui.Definition[FlashBannerProps, ui.NoSlots]{
	Name:   "kit:flash_banner",
	Source: "ui/kit/feedback.templ",
	Defaults: func(p FlashBannerProps) FlashBannerProps {
		if p.Label == "" {
			p.Label = "Messages"
		}
		return p
	},
	Validate: func(p FlashBannerProps, _ ui.NoSlots) error {
		return validateMessages(p.Messages)
	},
	Body: flashBannerBody,
}

// AvatarProps configures Avatar. Name is required for accessibility and initials.
type AvatarProps struct {
	Name string
	Src  string
	Size string // "sm", "md" (default), "lg"
	Tone Tone   // fallback background tone (default ToneBrand)
}

// Avatar renders a circular user image or initials badge.
var Avatar = ui.Definition[AvatarProps, ui.NoSlots]{
	Name:   "kit:avatar",
	Source: "ui/kit/feedback.templ",
	Defaults: func(p AvatarProps) AvatarProps {
		if p.Size == "" {
			p.Size = "md"
		}
		p.Tone = normalizeTone(p.Tone, ToneBrand)
		return p
	},
	Validate: func(p AvatarProps, _ ui.NoSlots) error {
		if err := ui.Required("Name", p.Name); err != nil {
			return err
		}
		switch p.Size {
		case "sm", "md", "lg":
		default:
			return fmt.Errorf("kit: unknown avatar size %q", p.Size)
		}
		return validateTone(p.Tone)
	},
	Body: avatarBody,
}

func alertBoxClass(t Tone) string {
	switch t {
	case ToneBrand:
		return "flex items-start justify-between gap-4 rounded-card border border-brand/30 bg-brand/10 px-4 py-3 text-sm text-ink"
	case ToneSuccess:
		return "flex items-start justify-between gap-4 rounded-card border border-emerald-200 bg-emerald-50 px-4 py-3 text-sm text-emerald-950"
	case ToneWarning:
		return "flex items-start justify-between gap-4 rounded-card border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-950"
	case ToneDanger:
		return "flex items-start justify-between gap-4 rounded-card border border-rose-200 bg-rose-50 px-4 py-3 text-sm text-rose-950"
	default:
		return "flex items-start justify-between gap-4 rounded-card border border-border bg-surface-muted px-4 py-3 text-sm text-ink"
	}
}

func alertRole(t Tone) string {
	if t == ToneDanger || t == ToneWarning {
		return "alert"
	}
	return "status"
}

func badgeClass(t Tone) string {
	switch t {
	case ToneBrand:
		return "inline-flex items-center rounded-full bg-brand/10 px-2.5 py-0.5 text-xs font-medium text-brand ring-1 ring-inset ring-brand/25"
	case ToneSuccess:
		return "inline-flex items-center rounded-full bg-emerald-50 px-2.5 py-0.5 text-xs font-medium text-emerald-800 ring-1 ring-inset ring-emerald-600/20"
	case ToneWarning:
		return "inline-flex items-center rounded-full bg-amber-50 px-2.5 py-0.5 text-xs font-medium text-amber-800 ring-1 ring-inset ring-amber-600/20"
	case ToneDanger:
		return "inline-flex items-center rounded-full bg-rose-50 px-2.5 py-0.5 text-xs font-medium text-rose-800 ring-1 ring-inset ring-rose-600/20"
	default:
		return "inline-flex items-center rounded-full bg-surface-muted px-2.5 py-0.5 text-xs font-medium text-ink-muted ring-1 ring-inset ring-border"
	}
}

func flashTone(level flash.Level) Tone {
	switch level {
	case flash.Success:
		return ToneSuccess
	case flash.Warning:
		return ToneWarning
	case flash.Error:
		return ToneDanger
	default:
		return ToneBrand
	}
}

func avatarImgClass(size string) string {
	switch size {
	case "sm":
		return "size-8 rounded-full object-cover border border-border"
	case "lg":
		return "size-12 rounded-full object-cover border border-border"
	default:
		return "size-10 rounded-full object-cover border border-border"
	}
}

func avatarInitialsClass(size string, t Tone) string {
	switch size {
	case "sm":
		switch t {
		case ToneSuccess:
			return "inline-flex size-8 items-center justify-center rounded-full bg-emerald-100 text-xs font-semibold text-emerald-800"
		case ToneWarning:
			return "inline-flex size-8 items-center justify-center rounded-full bg-amber-100 text-xs font-semibold text-amber-800"
		case ToneDanger:
			return "inline-flex size-8 items-center justify-center rounded-full bg-rose-100 text-xs font-semibold text-rose-800"
		case ToneNeutral:
			return "inline-flex size-8 items-center justify-center rounded-full bg-surface-muted text-xs font-semibold text-ink border border-border"
		default:
			return "inline-flex size-8 items-center justify-center rounded-full bg-brand text-xs font-semibold text-brand-fg"
		}
	case "lg":
		switch t {
		case ToneSuccess:
			return "inline-flex size-12 items-center justify-center rounded-full bg-emerald-100 text-base font-semibold text-emerald-800"
		case ToneWarning:
			return "inline-flex size-12 items-center justify-center rounded-full bg-amber-100 text-base font-semibold text-amber-800"
		case ToneDanger:
			return "inline-flex size-12 items-center justify-center rounded-full bg-rose-100 text-base font-semibold text-rose-800"
		case ToneNeutral:
			return "inline-flex size-12 items-center justify-center rounded-full bg-surface-muted text-base font-semibold text-ink border border-border"
		default:
			return "inline-flex size-12 items-center justify-center rounded-full bg-brand text-base font-semibold text-brand-fg"
		}
	default:
		switch t {
		case ToneSuccess:
			return "inline-flex size-10 items-center justify-center rounded-full bg-emerald-100 text-sm font-semibold text-emerald-800"
		case ToneWarning:
			return "inline-flex size-10 items-center justify-center rounded-full bg-amber-100 text-sm font-semibold text-amber-800"
		case ToneDanger:
			return "inline-flex size-10 items-center justify-center rounded-full bg-rose-100 text-sm font-semibold text-rose-800"
		case ToneNeutral:
			return "inline-flex size-10 items-center justify-center rounded-full bg-surface-muted text-sm font-semibold text-ink border border-border"
		default:
			return "inline-flex size-10 items-center justify-center rounded-full bg-brand text-sm font-semibold text-brand-fg"
		}
	}
}
