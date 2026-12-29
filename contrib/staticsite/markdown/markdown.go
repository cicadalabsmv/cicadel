// Package markdown provides safe-by-default Markdown rendering with Goldmark,
// Chroma v2 CSS-class syntax highlighting, GitHub-style heading IDs and TOC
// extraction, GitHub alerts, YAML frontmatter parsing, plain-text extraction,
// and customizable rendering hooks for code blocks, tables, images, headings,
// and blockquotes.
package markdown

import (
	"bytes"
	"fmt"
	stdhtml "html"
	"regexp"
	"strings"
	"unicode"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"go.yaml.in/yaml/v3"
)

// Options configures Markdown rendering and customizable element hooks.
type Options struct {
	// Unsafe allows raw HTML in Markdown sources. Defaults to false (safe).
	Unsafe bool
	// TOCStartLevel is the minimum heading level included in TOC (default 2).
	TOCStartLevel int
	// TOCEndLevel is the maximum heading level included in TOC (default 3).
	TOCEndLevel int
	// RenderHeading overrides heading HTML rendering when returning (html, true).
	RenderHeading func(HeadingContext) (string, bool)
	// RenderBlockquote overrides blockquote/alert HTML rendering when returning (html, true).
	RenderBlockquote func(BlockquoteContext) (string, bool)
	// RenderCodeBlock overrides fenced/indented code block HTML rendering when returning (html, true).
	RenderCodeBlock func(CodeBlockContext) (string, bool)
	// RenderTable overrides GFM table HTML rendering when returning (html, true).
	RenderTable func(TableContext) (string, bool)
	// RenderImage overrides image HTML rendering (e.g. inline SVG diagrams) when returning (html, true).
	RenderImage func(ImageContext) (string, bool)
	// TransformLink optionally rewrites link href destinations before rendering.
	TransformLink func(dest string) string
}

// HeadingContext describes a rendered Markdown heading.
type HeadingContext struct {
	Level     int
	ID        string
	PlainText string
	HTML      string
}

// BlockquoteContext describes a rendered blockquote or GitHub alert.
type BlockquoteContext struct {
	// IsAlert is true for [!NOTE], [!TIP], [!IMPORTANT], [!WARNING], [!CAUTION].
	IsAlert bool
	// AlertKind is the lowercase alert type ("note", "tip", "important", "warning", "caution").
	AlertKind string
	// AlertTitle is the optional custom title following [!KIND], or empty for default.
	AlertTitle string
	// BodyHTML is the rendered inner HTML of the blockquote/alert.
	BodyHTML string
}

// CodeBlockContext describes a fenced or indented code block.
type CodeBlockContext struct {
	Language    string
	Title       string
	Attrs       map[string]string
	Code        string
	Highlighted string
}

// TableCell describes a single rendered cell in a GFM table.
type TableCell struct {
	HTML      string
	PlainText string
	Align     string
}

// TableContext describes a parsed GFM table.
type TableContext struct {
	Headers [][]TableCell
	Rows    [][]TableCell
}

// ImageContext describes a Markdown image element.
type ImageContext struct {
	Destination string
	Alt         string
	Title       string
}

// TOCItem represents a heading entry in the extracted table of contents.
type TOCItem struct {
	Level    int       `json:"level"`
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Children []TOCItem `json:"children,omitempty"`
}

// Result holds the rendered HTML document and extracted metadata.
type Result struct {
	HTML    string    `json:"html"`
	TOC     []TOCItem `json:"toc,omitempty"`
	TOCHTML string    `json:"toc_html,omitempty"`
}

// Renderer compiles and renders Markdown documents with reusable configuration.
type Renderer struct {
	opts Options
}

// New constructs a Markdown Renderer with opts.
func New(opts Options) *Renderer {
	if opts.TOCStartLevel <= 0 {
		opts.TOCStartLevel = 2
	}
	if opts.TOCEndLevel <= 0 {
		opts.TOCEndLevel = 3
	}
	if opts.TOCEndLevel < opts.TOCStartLevel {
		opts.TOCEndLevel = opts.TOCStartLevel
	}
	return &Renderer{opts: opts}
}

