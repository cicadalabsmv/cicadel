package site

import (
	"fmt"
	"math"
	"strings"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

const defaultMetaDescription = "Cicadel pairs Django’s full-stack batteries with Go’s speed and hosting economics: recorded migrations, zero-broker PostgreSQL River queues, typed UI components, and video-first agentic browser E2E review."

// ShellProps supplies all shared layout metadata for Shell.
type ShellProps struct {
	Version        string
	Audience       string
	Title          string
	Description    string
	CanonicalURL   string
	RelPermalink   string
	BodyClass      string
	IsOverview     bool
	HasMarkdownAlt bool
	LLMPrefix      string
	Versions       []VersionOption
	NavGroups      []NavGroupView
}

func (p ShellProps) pageTitle() string {
	if p.IsOverview {
		return "Cicadel " + p.Version + " documentation"
	}
	return p.Title + " | Cicadel"
}

func (p ShellProps) metaDescription() string {
	if strings.TrimSpace(p.Description) != "" {
		return p.Description
	}
	return defaultMetaDescription
}

func (p ShellProps) searchPlaceholder() string {
	if p.Version == "dev" {
		return "Search dev docs…"
	}
	return "Search v" + p.Version + " docs…"
}

func (p ShellProps) bundleLabel() string {
	if p.Audience == "framework" {
		return "Full framework bundle"
	}
	return "Full application bundle"
}

// VersionOption represents one entry in the #version select menu.
type VersionOption struct {
	Name     string
	Label    string
	URL      string
	Selected bool
}

// NavGroupView represents one sidebar navigation group.
type NavGroupView struct {
	Slug     string
	Title    string
	Audience string
	Open     bool
	Pages    []NavPageView
}

// NavPageView represents one page link inside a sidebar navigation group.
type NavPageView struct {
	Title   string
	URL     string
	Current bool
}

// HomeProps holds all data rendered on the /en/{version}/ overview page.
type HomeProps struct {
	Version           string
	WorkflowsURL      string
	HasWorkflowsGuide bool
	CicadaCols        int
	CicadaArt         string
	CicadaShell       string
	ShowcaseSteps     []ShowcaseStepView
	MigrationBlock    string
	Benchmarks        []BenchmarkRowView
}

// ShowcaseStepView represents one tab and panel in the homepage showcase.
type ShowcaseStepView struct {
	ID         string
	Number     string
	Name       string
	Selected   bool
	TabIndex   string
	CodeHTML   string
}

// BenchmarkRowView holds pre-formatted values for one row of the homepage
// benchmark table.
type BenchmarkRowView struct {
	Name        string
	Config      string
	Highlighted bool
	Multiplier  string
	Size        float64
	RPSLabel    string
	P95Label    string
}

// SectionProps holds data for section list pages (/, /en/, /en/{version}/{group}/).
type SectionProps struct {
	Version   string
	Title     string
	IntroHTML string
	Cards     []CardLink
}

// CardLink is one card in a section's .card-grid.
type CardLink struct {
	Title string
	URL   string
}

// GuideProps holds data for a single guide page (/en/{version}/{group}/{slug}/).
type GuideProps struct {
	Version      string
	GroupTitle   string
	Title        string
	RelPermalink string
	Source       string
	SourceRef    string
	BodyHTML     string
	TOCHTML      string
	Prev         *PagerLink
	Next         *PagerLink
}

// PagerLink is a previous or next guide link at the bottom of a guide page.
type PagerLink struct {
	Title string
	URL   string
}

func sidebarHomeClass(isOverview bool) string {
	if isOverview {
		return "sidebar-home is-active"
	}
	return "sidebar-home"
}

func navGroupClass(audience string) string {
	if audience == "framework" {
		return "nav-group is-framework"
	}
	return "nav-group"
}

func rowHighlightClass(highlighted bool) string {
	if highlighted {
		return "highlighted"
	}
	return ""
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func reviewCLICommands() string {
	return `# 1. Verify workflow specs, RBAC parity, and role catalogs
cicadel workflows check --strict

# 2. Record per-role chaptered review videos across desktop & mobile
cicadel e2e record --viewport desktop,iphone,pixel

# 3. Export branded showcase videos from the exact same E2E tests
cicadel e2e record --profile showcase --theme emerald \
  --frame-style iphone --brand "Acme" --font ./brand.ttf`
}

func logoMark() ui.Content {
	return ui.Fragment(templ.Raw(`<svg class="logo" viewBox="0 0 1840 1533" aria-hidden="true"><use href="/cicada.svg#mark"/></svg>`))
}

func trustedHTML(s string) ui.Content {
	return ui.Fragment(templ.Raw(s))
}

// formatIntComma formats a rounded integer with comma thousands separators
// (e.g. 11217.6 -> "11,218").
func formatIntComma(v float64) string {
	n := int64(math.Round(v))
	neg := n < 0
	if neg {
		n = -n
	}
	raw := fmt.Sprintf("%d", n)
	if len(raw) <= 3 {
		if neg {
			return "-" + raw
		}
		return raw
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}
