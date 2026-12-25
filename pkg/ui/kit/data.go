package kit

import (
	"fmt"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// EmptyStateProps configures EmptyState. Title is required.
type EmptyStateProps struct {
	Title       string
	Description string
}

// EmptyStateSlots provides optional Icon and Actions slots.
type EmptyStateSlots struct {
	Icon    ui.Content
	Actions ui.Content
}

// EmptyState renders a centered empty-state placeholder with optional actions.
var EmptyState = ui.Definition[EmptyStateProps, EmptyStateSlots]{
	Name:   "kit:empty_state",
	Source: "ui/kit/data.templ",
	Validate: func(p EmptyStateProps, _ EmptyStateSlots) error {
		return ui.Required("Title", p.Title)
	},
	Body: emptyStateBody,
}

// PaginationProps wraps paginate.NavProps with optional htmx swap attributes.
type PaginationProps struct {
	Nav       paginate.NavProps
	HXTarget  string
	HXSwap    string
	HXPushURL string
}

// PaginationFrom builds PaginationProps from a paginate.Page[T].
func PaginationFrom[T any](p paginate.Page[T]) PaginationProps {
	return PaginationProps{Nav: paginate.Navigation(p)}
}

// Pagination renders styled page navigation matching paginate.Nav semantics.
var Pagination = ui.Definition[PaginationProps, ui.NoSlots]{
	Name:   "kit:pagination",
	Source: "ui/kit/data.templ",
	Defaults: func(p PaginationProps) PaginationProps {
		if p.Nav.Label == "" {
			p.Nav.Label = "Pagination"
		}
		return p
	},
	Validate: func(p PaginationProps, _ ui.NoSlots) error {
		for _, link := range append([]paginate.Link{{URL: p.Nav.Previous}, {URL: p.Nav.Next}}, p.Nav.Links...) {
			if link.Gap || link.URL == "" {
				continue
			}
			if !strings.HasPrefix(link.URL, "?") {
				return fmt.Errorf("kit: pagination link %q must be a query-only relative URL", link.URL)
			}
		}
		return nil
	},
	Body: paginationBody,
}

// DetailListProps configures DetailList.
type DetailListProps struct {
	Items   []DetailItem
	Columns int // 1 (default) or 2
}

// DetailList renders a key-value definition list for model detail views.
var DetailList = ui.Definition[DetailListProps, ui.NoSlots]{
	Name:   "kit:detail_list",
	Source: "ui/kit/data.templ",
	Defaults: func(p DetailListProps) DetailListProps {
		if p.Columns == 0 {
			p.Columns = 1
		}
		return p
	},
	Validate: func(p DetailListProps, _ ui.NoSlots) error {
		if p.Columns != 1 && p.Columns != 2 {
			return fmt.Errorf("kit: DetailList Columns must be 1 or 2, got %d", p.Columns)
		}
		for _, item := range p.Items {
			if err := ui.Required("DetailItem.Label", item.Label); err != nil {
				return err
			}
		}
		return nil
	},
	Body: detailListBody,
}

// CardGridProps configures CardGrid.
type CardGridProps struct {
	ID         string
	Columns    int // 1..4 (default 3)
	Empty      bool
	EmptyTitle string
	EmptyBody  string
}

// CardGridSlots holds grid items, an optional custom Empty fallback, and Pagination.
type CardGridSlots struct {
	Children   ui.Content
	Empty      ui.Content
	Pagination ui.Content
}

// CardGrid renders a responsive grid of cards with empty-state and pagination support.
var CardGrid = ui.Definition[CardGridProps, CardGridSlots]{
	Name:   "kit:card_grid",
	Source: "ui/kit/data.templ",
	Defaults: func(p CardGridProps) CardGridProps {
		if p.Columns == 0 {
			p.Columns = 3
		}
		if p.EmptyTitle == "" {
			p.EmptyTitle = "Nothing here yet"
		}
		return p
	},
	Validate: func(p CardGridProps, _ CardGridSlots) error {
		switch p.Columns {
		case 1, 2, 3, 4:
			return nil
		default:
			return fmt.Errorf("kit: CardGrid Columns must be 1..4, got %d", p.Columns)
		}
	},
	Body: cardGridBody,
}

// DataTableProps configures DataTable.
type DataTableProps struct {
	ID         string
	Caption    string
	Columns    []Column
	Empty      bool
	EmptyTitle string
	EmptyBody  string
}

// DataTableSlots accepts compiled <tr> rows, an optional Empty fallback, and Pagination.
type DataTableSlots struct {
	Rows       ui.Content
	Empty      ui.Content
	Pagination ui.Content
}

// DataTable renders a responsive, sortable table with empty-state and pagination support.
var DataTable = ui.Definition[DataTableProps, DataTableSlots]{
	Name:   "kit:data_table",
	Source: "ui/kit/data.templ",
	Defaults: func(p DataTableProps) DataTableProps {
		if p.EmptyTitle == "" {
			p.EmptyTitle = "No results found"
		}
		return p
	},
	Validate: func(p DataTableProps, _ DataTableSlots) error {
		for _, col := range p.Columns {
			if err := ui.Required("Column.Label", col.Label); err != nil {
				return err
			}
			switch strings.ToLower(col.SortDir) {
			case "", "asc", "desc", "ascending", "descending":
			default:
				return fmt.Errorf("kit: unknown SortDir %q", col.SortDir)
			}
		}
		return nil
	},
	Body: dataTableBody,
}

// SearchFilterBarProps configures SearchFilterBar.
type SearchFilterBarProps struct {
	Action      string
	SearchName  string
	SearchValue string
	Placeholder string
	SearchLabel string
	Filters     []FilterOption
	OrderName   string
	OrderValue  string
	SubmitLabel string
	ResetHref   string
	ResetLabel  string
	HXGet       string
	HXTarget    string
	HXPushURL   string
	HXSwap      string
}

// SearchFilterBar renders an accessible GET search and filter bar with optional htmx attributes.
var SearchFilterBar = ui.Definition[SearchFilterBarProps, ui.NoSlots]{
	Name:   "kit:search_filter_bar",
	Source: "ui/kit/data.templ",
	Defaults: func(p SearchFilterBarProps) SearchFilterBarProps {
		if p.SearchName == "" {
			p.SearchName = "q"
		}
		if p.SearchLabel == "" {
			p.SearchLabel = "Search"
		}
		if p.Placeholder == "" {
			p.Placeholder = "Search..."
		}
		if p.OrderName == "" {
			p.OrderName = "o"
		}
		if p.SubmitLabel == "" {
			p.SubmitLabel = "Apply"
		}
		if p.ResetLabel == "" {
			p.ResetLabel = "Clear"
		}
		return p
	},
	Validate: func(p SearchFilterBarProps, _ ui.NoSlots) error {
		for _, f := range p.Filters {
			if err := ui.Required("FilterOption.Name", f.Name); err != nil {
				return err
			}
			if err := ui.Required("FilterOption.Label", f.Label); err != nil {
				return err
			}
		}
		return nil
	},
	Body: searchFilterBarBody,
}

func cardGridClass(cols int) string {
	switch cols {
	case 1:
		return "grid grid-cols-1 gap-4"
	case 2:
		return "grid grid-cols-1 gap-4 sm:grid-cols-2"
	case 4:
		return "grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4"
	default:
		return "grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3"
	}
}

func detailListClass(cols int) string {
	if cols == 2 {
		return "grid grid-cols-1 divide-y divide-border rounded-card border border-border bg-surface sm:grid-cols-2 sm:divide-y-0"
	}
	return "divide-y divide-border rounded-card border border-border bg-surface"
}

func detailItemClass(cols int) string {
	if cols == 2 {
		return "px-5 py-4 sm:border-b sm:border-border space-y-1"
	}
	return "grid grid-cols-1 gap-1 px-5 py-4 sm:grid-cols-3 sm:gap-4"
}

func paginationPageClass(current bool) string {
	if current {
		return "inline-flex min-w-9 items-center justify-center rounded-lg bg-brand px-3 py-1.5 text-sm font-medium text-brand-fg"
	}
	return "inline-flex min-w-9 items-center justify-center rounded-lg border border-border bg-surface px-3 py-1.5 text-sm font-medium text-ink hover:bg-surface-muted transition-colors"
}

func sortIndicator(dir string) string {
	switch sortAria(dir) {
	case "ascending":
		return "↑"
	case "descending":
		return "↓"
	default:
		return "↕"
	}
}