// Render converts Markdown source into HTML along with extracted TOC items
// and rendered TOC HTML.
func (r *Renderer) Render(src string) (*Result, error) {
	source := []byte(src)
	md := newGoldmark(r.opts)
	pctx := parser.NewContext()
	doc := md.Parser().Parse(text.NewReader(source), parser.WithContext(pctx))

	// Assign deterministic GitHub-style heading IDs and collect TOC entries.
	idGen := newGitHubIDGenerator()
	var flatTOC []TOCItem
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		h, ok := n.(*ast.Heading)
		if !ok {
			return ast.WalkContinue, nil
		}
		plain := extractPlainText(h, source)
		var id string
		if rawID, ok := h.AttributeString("id"); ok {
			switch v := rawID.(type) {
			case []byte:
				id = strings.TrimSpace(string(v))
			case string:
				id = strings.TrimSpace(v)
			}
		}
		if id != "" {
			idGen.MarkUsed(id)
		} else {
			id = idGen.Generate(plain)
		}
		h.SetAttributeString("id", []byte(id))
		if h.Level >= r.opts.TOCStartLevel && h.Level <= r.opts.TOCEndLevel {
			flatTOC = append(flatTOC, TOCItem{
				Level: h.Level,
				ID:    id,
				Title: plain,
			})
		}
		return ast.WalkContinue, nil
	})

	// Apply optional link transformation on the AST before rendering.
	if r.opts.TransformLink != nil {
		_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			if link, ok := n.(*ast.Link); ok {
				link.Destination = []byte(r.opts.TransformLink(string(link.Destination)))
			}
			return ast.WalkContinue, nil
		})
	}

	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, source, doc); err != nil {
		return nil, err
	}

	nestedTOC := nestTOC(flatTOC)
	return &Result{
		HTML:    buf.String(),
		TOC:     nestedTOC,
		TOCHTML: renderTOCHTML(nestedTOC),
	}, nil
}

// Render is a convenience wrapper using New(opts).Render(src).
func Render(src string, opts Options) (*Result, error) {
	return New(opts).Render(src)
}

// HighlightCode highlights code using Chroma v2 with CSS classes enabled
// (matching .chroma, .line, .cl, .k, .s, etc.). Unknown languages gracefully
// fall back to plain text without error.
func HighlightCode(code, lang string) (string, error) {
	lexer := resolveLexer(lang)
	lexer = chroma.Coalesce(lexer)
	iterator, err := lexer.Tokenise(nil, code)
	if err != nil {
		return "", err
	}
	formatter := chromahtml.New(
		chromahtml.WithClasses(true),
		chromahtml.TabWidth(4),
	)
	var buf bytes.Buffer
	if err := formatter.Format(&buf, styles.Fallback, iterator); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func resolveLexer(lang string) chroma.Lexer {
	norm := strings.ToLower(strings.TrimSpace(lang))
	if norm == "" || norm == "text" || norm == "txt" || norm == "plain" || norm == "plaintext" {
		return lexers.Fallback
	}
	if l := lexers.Get(norm); l != nil {
		return l
	}
	return lexers.Fallback
}

// PlainText strips Markdown formatting and returns whitespace-normalized plain
// text suitable for full-text search indexing.
func PlainText(src string) string {
	source := []byte(src)
	md := goldmark.New(
		goldmark.WithExtensions(
			extension.Table,
			extension.Strikethrough,
			extension.Linkify,
		),
	)
	doc := md.Parser().Parse(text.NewReader(source))
	var b strings.Builder
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			switch n.Kind() {
			case ast.KindParagraph, ast.KindHeading, ast.KindListItem, ast.KindBlockquote, ast.KindFencedCodeBlock, ast.KindCodeBlock, extast.KindTableCell, extast.KindTableRow:
				b.WriteByte(' ')
			}
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Text:
			b.Write(v.Segment.Value(source))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		case *ast.CodeSpan:
			for c := v.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					b.Write(t.Segment.Value(source))
				}
			}
			b.WriteByte(' ')
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			lines := v.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				b.Write(seg.Value(source))
			}
			b.WriteByte(' ')
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock:
			lines := v.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				b.Write(seg.Value(source))
			}
			b.WriteByte(' ')
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// SplitFrontmatter splits leading YAML frontmatter delimited by "---" lines
// from the Markdown body.
func SplitFrontmatter(raw string) (yamlText, body string, ok bool) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", raw, false
	}
	rest := normalized[4:]
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		return rest[:idx], rest[idx+5:], true
	}
	if strings.HasSuffix(rest, "\n---") {
		return rest[:len(rest)-4], "", true
	}
	return "", raw, false
}

