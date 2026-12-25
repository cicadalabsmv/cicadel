package paginate

import (
	"fmt"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// NavProps describes page navigation. Build it with Navigation.
type NavProps struct {
	// Label is the navigation landmark's accessible name. Default "Pagination".
	Label          string
	Previous, Next string
	Links          []Link
}

// Nav renders semantic, unstyled page navigation: a labelled nav landmark,
// rel=prev/next links and aria-current on the current page. It renders nothing
// visible beyond the list when there is a single page; omit it in that case.
var Nav = ui.Definition[NavProps, ui.NoSlots]{Name: "paginate:nav", Source: "paginate/nav.templ", Defaults: func(p NavProps) NavProps {
	if p.Label == "" {
		p.Label = "Pagination"
	}
	return p
}, Validate: func(p NavProps, _ ui.NoSlots) error {
	for _, link := range append([]Link{{URL: p.Previous}, {URL: p.Next}}, p.Links...) {
		if link.Gap || link.URL == "" {
			continue
		}
		if !strings.HasPrefix(link.URL, "?") {
			return fmt.Errorf("paginate: link %q must be a query-only relative URL", link.URL)
		}
	}
	return nil
}, Body: nav}

// Navigation builds NavProps for p, showing two pages either side of the
// current one and one page at each end.
func Navigation[T any](p Page[T]) NavProps {
	props := NavProps{Links: p.Links(2, 1)}
	if p.HasPrevious() {
		props.Previous = p.URL(p.Number - 1)
	}
	if p.HasNext() {
		props.Next = p.URL(p.Number + 1)
	}
	return props
}
