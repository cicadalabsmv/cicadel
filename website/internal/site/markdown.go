package site

import (
	"errors"
	"fmt"
	stdhtml "html"
	"path"
	"regexp"
	"strings"

	"github.com/cicadalabsmv/cicadel/contrib/staticsite/markdown"
)

const siteBaseURL = "https://cicadel.dev"
const repoGitHubURL = "https://github.com/cicadalabsmv/cicadel"

var (
	reScheme      = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	reFencedBlock = regexp.MustCompile("(?ms)^```[^\\n]*\\n.*?^```[^\\n]*$")
	reInlineCode  = regexp.MustCompile("`+[^`\\n]*`+")
	reImage       = regexp.MustCompile(`!\[([^\]]*)\]\(([^\s)]+)\)`)
	reLink        = regexp.MustCompile(`\[([^\]]+)\]\(([^\s)]+)\)`)
	reFirstH1     = regexp.MustCompile(`^# .+\n`)
	reHeadingLine = regexp.MustCompile(`(?m)^# (.+)$`)
)

var languageLabels = map[string]string{
	"sh":      "Terminal",
	"bash":    "Terminal",
	"shell":   "Terminal",
	"console": "Terminal",
	"go":      "Go",
	"templ":   "templ",
	"text":    "Text",
	"json":    "JSON",
	"sql":     "SQL",
	"css":     "CSS",
	"html":    "HTML",
	"yaml":    "YAML",
	"toml":    "TOML",
	"js":      "JavaScript",
	"python":  "Python",
}

// rewriteLinks rewrites relative Markdown links and images outside fenced code
// blocks and inline code spans, preserving exact parity with the original
// documentation export pipeline.
func rewriteLinks(text, source string, routes map[string]string, ref string, isDir func(string) bool, imagesMode string) string {
	refOrMain := ref
	if refOrMain == "" {
		refOrMain = "main"
	}

	rewriteProse := func(block string) string {
		codeSpans := reInlineCode.FindAllStringIndex(block, -1)
		inCode := func(pos int) bool {
			for _, sp := range codeSpans {
				if sp[0] < pos && pos < sp[1] {
					return true
				}
			}
			return false
		}

		// Pass 1: rewrite images.
		block = replaceSubmatches(block, reImage, func(start int, full string, groups []string) string {
			if inCode(start) {
				return full
			}
			alt, dest := groups[0], groups[1]
			if imagesMode == "source" && strings.HasPrefix(dest, "/") && !strings.HasPrefix(dest, "//") {
				return "![" + alt + "](" + siteBaseURL + dest + ")"
			}
			if imagesMode == "keep" || reScheme.MatchString(dest) || strings.HasPrefix(dest, "/") {
				return full
			}
			target := path.Clean(path.Join(path.Dir(source), dest))
			return "![" + alt + "](" + repoGitHubURL + "/blob/" + refOrMain + "/" + target + ")"
		})

		// Pass 2: recompute inline code spans and rewrite non-image links.
		codeSpans = reInlineCode.FindAllStringIndex(block, -1)
		block = replaceSubmatches(block, reLink, func(start int, full string, groups []string) string {
			if start > 0 && block[start-1] == '!' {
				return full
			}
			if inCode(start) {
				return full
			}
			label, dest := groups[0], groups[1]
			if reScheme.MatchString(dest) || strings.HasPrefix(dest, "#") || strings.HasPrefix(dest, "/") {
				return full
			}
			p, anchor, hasAnchor := strings.Cut(dest, "#")
			target := path.Clean(path.Join(path.Dir(source), p))
			url := routes[target]
			if url == "" {
				kind := "blob"
				if isDir != nil && isDir(target) {
					kind = "tree"
				}
				url = repoGitHubURL + "/" + kind + "/" + refOrMain + "/" + target
			}
			if hasAnchor {
				return "[" + label + "](" + url + "#" + anchor + ")"
			}
			return "[" + label + "](" + url + ")"
		})
		return block
	}

	// Split text around fenced code blocks so literal examples stay untouched.
	locs := reFencedBlock.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return rewriteProse(text)
	}
	var out strings.Builder
	out.Grow(len(text) + 128)
	last := 0
	for _, loc := range locs {
		if loc[0] > last {
			out.WriteString(rewriteProse(text[last:loc[0]]))
		}
		out.WriteString(text[loc[0]:loc[1]])
		last = loc[1]
	}
	if last < len(text) {
		out.WriteString(rewriteProse(text[last:]))
	}
	return out.String()
}

func replaceSubmatches(s string, re *regexp.Regexp, fn func(start int, full string, groups []string) string) string {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s) + 64)
	last := 0
	for _, m := range matches {
		out.WriteString(s[last:m[0]])
		groups := make([]string, 0, len(m)/2-1)
		for i := 2; i < len(m); i += 2 {
			if m[i] >= 0 && m[i+1] >= 0 {
				groups = append(groups, s[m[i]:m[i+1]])
			} else {
				groups = append(groups, "")
			}
		}
		out.WriteString(fn(m[0], s[m[0]:m[1]], groups))
		last = m[1]
	}
	out.WriteString(s[last:])
	return out.String()
}