// ParseFrontmatter extracts and decodes YAML frontmatter into T using
// go.yaml.in/yaml/v3, returning the remaining Markdown body.
func ParseFrontmatter[T any](raw string) (meta T, body string, hasFrontmatter bool, err error) {
	fm, rest, ok := SplitFrontmatter(raw)
	if !ok {
		return meta, raw, false, nil
	}
	if err := yaml.Unmarshal([]byte(fm), &meta); err != nil {
		return meta, rest, true, fmt.Errorf("markdown: parse YAML frontmatter: %w", err)
	}
	return meta, rest, true, nil
}

func newGoldmark(opts Options) goldmark.Markdown {
	gmOpts := []goldmark.Option{
		goldmark.WithParserOptions(
			parser.WithAttribute(),
		),
		goldmark.WithExtensions(
			extension.Table,
			extension.Strikethrough,
			extension.Linkify,
			extension.TaskList,
		),
		goldmark.WithRendererOptions(
			renderer.WithNodeRenderers(
				util.Prioritized(&customRenderer{opts: opts}, 100),
			),
		),
	}
	if opts.Unsafe {
		gmOpts = append(gmOpts, goldmark.WithRendererOptions(gmhtml.WithUnsafe()))
	}
	return goldmark.New(gmOpts...)
}

type customRenderer struct {
	opts Options
}

func (cr *customRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, cr.renderHeading)
	reg.Register(ast.KindBlockquote, cr.renderBlockquote)
	reg.Register(ast.KindFencedCodeBlock, cr.renderFencedCodeBlock)
	reg.Register(ast.KindCodeBlock, cr.renderIndentedCodeBlock)
	reg.Register(ast.KindImage, cr.renderImage)
	reg.Register(extast.KindTable, cr.renderTable)
}

