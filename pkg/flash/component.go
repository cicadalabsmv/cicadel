package flash

import (
	"fmt"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// ListProps holds messages returned by Messages.Pop.
type ListProps struct {
	// Label is the list's accessible name. Default "Messages".
	Label    string
	Messages []Message
}

// List renders messages as plain, escaped text in an unstyled list. Errors and
// warnings use role="alert"; other levels use role="status". Each item carries
// data-level for styling. Nothing is rendered when there are no messages.
var List = ui.Definition[ListProps, ui.NoSlots]{Name: "flash:list", Source: "flash/list.templ", Defaults: func(p ListProps) ListProps {
	if p.Label == "" {
		p.Label = "Messages"
	}
	return p
}, Validate: func(p ListProps, _ ui.NoSlots) error {
	for _, m := range p.Messages {
		switch m.Level {
		case Info, Success, Warning, Error:
		default:
			return fmt.Errorf("flash: unknown level %q", m.Level)
		}
	}
	return nil
}, Body: list}
