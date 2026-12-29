package markdown_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/contrib/staticsite/markdown"
)

func TestMarkdownRenderingAlertsTOCChromaAndSafeDefault(t *testing.T) {
	src := `# Page Title

Intro paragraph with <script>alert("xss")</script> raw HTML.

## Getting Started

> [!NOTE]
> Use recorded migrations in production.

> [!WARNING] Custom Title
> Never run AutoMigrate.

> Plain quote block.

### Installing CLI

` + "```go title=\"main.go\"\npackage main\n\nfunc main() {}\n```" + `

### Custom Language Fallback

` + "```templ\ntempl Hello(name string) {\n\t<h1>{ name }</h1>\n}\n```" + `

## Custom Heading {#custom-anchor}

Paragraph under custom anchor.

## Getting Started

Duplicate heading tests GitHub-style -1 suffix.

| Metric | Value |
| :--- | ---: |
| Latency | 12ms |

![Architecture diagram](diagrams/arch.svg "System overview")
![Photo](photo.png)
`

	res, err := markdown.Render(src, markdown.Options{})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	// Safe default: raw <script> must NOT appear unescaped.
	if strings.Contains(res.HTML, "<script>") {
		t.Fatalf("unsafe raw HTML leaked into output:\n%s", res.HTML)
	}

	// GitHub-style heading IDs + anchor links + duplicate -1 suffix + explicit {#id}.
	if !strings.Contains(res.HTML, `<h2 id="getting-started"><a class="anchor" href="#getting-started" aria-label="Link to Getting Started">#</a>Getting Started</h2>`) {
		t.Errorf("missing expected heading markup:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<h2 id="custom-anchor"><a class="anchor" href="#custom-anchor" aria-label="Link to Custom Heading">#</a>Custom Heading</h2>`) {
		t.Errorf("missing explicit custom heading id markup:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<h2 id="getting-started-1">`) {
		t.Errorf("missing deduplicated heading id getting-started-1:\n%s", res.HTML)
	}

	// TOC extraction (H2-H3 by default, excluding H1).
	if len(res.TOC) != 3 {
		t.Fatalf("expected 3 top-level TOC items, got %+v", res.TOC)
	}
	if res.TOC[1].ID != "custom-anchor" || res.TOC[1].Title != "Custom Heading" {
		t.Fatalf("unexpected custom-anchor TOC item: %+v", res.TOC[1])
	}
	if res.TOC[0].ID != "getting-started" || len(res.TOC[0].Children) != 2 {
		t.Fatalf("unexpected TOC structure: %+v", res.TOC)
	}
	if !strings.Contains(res.TOCHTML, `<nav id="TableOfContents"><ul><li><a href="#getting-started">Getting Started</a><ul><li><a href="#installing-cli">Installing CLI</a></li>`) {
		t.Errorf("unexpected TOC HTML:\n%s", res.TOCHTML)
	}

	// GitHub Alerts and regular blockquote.
	if !strings.Contains(res.HTML, `<div class="callout callout-note" role="note">`) || !strings.Contains(res.HTML, `<p class="callout-title">Good to know</p>`) {
		t.Errorf("missing NOTE alert markup:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<div class="callout callout-warning" role="note">`) || !strings.Contains(res.HTML, `<p class="callout-title">Custom Title</p>`) {
		t.Errorf("missing custom WARNING alert markup:\n%s", res.HTML)
	}
	if !strings.Contains(res.HTML, `<div class="callout callout-quote" role="note">`) {
		t.Errorf("missing regular blockquote callout:\n%s", res.HTML)
	}

	// Chroma CSS classes (.chroma, .line, .cl, .kn/.kd).
	if !strings.Contains(res.HTML, `class="chroma"`) || !strings.Contains(res.HTML, `class="line"`) || !strings.Contains(res.HTML, `class="cl"`) {
		t.Errorf("missing Chroma CSS classes:\n%s", res.HTML)
	}

	// Default table-wrap and alignment.
	if !strings.Contains(res.HTML, `<div class="table-wrap"><table>`) || !strings.Contains(res.HTML, `style="text-align: right"`) {
		t.Errorf("missing table-wrap or alignment:\n%s", res.HTML)
	}

	// Default image loading="lazy".
	if !strings.Contains(res.HTML, `<img src="photo.png" alt="Photo" loading="lazy">`) {
		t.Errorf("missing lazy img tag:\n%s", res.HTML)
	}
}

func TestMarkdownCustomHooks(t *testing.T) {
	src := "```go title=\"server.go\"\npackage main\n```\n\n| Name | Score |\n| --- | --- |\n| Go | 100 |\n\n![Flow](diagrams/flow.svg \"Request flow\")\n\n[Guide](guide.md)\n"

	res, err := markdown.Render(src, markdown.Options{
		RenderCodeBlock: func(ctx markdown.CodeBlockContext) (string, bool) {
			return fmt.Sprintf(`<div class="codeblock"><div class="code-caption"><span class="code-lang lang-%s">%s</span></div>%s</div>`,
				ctx.Language, ctx.Title, ctx.Highlighted), true
		},
		RenderTable: func(ctx markdown.TableContext) (string, bool) {
			return fmt.Sprintf(`<div class="table-wrap benchmark-table" data-rows="%d" data-col0="%s"></div>`,
				len(ctx.Rows), ctx.Headers[0][0].PlainText), true
		},
		RenderImage: func(ctx markdown.ImageContext) (string, bool) {
			if strings.HasPrefix(ctx.Destination, "diagrams/") && strings.HasSuffix(ctx.Destination, ".svg") {
				return fmt.Sprintf(`<figure class="diagram"><svg data-src="%s"></svg><figcaption>%s</figcaption></figure>`,
					ctx.Destination, ctx.Title), true
			}
			return "", false
		},
		TransformLink: func(dest string) string {
			if strings.HasSuffix(dest, ".md") {
				return "/en/dev/" + strings.TrimSuffix(dest, ".md") + "/"
			}
			return dest
		},
	})
	if err != nil {
		t.Fatalf("Render with hooks: %v", err)
	}

	checks := []string{
		`<div class="codeblock"><div class="code-caption"><span class="code-lang lang-go">server.go</span></div>`,
		`<div class="table-wrap benchmark-table" data-rows="1" data-col0="Name"></div>`,
		`<figure class="diagram"><svg data-src="diagrams/flow.svg"></svg><figcaption>Request flow</figcaption></figure>`,
		`href="/en/dev/guide/"`,
	}
	for _, want := range checks {
		if !strings.Contains(res.HTML, want) {
			t.Errorf("hook output missing %q:\n%s", want, res.HTML)
		}
	}
}

func TestHighlightCodePlainTextAndFrontmatter(t *testing.T) {
	highlighted, err := markdown.HighlightCode("func main() {}", "go")
	if err != nil {
		t.Fatalf("HighlightCode go: %v", err)
	}
	if !strings.Contains(highlighted, `class="chroma"`) || !strings.Contains(highlighted, `class="kd"`) {
		t.Fatalf("unexpected Go highlight output:\n%s", highlighted)
	}

	// Unknown language must fall back gracefully without error.
	fallback, err := markdown.HighlightCode("hello world", "unknownlang_xyz")
	if err != nil || !strings.Contains(fallback, "hello world") {
		t.Fatalf("HighlightCode fallback failed: err=%v out=%q", err, fallback)
	}

	// PlainText for search indexing.
	plain := markdown.PlainText("# Hello **Cicadel**\n\nVisit [docs](/docs/) and run `cicadel static build`.\n")
	if plain != "Hello Cicadel Visit docs and run cicadel static build ." && plain != "Hello Cicadel Visit docs and run cicadel static build." {
		t.Fatalf("unexpected PlainText: %q", plain)
	}

	// YAML Frontmatter parsing.
	type docMeta struct {
		Title string   `yaml:"title"`
		Tags  []string `yaml:"tags"`
	}
	raw := "---\ntitle: Static Sites\ntags:\n  - go\n  - ssg\n---\n# Body\n\nHello.\n"
	meta, body, hasFM, err := markdown.ParseFrontmatter[docMeta](raw)
	if err != nil || !hasFM {
		t.Fatalf("ParseFrontmatter: hasFM=%v err=%v", hasFM, err)
	}
	if meta.Title != "Static Sites" || len(meta.Tags) != 2 || meta.Tags[0] != "go" {
		t.Fatalf("unexpected frontmatter meta: %+v", meta)
	}
	if strings.TrimSpace(body) != "# Body\n\nHello." {
		t.Fatalf("unexpected frontmatter body: %q", body)
	}
}
