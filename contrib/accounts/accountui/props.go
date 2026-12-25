// Package accountui provides the default server-rendered account screens.
package accountui

import (
	"embed"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"io/fs"
)

//go:embed static/app.css
var assets embed.FS

// Stylesheet is the compiled stylesheet's path within Static.
const Stylesheet = "app.css"

// Static returns the public asset tree published as the accounts app's static files.
func Static() fs.FS {
	files, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err)
	}
	return files
}

type Field struct {
	Name, Label, Type, Value, Autocomplete, Hint, Error string
	Required                                            bool
}

func invalidState(message string) string {
	if message != "" {
		return "true"
	}
	return "false"
}

type Link struct{ Label, URL string }

// Action is a button that posts its hidden fields with the CSRF token, such
// as "Continue with Google".
type Action struct {
	Label, URL string
	Fields     []Field
}
type Props struct {
	Title, Brand, Stylesheet, Action, Submit, CSRF, Error, Notice, Username, RevokeAction string
	Fields                                                                                []Field
	Links                                                                                 []Link
	// Actions are extra buttons, such as external sign-in providers.
	Actions []Action
	// Details are short lines shown on the account page, such as linked
	// identities.
	Details []string
}
type Slots struct{ Children ui.Content }

var Page = ui.Definition[Props, Slots]{Name: "accounts:page", Source: "accountui/page.templ", Defaults: func(p Props) Props {
	if p.Brand == "" {
		p.Brand = "Cicadel"
	}
	return p
}, Validate: func(p Props, s Slots) error { return ui.Required("Title", p.Title) }, Body: page}