func (cr *customRenderer) renderChildrenHTML(source []byte, parent ast.Node) (string, error) {
	md := newInnerGoldmark(cr.opts)
	var buf bytes.Buffer
	for c := parent.FirstChild(); c != nil; c = c.NextSibling() {
		if err := md.Renderer().Render(&buf, source, c); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}

func newInnerGoldmark(opts Options) goldmark.Markdown {
	return newGoldmark(opts)
}

func (cr *customRenderer) renderHeading(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	h := n.(*ast.Heading)
	id := ""
	if rawID, ok := h.AttributeString("id"); ok {
		if b, ok := rawID.([]byte); ok {
			id = string(b)
		}
	}
	plain := extractPlainText(h, source)
	innerHTML, err := cr.renderChildrenHTML(source, h)
	if err != nil {
		return ast.WalkStop, err
	}

	if cr.opts.RenderHeading != nil {
		if custom, ok := cr.opts.RenderHeading(HeadingContext{
			Level:     h.Level,
			ID:        id,
			PlainText: plain,
			HTML:      innerHTML,
		}); ok {
			_, _ = w.WriteString(custom)
			if !strings.HasSuffix(custom, "\n") {
				_ = w.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		}
	}

	escID := stdhtml.EscapeString(id)
	escPlain := stdhtml.EscapeString(plain)
	fmt.Fprintf(w, `<h%d id="%s"><a class="anchor" href="#%s" aria-label="Link to %s">#</a>%s</h%d>`+"\n",
		h.Level, escID, escID, escPlain, innerHTML, h.Level)
	return ast.WalkSkipChildren, nil
}

var alertHeaderRe = regexp.MustCompile(`^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:[ \t]+([^\n]+))?$`)

var defaultAlertTitles = map[string]string{
	"note":      "Good to know",
	"tip":       "Tip",
	"important": "Important",
	"warning":   "Warning",
	"caution":   "Caution",
}

func (cr *customRenderer) renderBlockquote(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	bq := n.(*ast.Blockquote)
	ctx := BlockquoteContext{}

	// Inspect first paragraph for GitHub Alert syntax [!NOTE], [!TIP], etc.
	var bodyBuf bytes.Buffer
	md := newInnerGoldmark(cr.opts)

	firstChild := bq.FirstChild()
	var afterAlertNode ast.Node
	var isAlertFirstPara bool
	if para, ok := firstChild.(*ast.Paragraph); ok {
		var lineBuf strings.Builder
		var lastLineNode ast.Node
		allText := true
		for c := para.FirstChild(); c != nil; c = c.NextSibling() {
			t, ok := c.(*ast.Text)
			if !ok {
				allText = false
				break
			}
			lineBuf.Write(t.Segment.Value(source))
			lastLineNode = c
			if t.SoftLineBreak() || t.HardLineBreak() {
				break
			}
		}
		if allText && lastLineNode != nil {
			line := strings.TrimSpace(lineBuf.String())
			if m := alertHeaderRe.FindStringSubmatch(line); m != nil {
				ctx.IsAlert = true
				ctx.AlertKind = strings.ToLower(m[1])
				ctx.AlertTitle = strings.TrimSpace(m[2])
				isAlertFirstPara = true
				afterAlertNode = lastLineNode.NextSibling()
			}
		}
	}

	for c := bq.FirstChild(); c != nil; c = c.NextSibling() {
		if isAlertFirstPara && c == firstChild {
			if afterAlertNode != nil {
				bodyBuf.WriteString("<p>")
				for sc := afterAlertNode; sc != nil; sc = sc.NextSibling() {
					if err := md.Renderer().Render(&bodyBuf, source, sc); err != nil {
						return ast.WalkStop, err
					}
				}
				bodyBuf.WriteString("</p>\n")
			}
			continue
		}
		if err := md.Renderer().Render(&bodyBuf, source, c); err != nil {
			return ast.WalkStop, err
		}
	}
	ctx.BodyHTML = bodyBuf.String()

	if cr.opts.RenderBlockquote != nil {
		if custom, ok := cr.opts.RenderBlockquote(ctx); ok {
			_, _ = w.WriteString(custom)
			if !strings.HasSuffix(custom, "\n") {
				_ = w.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		}
	}

	if ctx.IsAlert {
		title := ctx.AlertTitle
		if title == "" {
			title = defaultAlertTitles[ctx.AlertKind]
			if title == "" {
				title = "Note"
			}
		}
		fmt.Fprintf(w, "<div class=\"callout callout-%s\" role=\"note\">\n  <p class=\"callout-title\">%s</p>\n  %s</div>\n",
			stdhtml.EscapeString(ctx.AlertKind), stdhtml.EscapeString(title), ctx.BodyHTML)
	} else {
		fmt.Fprintf(w, "<div class=\"callout callout-quote\" role=\"note\">%s</div>\n", ctx.BodyHTML)
	}
	return ast.WalkSkipChildren, nil
}

func (cr *customRenderer) renderFencedCodeBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	cb := n.(*ast.FencedCodeBlock)
	var codeBuf bytes.Buffer
	lines := cb.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		codeBuf.Write(seg.Value(source))
	}
	info := ""
	if cb.Info != nil {
		info = string(cb.Info.Segment.Value(source))
	}
	lang, attrs := parseCodeInfo(info)
	return cr.emitCodeBlock(w, lang, attrs, codeBuf.String())
}

func (cr *customRenderer) renderIndentedCodeBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	cb := n.(*ast.CodeBlock)
	var codeBuf bytes.Buffer
	lines := cb.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		codeBuf.Write(seg.Value(source))
	}
	return cr.emitCodeBlock(w, "", nil, codeBuf.String())
}

