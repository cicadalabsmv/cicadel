package kit

import (
	"fmt"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// BreadcrumbsProps configures Breadcrumbs navigation.
type BreadcrumbsProps struct {
	Label string
	Items []Breadcrumb
}

// Breadcrumbs renders an accessible breadcrumb trail.
var Breadcrumbs = ui.Definition[BreadcrumbsProps, ui.NoSlots]{
	Name:   "kit:breadcrumbs",
	Source: "ui/kit/structure.templ",
	Defaults: func(p BreadcrumbsProps) BreadcrumbsProps {
		if p.Label == "" {
			p.Label = "Breadcrumb"
		}
		return p
	},
	Validate: func(p BreadcrumbsProps, _ ui.NoSlots) error {
		for _, item := range p.Items {
			if err := ui.Required("Breadcrumb.Label", item.Label); err != nil {
				return err
			}
		}
		return nil
	},
	Body: breadcrumbsBody,
}

// PageHeaderProps configures PageHeader. Title is required.
type PageHeaderProps struct {
	Title       string
	Subtitle    string
	Breadcrumbs []Breadcrumb
}

// PageHeaderSlots provides an optional Actions slot beside the title.
type PageHeaderSlots struct {
	Actions ui.Content
}

// PageHeader renders breadcrumbs, the page H1 title, optional subtitle, and actions.
var PageHeader = ui.Definition[PageHeaderProps, PageHeaderSlots]{
	Name:   "kit:page_header",
	Source: "ui/kit/structure.templ",
	Validate: func(p PageHeaderProps, _ PageHeaderSlots) error {
		if err := ui.Required("Title", p.Title); err != nil {
			return err
		}
		for _, item := range p.Breadcrumbs {
			if err := ui.Required("Breadcrumb.Label", item.Label); err != nil {
				return err
			}
		}
		return nil
	},
	Body: pageHeaderBody,
}

// TabsProps configures horizontal navigation tabs.
type TabsProps struct {
	Label string
	Items []TabItem
}

// Tabs renders accessible navigation tabs with aria-current on the active item.
var Tabs = ui.Definition[TabsProps, ui.NoSlots]{
	Name:   "kit:tabs",
	Source: "ui/kit/structure.templ",
	Defaults: func(p TabsProps) TabsProps {
		if p.Label == "" {
			p.Label = "Tabs"
		}
		return p
	},
	Validate: func(p TabsProps, _ ui.NoSlots) error {
		for _, item := range p.Items {
			if err := ui.Required("TabItem.Label", item.Label); err != nil {
				return err
			}
			if err := ui.Required("TabItem.Href", item.Href); err != nil {
				return err
			}
		}
		return nil
	},
	Body: tabsBody,
}

// SectionProps configures Section.
type SectionProps struct {
	Title       string
	Description string
}

// SectionSlots requires Children and supports optional Actions.
type SectionSlots struct {
	Actions  ui.Content
	Children ui.Content
}

// Section groups related page content with an optional heading and action bar.
var Section = ui.Definition[SectionProps, SectionSlots]{
	Name:   "kit:section",
	Source: "ui/kit/structure.templ",
	Validate: func(_ SectionProps, s SectionSlots) error {
		if s.Children.Empty() {
			return ui.Required("Children slot", "")
		}
		return nil
	},
	Body: sectionBody,
}

// CardProps configures Card.
type CardProps struct {
	Title    string
	Subtitle string
	Compact  bool
}

// CardSlots requires Children and supports optional Header, Actions, and Footer.
type CardSlots struct {
	Header   ui.Content
	Actions  ui.Content
	Children ui.Content
	Footer   ui.Content
}

// Card renders a bordered surface container with optional header and footer.
var Card = ui.Definition[CardProps, CardSlots]{
	Name:   "kit:card",
	Source: "ui/kit/structure.templ",
	Validate: func(_ CardProps, s CardSlots) error {
		if s.Children.Empty() {
			return ui.Required("Children slot", "")
		}
		return nil
	},
	Body: cardBody,
}

// StatGridProps configures a responsive grid of KPI stat tiles.
type StatGridProps struct {
	Items   []StatItem
	Columns int // 1, 2, 3, or 4 (default 4)
}

// StatGrid renders KPI metric tiles in a responsive grid.
var StatGrid = ui.Definition[StatGridProps, ui.NoSlots]{
	Name:   "kit:stat_grid",
	Source: "ui/kit/structure.templ",
	Defaults: func(p StatGridProps) StatGridProps {
		if p.Columns == 0 {
			p.Columns = 4
		}
		return p
	},
	Validate: func(p StatGridProps, _ ui.NoSlots) error {
		switch p.Columns {
		case 1, 2, 3, 4:
		default:
			return fmt.Errorf("kit: StatGrid Columns must be 1..4, got %d", p.Columns)
		}
		for _, item := range p.Items {
			if err := ui.Required("StatItem.Label", item.Label); err != nil {
				return err
			}
			if err := ui.Required("StatItem.Value", item.Value); err != nil {
				return err
			}
			if err := validateTone(item.Tone); err != nil {
				return err
			}
		}
		return nil
	},
	Body: statGridBody,
}

func cardHeaderClass(compact bool) string {
	if compact {
		return "flex flex-wrap items-center justify-between gap-3 border-b border-border px-4 py-3"
	}
	return "flex flex-wrap items-center justify-between gap-3 border-b border-border px-5 py-4"
}

func cardBodyClass(compact bool) string {
	if compact {
		return "p-4"
	}
	return "p-5"
}

func cardFooterClass(compact bool) string {
	if compact {
		return "border-t border-border bg-surface-muted/50 px-4 py-2.5 text-sm text-ink-muted"
	}
	return "border-t border-border bg-surface-muted/50 px-5 py-3 text-sm text-ink-muted"
}

func statGridClass(cols int) string {
	switch cols {
	case 1:
		return "grid grid-cols-1 gap-4"
	case 2:
		return "grid grid-cols-1 gap-4 sm:grid-cols-2"
	case 3:
		return "grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3"
	default:
		return "grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4"
	}
}

func tabLinkClass(active bool) string {
	if active {
		return "inline-flex items-center border-b-2 border-brand px-1 py-2.5 text-sm font-medium text-brand"
	}
	return "inline-flex items-center border-b-2 border-transparent px-1 py-2.5 text-sm font-medium text-ink-muted hover:border-border hover:text-ink transition-colors"
}

func statDeltaClass(t Tone) string {
	switch t {
	case ToneBrand:
		return "text-xs font-medium text-brand"
	case ToneSuccess:
		return "text-xs font-medium text-emerald-700"
	case ToneWarning:
		return "text-xs font-medium text-amber-700"
	case ToneDanger:
		return "text-xs font-medium text-rose-700"
	default:
		return "text-xs font-medium text-ink-muted"
	}
}