// wrapChromaHighlight wraps markdown.HighlightCode output in the exact
// .highlight / <pre tabindex="0" class="chroma"><code class="language-..." data-lang="...">
// markup expected by style.css, home.css, syntax.css, and app.js.
func wrapChromaHighlight(highlighted, lang string) string {
	normLang := strings.TrimSpace(lang)
	if normLang == "" {
		normLang = "text"
	}
	escLang := stdhtml.EscapeString(normLang)
	openPrefix := `<pre class="chroma"><code>`
	replacement := fmt.Sprintf(`<div class="highlight"><pre tabindex="0" class="chroma"><code class="language-%s" data-lang="%s">`, escLang, escLang)
	if strings.HasPrefix(highlighted, openPrefix) {
		return replacement + strings.TrimPrefix(highlighted, openPrefix) + `</div>`
	}
	return `<div class="highlight">` + highlighted + `</div>`
}

// highlightShowcaseBlock renders a Chroma-highlighted showcase code block for
// the homepage with exact .codeblock / .code-caption / .copy-code markup.
func highlightShowcaseBlock(file, lang, code string) (string, error) {
	highlighted, err := markdown.HighlightCode(code, lang)
	if err != nil {
		return "", err
	}
	wrapped := wrapChromaHighlight(highlighted, lang)
	escFile := stdhtml.EscapeString(file)
	return fmt.Sprintf(`<div class="codeblock">
  <div class="code-caption">
    <span class="code-lang">%s</span>
    <button type="button" class="copy-code" aria-label="Copy %s">
      <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V5a1 1 0 0 0-1-1H5a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h3"/></svg>
      <span>Copy</span>
    </button>
  </div>
  %s
</div>`, escFile, escFile, wrapped), nil
}

// renderGuideMarkdown converts a version-rewritten Markdown guide (with its
// leading H1 already stripped) into HTML and TOC using contrib/staticsite/markdown.
func renderGuideMarkdown(src, version, source string, diagrams map[string]map[string]string) (*markdown.Result, error) {
	var missingDiagramErr error
	isBenchmark := source == "docs/benchmarks.md"

	opts := markdown.Options{
		Unsafe:        false,
		TOCStartLevel: 2,
		TOCEndLevel:   3,
		RenderCodeBlock: func(ctx markdown.CodeBlockContext) (string, bool) {
			lang := strings.TrimSpace(ctx.Language)
			if lang == "" {
				lang = "text"
			}
			caption := ctx.Title
			if caption == "" {
				if lbl, ok := languageLabels[lang]; ok {
					caption = lbl
				} else {
					caption = lang
				}
			}
			wrapped := wrapChromaHighlight(ctx.Highlighted, lang)
			html := fmt.Sprintf(`<div class="codeblock">
<div class="code-caption"><span class="code-lang lang-%s">%s</span><button class="copy-code" type="button" aria-label="Copy code"><svg viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V5a1 1 0 0 0-1-1H5a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h3"/></svg><span>Copy</span></button></div>
%s
</div>`, stdhtml.EscapeString(lang), stdhtml.EscapeString(caption), wrapped)
			return html, true
		},
		RenderImage: func(ctx markdown.ImageContext) (string, bool) {
			dest := ctx.Destination
			if strings.HasPrefix(dest, "diagrams/") && strings.HasSuffix(dest, ".svg") {
				name := strings.TrimSuffix(path.Base(dest), ".svg")
				svg := ""
				if m := diagrams[version]; m != nil {
					svg = m[name]
				}
				if svg == "" {
					if m := diagrams["dev"]; m != nil {
						svg = m[name]
					}
				}
				if svg == "" {
					missingDiagramErr = fmt.Errorf("diagram %q not found for version %q (referenced from %s)", name, version, source)
					return "", true
				}
				var b strings.Builder
				b.WriteString(`<figure class="diagram">`)
				b.WriteString(svg)
				if ctx.Title != "" {
					b.WriteString(`<figcaption>`)
					b.WriteString(stdhtml.EscapeString(ctx.Title))
					b.WriteString(`</figcaption>`)
				}
				b.WriteString(`</figure>`)
				return b.String(), true
			}
			return "", false
		},
		RenderTable: func(ctx markdown.TableContext) (string, bool) {
			if !isBenchmark {
				return "", false
			}
			var b strings.Builder
			b.WriteString(`<div class="table-wrap benchmark-table"><table>`)
			b.WriteString("\n  <thead>")
			for _, row := range ctx.Headers {
				b.WriteString("<tr>")
				for _, cell := range row {
					if cell.Align != "" {
						fmt.Fprintf(&b, `<th style="text-align: %s">%s</th>`, stdhtml.EscapeString(cell.Align), cell.HTML)
					} else {
						fmt.Fprintf(&b, `<th>%s</th>`, cell.HTML)
					}
				}
				b.WriteString("</tr>")
			}
			b.WriteString("</thead>\n  <tbody>")
			for _, row := range ctx.Rows {
				b.WriteString("<tr>")
				for i, cell := range row {
					if cell.Align != "" {
						fmt.Fprintf(&b, `<td style="text-align: %s">`, stdhtml.EscapeString(cell.Align))
					} else {
						b.WriteString(`<td>`)
					}
					if i > 0 && len(ctx.Headers) > 0 && i < len(ctx.Headers[0]) {
						fmt.Fprintf(&b, `<span class="metric-label" aria-hidden="true">%s</span><span>%s</span>`, ctx.Headers[0][i].HTML, cell.HTML)
					} else {
						b.WriteString(cell.HTML)
					}
					b.WriteString(`</td>`)
				}
				b.WriteString("</tr>")
			}
			b.WriteString("</tbody>\n</table></div>\n")
			return b.String(), true
		},
	}

	res, err := markdown.Render(src, opts)
	if err != nil {
		return nil, err
	}
	if missingDiagramErr != nil {
		return nil, missingDiagramErr
	}
	if res == nil {
		return nil, errors.New("markdown renderer returned nil result")
	}
	return res, nil
}