func (cr *customRenderer) emitCodeBlock(w util.BufWriter, lang string, attrs map[string]string, code string) (ast.WalkStatus, error) {
	highlighted, err := HighlightCode(code, lang)
	if err != nil {
		return ast.WalkStop, err
	}
	ctx := CodeBlockContext{
		Language:    lang,
		Title:       attrs["title"],
		Attrs:       attrs,
		Code:        code,
		Highlighted: highlighted,
	}
	if cr.opts.RenderCodeBlock != nil {
		if custom, ok := cr.opts.RenderCodeBlock(ctx); ok {
			_, _ = w.WriteString(custom)
			if !strings.HasSuffix(custom, "\n") {
				_ = w.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		}
	}
	_, _ = w.WriteString(highlighted)
	if !strings.HasSuffix(highlighted, "\n") {
		_ = w.WriteByte('\n')
	}
	return ast.WalkSkipChildren, nil
}

var codeAttrRe = regexp.MustCompile(`([A-Za-z0-9_-]+)=(?:"([^"]*)"|'([^']*)'|([^\s}]+))`)

func parseCodeInfo(info string) (string, map[string]string) {
	trimmed := strings.TrimSpace(info)
	if trimmed == "" {
		return "", nil
	}
	lang := trimmed
	rest := ""
	if idx := strings.IndexAny(trimmed, " \t{"); idx >= 0 {
		lang = strings.TrimSpace(trimmed[:idx])
		rest = strings.TrimSpace(trimmed[idx:])
	}
	attrs := map[string]string{}
	for _, m := range codeAttrRe.FindAllStringSubmatch(rest, -1) {
		val := m[2]
		if val == "" {
			val = m[3]
		}
		if val == "" {
			val = m[4]
		}
		attrs[m[1]] = val
	}
	return lang, attrs
}

func (cr *customRenderer) renderImage(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	img := n.(*ast.Image)
	dest := string(img.Destination)
	alt := extractPlainText(img, source)
	title := string(img.Title)

	if cr.opts.RenderImage != nil {
		if custom, ok := cr.opts.RenderImage(ImageContext{
			Destination: dest,
			Alt:         alt,
			Title:       title,
		}); ok {
			_, _ = w.WriteString(custom)
			return ast.WalkSkipChildren, nil
		}
	}

	safeDest := sanitizeImageURL(dest)
	if title != "" {
		fmt.Fprintf(w, `<img src="%s" alt="%s" title="%s" loading="lazy">`,
			stdhtml.EscapeString(safeDest), stdhtml.EscapeString(alt), stdhtml.EscapeString(title))
	} else {
		fmt.Fprintf(w, `<img src="%s" alt="%s" loading="lazy">`,
			stdhtml.EscapeString(safeDest), stdhtml.EscapeString(alt))
	}
	return ast.WalkSkipChildren, nil
}

func sanitizeImageURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "vbscript:") || strings.HasPrefix(lower, "data:text/html") {
		return ""
	}
	return trimmed
}

func (cr *customRenderer) renderTable(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	tbl := n.(*extast.Table)
	tctx := TableContext{}

	for section := tbl.FirstChild(); section != nil; section = section.NextSibling() {
		switch sec := section.(type) {
		case *extast.TableHeader:
			row, err := cr.collectTableCells(source, sec, tbl.Alignments)
			if err != nil {
				return ast.WalkStop, err
			}
			tctx.Headers = append(tctx.Headers, row)
		case *extast.TableRow:
			row, err := cr.collectTableCells(source, sec, tbl.Alignments)
			if err != nil {
				return ast.WalkStop, err
			}
			tctx.Rows = append(tctx.Rows, row)
		}
	}

	if cr.opts.RenderTable != nil {
		if custom, ok := cr.opts.RenderTable(tctx); ok {
			_, _ = w.WriteString(custom)
			if !strings.HasSuffix(custom, "\n") {
				_ = w.WriteByte('\n')
			}
			return ast.WalkSkipChildren, nil
		}
	}

	_, _ = w.WriteString("<div class=\"table-wrap\"><table>\n")
	if len(tctx.Headers) > 0 {
		_, _ = w.WriteString("  <thead>")
		for _, row := range tctx.Headers {
			_, _ = w.WriteString("<tr>")
			for _, cell := range row {
				if cell.Align != "" {
					fmt.Fprintf(w, `<th style="text-align: %s">%s</th>`, stdhtml.EscapeString(cell.Align), cell.HTML)
				} else {
					fmt.Fprintf(w, `<th>%s</th>`, cell.HTML)
				}
			}
			_, _ = w.WriteString("</tr>")
		}
		_, _ = w.WriteString("</thead>\n")
	}
	if len(tctx.Rows) > 0 {
		_, _ = w.WriteString("  <tbody>")
		for _, row := range tctx.Rows {
			_, _ = w.WriteString("<tr>")
			for _, cell := range row {
				if cell.Align != "" {
					fmt.Fprintf(w, `<td style="text-align: %s">%s</td>`, stdhtml.EscapeString(cell.Align), cell.HTML)
				} else {
					fmt.Fprintf(w, `<td>%s</td>`, cell.HTML)
				}
			}
			_, _ = w.WriteString("</tr>")
		}
		_, _ = w.WriteString("</tbody>\n")
	}
	_, _ = w.WriteString("</table></div>\n")
	return ast.WalkSkipChildren, nil
}

