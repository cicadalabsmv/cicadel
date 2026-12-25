package kit

import (
	"fmt"

	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
)

// AppShellProps configures AppShell. Title is required.
type AppShellProps struct {
	Title      string
	Shell      ShellConfig
	CSRFToken  string
	Messages   []flash.Message
	Layout     string // "topbar" (default) or "sidebar"
	Brand      string
	BrandHref  string
	Stylesheet string
	Lang       string
	Dir        string
}

// AppShellSlots defines the page content and optional chrome extension slots.
type AppShellSlots struct {
	Children ui.Content
	Header   ui.Content
	Footer   ui.Content
	Scripts  ui.Content
}

func resolveShellDefaults(shell ShellConfig, brand, brandHref, stylesheet, lang, dir string) (string, string, string, string, string) {
	if brand == "" {
		brand = shell.Brand
	}
	if brand == "" {
		brand = "App"
	}
	if brandHref == "" {
		brandHref = shell.BrandHref
	}
	if brandHref == "" {
		brandHref = "/"
	}
	if stylesheet == "" {
		stylesheet = shell.Stylesheet
	}
	if lang == "" {
		lang = shell.Lang
	}
	if dir == "" {
		dir = shell.Dir
	}
	return brand, brandHref, stylesheet, lang, dir
}

// AppShell wraps layout.Page with responsive topbar/sidebar navigation,
// active route highlighting, a zero-JS mobile menu, and a flash banner region.
var AppShell = ui.Definition[AppShellProps, AppShellSlots]{
	Name:   "kit:app_shell",
	Source: "ui/kit/shells.templ",
	Defaults: func(p AppShellProps) AppShellProps {
		p.Brand, p.BrandHref, p.Stylesheet, p.Lang, p.Dir = resolveShellDefaults(p.Shell, p.Brand, p.BrandHref, p.Stylesheet, p.Lang, p.Dir)
		if p.Layout == "" {
			p.Layout = "topbar"
		}
		return p
	},
	Validate: func(p AppShellProps, _ AppShellSlots) error {
		if err := ui.Required("Title", p.Title); err != nil {
			return err
		}
		switch p.Layout {
		case "topbar", "sidebar":
		default:
			return fmt.Errorf("kit: AppShell Layout must be \"topbar\" or \"sidebar\", got %q", p.Layout)
		}
		if err := validateMessages(p.Messages); err != nil {
			return err
		}
		if err := validateNavItems(p.Shell.Nav); err != nil {
			return err
		}
		return validateNavItems(p.Shell.AccountNav)
	},
	Body: appShellBody,
}

// AuthShellProps configures AuthShell. Title is required.
type AuthShellProps struct {
	Title      string
	Heading    string
	Subtitle   string
	Brand      string
	BrandHref  string
	Stylesheet string
	Lang       string
	Dir        string
	CSRFToken  string
	Messages   []flash.Message
	FooterText string
}

// AuthShellSlots defines the centered card content and optional footer/scripts.
type AuthShellSlots struct {
	Children ui.Content
	Footer   ui.Content
	Scripts  ui.Content
}

// AuthShell wraps layout.Page in a centered card layout for authentication flows.
var AuthShell = ui.Definition[AuthShellProps, AuthShellSlots]{
	Name:   "kit:auth_shell",
	Source: "ui/kit/shells.templ",
	Defaults: func(p AuthShellProps) AuthShellProps {
		if p.BrandHref == "" {
			p.BrandHref = "/"
		}
		return p
	},
	Validate: func(p AuthShellProps, _ AuthShellSlots) error {
		if err := ui.Required("Title", p.Title); err != nil {
			return err
		}
		return validateMessages(p.Messages)
	},
	Body: authShellBody,
}

// MarketingShellProps configures MarketingShell. Title is required.
type MarketingShellProps struct {
	Title      string
	Shell      ShellConfig
	CSRFToken  string
	Messages   []flash.Message
	Brand      string
	BrandHref  string
	Stylesheet string
	Lang       string
	Dir        string
}

// MarketingShellSlots provides header, hero, main sections, footer, and scripts.
type MarketingShellSlots struct {
	Header   ui.Content
	Hero     ui.Content
	Children ui.Content
	Footer   ui.Content
	Scripts  ui.Content
}

// MarketingShell wraps layout.Page with a public header, optional hero band,
// content container, and footer.
var MarketingShell = ui.Definition[MarketingShellProps, MarketingShellSlots]{
	Name:   "kit:marketing_shell",
	Source: "ui/kit/shells.templ",
	Defaults: func(p MarketingShellProps) MarketingShellProps {
		p.Brand, p.BrandHref, p.Stylesheet, p.Lang, p.Dir = resolveShellDefaults(p.Shell, p.Brand, p.BrandHref, p.Stylesheet, p.Lang, p.Dir)
		return p
	},
	Validate: func(p MarketingShellProps, _ MarketingShellSlots) error {
		if err := ui.Required("Title", p.Title); err != nil {
			return err
		}
		if err := validateMessages(p.Messages); err != nil {
			return err
		}
		if err := validateNavItems(p.Shell.Nav); err != nil {
			return err
		}
		return validateNavItems(p.Shell.AccountNav)
	},
	Body: marketingShellBody,
}

func layoutPropsFromApp(p AppShellProps) layout.Props {
	return layout.Props{
		Title:      p.Title,
		Stylesheet: p.Stylesheet,
		Lang:       p.Lang,
		Dir:        p.Dir,
		CSRFToken:  p.CSRFToken,
	}
}

func layoutPropsFromAuth(p AuthShellProps) layout.Props {
	return layout.Props{
		Title:      p.Title,
		Stylesheet: p.Stylesheet,
		Lang:       p.Lang,
		Dir:        p.Dir,
		CSRFToken:  p.CSRFToken,
	}
}

func layoutPropsFromMarketing(p MarketingShellProps) layout.Props {
	return layout.Props{
		Title:      p.Title,
		Stylesheet: p.Stylesheet,
		Lang:       p.Lang,
		Dir:        p.Dir,
		CSRFToken:  p.CSRFToken,
	}
}

func topNavLinkClass(active bool) string {
	if active {
		return "inline-flex items-center rounded-lg bg-brand/10 px-3 py-1.5 text-sm font-medium text-brand"
	}
	return "inline-flex items-center rounded-lg px-3 py-1.5 text-sm font-medium text-ink-muted hover:bg-surface-muted hover:text-ink transition-colors"
}

func sideNavLinkClass(active bool) string {
	if active {
		return "flex items-center rounded-lg bg-brand/10 px-3 py-2 text-sm font-medium text-brand"
	}
	return "flex items-center rounded-lg px-3 py-2 text-sm font-medium text-ink-muted hover:bg-surface-muted hover:text-ink transition-colors"
}
