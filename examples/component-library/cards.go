// Package cards is an independently installable example, not a published module.
package cards

import (
	"context"
	"embed"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"io"
	"io/fs"
)

//go:embed card.templ static
var resources embed.FS

type Props struct {
	Title      string
	Attributes ui.Attributes
}
type Slots struct{ Children, Footer ui.Content }

var Card = ui.Definition[Props, Slots]{Name: "cards:card", Source: "card.templ", Validate: func(p Props, s Slots) error {
	if err := ui.Required("Title", p.Title); err != nil {
		return err
	}
	if s.Children.Empty() {
		return ui.Required("Children slot", "")
	}
	_, err := ui.Merge(p.Attributes)
	return err
}, Body: card}

// New publishes static/card.css as the app's static file; hosts resolve its
// hashed URL with static.URL(ctx, "cards", "card.css").
func New() cicadel.App {
	public, err := fs.Sub(resources, "static")
	if err != nil {
		panic(err)
	}
	return cicadel.App{Name: "cards", Manifest: &cicadel.Manifest{Module: "example.com/cicadel-cards", Version: "v0.1.0", API: cicadel.AppAPIVersion}, Components: []ui.Export{Card.Export(1)}, Resources: resources, Static: public, ComponentAssets: []string{"card.css"}}
}

// invalid retains errors when a private body is called during development.
func invalid(err error) ui.Content { return ui.Fragment(errorComponent{err}) }

type errorComponent struct{ err error }

func (e errorComponent) Render(_ context.Context, _ io.Writer) error { return e.err }