func (cr *customRenderer) collectTableCells(source []byte, row ast.Node, alignments []extast.Alignment) ([]TableCell, error) {
	var cells []TableCell
	idx := 0
	for c := row.FirstChild(); c != nil; c = c.NextSibling() {
		cell, ok := c.(*extast.TableCell)
		if !ok {
			continue
		}
		inner, err := cr.renderChildrenHTML(source, cell)
		if err != nil {
			return nil, err
		}
		align := ""
		if idx < len(alignments) {
			switch alignments[idx] {
			case extast.AlignLeft:
				align = "left"
			case extast.AlignCenter:
				align = "center"
			case extast.AlignRight:
				align = "right"
			}
		}
		cells = append(cells, TableCell{
			HTML:      inner,
			PlainText: extractPlainText(cell, source),
			Align:     align,
		})
		idx++
	}
	return cells, nil
}

func extractPlainText(node ast.Node, source []byte) string {
	var b strings.Builder
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Text:
			b.Write(v.Segment.Value(source))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		case *ast.CodeSpan:
			for c := v.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					b.Write(t.Segment.Value(source))
				}
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return strings.TrimSpace(b.String())
}

// gitHubIDGenerator produces GitHub-compatible heading slugs with duplicate
// suffixes (-1, -2, ...).
type gitHubIDGenerator struct {
	seen map[string]int
}

func newGitHubIDGenerator() *gitHubIDGenerator {
	return &gitHubIDGenerator{seen: make(map[string]int)}
}

func (g *gitHubIDGenerator) MarkUsed(id string) {
	if id == "" {
		return
	}
	if g.seen[id] == 0 {
		g.seen[id] = 1
	}
}

func (g *gitHubIDGenerator) Generate(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(heading)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	base := b.String()
	if base == "" {
		base = "heading"
	}
	n := g.seen[base]
	g.seen[base] = n + 1
	if n == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, n)
}

func nestTOC(flat []TOCItem) []TOCItem {
	if len(flat) == 0 {
		return nil
	}
	// First build a pointer tree so appends never invalidate pointers.
	type node struct {
		item     TOCItem
		children []*node
	}
	var rootNodes []*node
	var stack []*node
	for _, item := range flat {
		nd := &node{item: item}
		for len(stack) > 0 && stack[len(stack)-1].item.Level >= item.Level {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			rootNodes = append(rootNodes, nd)
		} else {
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, nd)
		}
		stack = append(stack, nd)
	}
	var freeze func(*node) TOCItem
	freeze = func(nd *node) TOCItem {
		out := nd.item
		if len(nd.children) > 0 {
			out.Children = make([]TOCItem, len(nd.children))
			for i, c := range nd.children {
				out.Children[i] = freeze(c)
			}
		}
		return out
	}
	roots := make([]TOCItem, len(rootNodes))
	for i, rn := range rootNodes {
		roots[i] = freeze(rn)
	}
	return roots
}

func renderTOCHTML(items []TOCItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<nav id="TableOfContents">`)
	writeTOCList(&b, items)
	b.WriteString(`</nav>`)
	return b.String()
}

func writeTOCList(b *strings.Builder, items []TOCItem) {
	b.WriteString("<ul>")
	for _, item := range items {
		fmt.Fprintf(b, `<li><a href="#%s">%s</a>`, stdhtml.EscapeString(item.ID), stdhtml.EscapeString(item.Title))
		if len(item.Children) > 0 {
			writeTOCList(b, item.Children)
		}
		b.WriteString("</li>")
	}
	b.WriteString("</ul>")
}
