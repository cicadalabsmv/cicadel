// Package layout supplies a minimal semantic document, with no design system.
package layout

import (
	"fmt"
	"regexp"

	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// Props configure the document. Only Title is required.
type Props struct {
	Title string
	// Stylesheet is optional; applications choose and serve their CSS
	// explicitly.
	Stylesheet string
	// Lang is the document language as a BCP 47 tag, such as "dv" or
	// "en-GB". Empty means "en".
	Lang string
	// Dir is the text direction: "ltr", "rtl" or "auto". Empty means "ltr".
	// Use "rtl" for Dhivehi (Thaana), Arabic and Hebrew pages.
	Dir string
	// CSRFToken, when set, makes every htmx request from the page send it as
	// the X-CSRF-Token header (hx-headers:inherited on <body>), so htmx
	// writes pass security.Sessions.CSRF. Pass the session's token, for
	// example Browser.CSRFToken(ctx).
	CSRFToken string
	// Messages are one-time flash messages shown at the top of <main> with
	// flash.List. Pass the result of flash.From(ctx).Pop(ctx).
	Messages []flash.Message
}

type Slots struct{ Children, Header, Footer, Scripts ui.Content }

var languageTag = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8})*$`)

func (p Props) language() string {
	if p.Lang == "" {
		return "en"
	}
	return p.Lang
}

func (p Props) direction() string {
	if p.Dir == "" {
		return "ltr"
	}
	return p.Dir
}

func validate(p Props, _ Slots) error {
	if err := ui.Required("Title", p.Title); err != nil {
		return err
	}
	if p.Lang != "" && !languageTag.MatchString(p.Lang) {
		return fmt.Errorf("Lang %q is not a language tag", p.Lang)
	}
	switch p.Dir {
	case "", "ltr", "rtl", "auto":
	default:
		return fmt.Errorf(`Dir must be "ltr", "rtl" or "auto"`)
	}
	return nil
}

var Page = ui.Definition[Props, Slots]{Name: "layout:page", Source: "pkg/ui/layout/page.templ", Validate: validate, Body: page}
