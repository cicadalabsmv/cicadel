// Package kit provides Cicadel's first-party, token-themed Tailwind v4
// component library and application shells built on ui.Definition[Props, Slots].
package kit

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// Tone represents a semantic visual intent mapped to theme tokens.
type Tone string

const (
	ToneNeutral Tone = "neutral"
	ToneBrand   Tone = "brand"
	ToneSuccess Tone = "success"
	ToneWarning Tone = "warning"
	ToneDanger  Tone = "danger"
)

func normalizeTone(t, fallback Tone) Tone {
	if t == "" {
		return fallback
	}
	return t
}

func validateTone(t Tone) error {
	switch t {
	case "", ToneNeutral, ToneBrand, ToneSuccess, ToneWarning, ToneDanger:
		return nil
	default:
		return fmt.Errorf("kit: unknown tone %q", t)
	}
}

// NavItem describes a navigation link in AppShell or MarketingShell.
// Active highlighting checks Active first, then urls.Current(ctx) against
// RouteName, then urls.Namespace(ctx) against Namespace.
type NavItem struct {
	Label     string
	Href      string
	RouteName string
	Namespace string
	Active    bool
}

// Breadcrumb describes one step in a Breadcrumbs trail.
type Breadcrumb struct {
	Label string
	Href  string
}

// TabItem describes a single navigation tab.
type TabItem struct {
	Label  string
	Href   string
	Active bool
}

// StatItem describes a single KPI metric tile in StatGrid.
type StatItem struct {
	Label string
	Value string
	Delta string
	Tone  Tone
}

// DetailItem describes a label/value pair in DetailList.
// When Content is non-empty, it renders instead of Value.
type DetailItem struct {
	Label   string
	Value   string
	Content ui.Content
}

// Column configures a DataTable header cell, with optional sorting links.
type Column struct {
	Key      string
	Label    string
	Sortable bool
	SortURL  string
	SortDir  string
}

// FilterOption configures a select filter in SearchFilterBar.
type FilterOption struct {
	Name    string
	Label   string
	Value   string
	Choices []forms.Choice
}

// ShellConfig holds shared project chrome configuration passed to shells.
type ShellConfig struct {
	Brand      string
	BrandHref  string
	Stylesheet string
	Lang       string
	Dir        string
	Nav        []NavItem
	AccountNav []NavItem
	FooterText string
}

// HiddenInput defines a hidden form field name/value pair.
type HiddenInput struct {
	Name  string
	Value string
}

func navActive(ctx context.Context, item NavItem) bool {
	if item.Active {
		return true
	}
	if item.RouteName != "" && urls.Current(ctx) == item.RouteName {
		return true
	}
	if item.Namespace != "" && urls.Namespace(ctx) == item.Namespace {
		return true
	}
	return false
}

func navHref(ctx context.Context, item NavItem) (string, error) {
	if item.Href != "" {
		return item.Href, nil
	}
	if item.RouteName != "" {
		return urls.Reverse(ctx, item.RouteName)
	}
	return "", nil
}

func validateNavItems(items []NavItem) error {
	for _, item := range items {
		if err := ui.Required("NavItem.Label", item.Label); err != nil {
			return err
		}
		if item.Href == "" && item.RouteName == "" {
			return ui.Required("NavItem.Href", "")
		}
	}
	return nil
}

func validateMessages(messages []flash.Message) error {
	for _, m := range messages {
		switch m.Level {
		case flash.Info, flash.Success, flash.Warning, flash.Error:
		default:
			return fmt.Errorf("kit: unknown flash level %q", m.Level)
		}
	}
	return nil
}

func initials(name string) string {
	fields := strings.Fields(name)
	if len(fields) == 0 {
		return "?"
	}
	first, _ := utf8.DecodeRuneInString(fields[0])
	if len(fields) == 1 {
		return string(unicode.ToUpper(first))
	}
	last, _ := utf8.DecodeRuneInString(fields[len(fields)-1])
	return string([]rune{unicode.ToUpper(first), unicode.ToUpper(last)})
}

func sortAria(dir string) string {
	switch strings.ToLower(dir) {
	case "asc", "ascending":
		return "ascending"
	case "desc", "descending":
		return "descending"
	default:
		return ""
	}
}
