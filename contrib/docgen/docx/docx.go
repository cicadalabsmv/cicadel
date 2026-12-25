// Package docx fills {{placeholders}} in a Word (.docx) template.
//
// Word often splits typed text across several runs (<w:r>) because of
// spelling marks, revisions or formatting changes, so a placeholder such as
// {{name}} may be stored as "{{na" and "me}}" in two runs. Render reads the
// text of each paragraph as a whole, replaces every placeholder and writes the
// value into the run where the placeholder starts, so the value takes that
// run's formatting. Text around the placeholder keeps its own runs.
//
// Placeholders are {{name}} or {{name.field}}, with optional spaces inside the
// braces. Names are letters, digits and underscores, not starting with a
// digit. Values are XML-escaped; a newline becomes a line break and a tab a
// tab stop.
//
// A table row or paragraph that uses {{list.field}}, where data["list"] is a
// slice, is repeated once per element, and list.field reads the element's
// field (elements are maps with string keys, or structs). An empty slice
// removes the row or paragraph. One row or paragraph may repeat over only one
// list.
//
// Render processes the main document, headers, footers, footnotes and
// endnotes. Every other part of the package is copied unchanged. Templates
// are trusted input: they come from the application, not from users.
package docx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// ContentType is the media type of a .docx file.
const ContentType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"

// ErrMissing is wrapped by the error Render returns when the template uses a
// placeholder that data does not provide.
var ErrMissing = errors.New("docx: missing placeholder values")

// Data maps placeholder names to values. Values are formatted with fmt.Sprint
// (nil becomes empty). A slice value drives repeated rows and paragraphs.
type Data map[string]any

var placeholder = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*)\s*\}\}`)

var partName = regexp.MustCompile(`^word/(document|header[0-9]*|footer[0-9]*|footnotes|endnotes)\.xml$`)

// RenderBytes renders template, the bytes of a .docx file, with data.
func RenderBytes(template []byte, data Data) ([]byte, error) {
	var b bytes.Buffer
	if err := Render(&b, bytes.NewReader(template), int64(len(template)), data); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Render reads the .docx template from r (size bytes long), fills its
// placeholders from data and writes the result to w. When placeholders have
// no value, the document is still written, with those placeholders left as
// they are, and the returned error wraps ErrMissing and names them.
func Render(w io.Writer, r io.ReaderAt, size int64, data Data) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return fmt.Errorf("docx: read template: %w", err)
	}
	if !slices.ContainsFunc(zr.File, func(f *zip.File) bool { return f.Name == "word/document.xml" }) {
		return errors.New("docx: template has no word/document.xml")
	}
	rd := &renderer{data: data, missing: map[string]bool{}}
	zw := zip.NewWriter(w)
	for _, f := range zr.File {
		if !partName.MatchString(f.Name) {
			if err := zw.Copy(f); err != nil {
				return fmt.Errorf("docx: copy %s: %w", f.Name, err)
			}
			continue
		}
		out, err := rd.part(f)
		if err != nil {
			return fmt.Errorf("docx: %s: %w", f.Name, err)
		}
		h := f.FileHeader
		h.Method = zip.Deflate
		h.CompressedSize64, h.UncompressedSize64, h.CRC32 = 0, 0, 0
		fw, err := zw.CreateHeader(&h)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(fw, out); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if len(rd.missing) > 0 {
		names := make([]string, 0, len(rd.missing))
		for n := range rd.missing {
			names = append(names, n)
		}
		sort.Strings(names)
		return fmt.Errorf("%w: %s", ErrMissing, strings.Join(names, ", "))
	}
	return nil
}

type renderer struct {
	data    Data
	missing map[string]bool
}

func (rd *renderer) part(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	src, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	root, err := parse(string(src))
	if err != nil {
		return "", err
	}
	if err := rd.children(root, nil); err != nil {
		return "", err
	}
	var b strings.Builder
	root.write(&b)
	return b.String(), nil
}

// scope binds a list name to the element being rendered.
type scope struct {
	name   string
	item   any
	parent *scope
}

func (s *scope) bound(name string) (any, bool) {
	for ; s != nil; s = s.parent {
		if s.name == name {
			return s.item, true
		}
	}
	return nil, false
}

func (rd *renderer) children(n *node, sc *scope) error {
	out := make([]*node, 0, len(n.children))
	for _, c := range n.children {
		if c.kind == elemNode && (c.name == "w:tr" || c.name == "w:p") {
			list, err := rd.repeatList(c, sc)
			if err != nil {
				return err
			}
			if list != "" {
				items := reflect.ValueOf(rd.data[list])
				for i := range items.Len() {
					cl := c.clone()
					if err := rd.elem(cl, &scope{name: list, item: items.Index(i).Interface(), parent: sc}); err != nil {
						return err
					}
					out = append(out, cl)
				}
				continue
			}
		}
		if err := rd.elem(c, sc); err != nil {
			return err
		}
		out = append(out, c)
	}
	n.children = out
	return nil
}

func (rd *renderer) elem(n *node, sc *scope) error {
	if n.kind != elemNode {
		return nil
	}
	if n.name == "w:p" {
		rd.paragraph(n, sc)
	}
	return rd.children(n, sc)
}

// repeatList returns the unbound list that n's placeholders iterate over.
func (rd *renderer) repeatList(n *node, sc *scope) (string, error) {
	var list string
	var err error
	var visit func(*node)
	visit = func(m *node) {
		if m.kind != elemNode {
			return
		}
		if m.name == "w:p" {
			text := ""
			for _, t := range paragraphTexts(m) {
				text += t.text()
			}
			for _, sm := range placeholder.FindAllStringSubmatch(text, -1) {
				first, _, ok := strings.Cut(sm[1], ".")
				if !ok {
					continue
				}
				if _, b := sc.bound(first); b || !isList(rd.data[first]) {
					continue
				}
				if list != "" && list != first && err == nil {
					err = fmt.Errorf("one row or paragraph repeats over both %q and %q", list, first)
				}
				if list == "" {
					list = first
				}
			}
		}
		for _, c := range m.children {
			visit(c)
		}
	}
	visit(n)
	return list, err
}

func isList(v any) bool {
	if v == nil {
		return false
	}
	k := reflect.TypeOf(v).Kind()
	return (k == reflect.Slice || k == reflect.Array) && reflect.TypeOf(v).Elem().Kind() != reflect.Uint8
}

func (rd *renderer) lookup(name string, sc *scope) (string, bool) {
	parts := strings.Split(name, ".")
	v, ok := sc.bound(parts[0])
	if !ok {
		if v, ok = rd.data[parts[0]]; !ok {
			return "", false
		}
	}
	for _, p := range parts[1:] {
		if v, ok = field(v, p); !ok {
			return "", false
		}
	}
	if v == nil {
		return "", true
	}
	return fmt.Sprint(v), true
}

func field(v any, name string) (any, bool) {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil, false
		}
		e := rv.MapIndex(reflect.ValueOf(name).Convert(rv.Type().Key()))
		if !e.IsValid() {
			return nil, false
		}
		return e.Interface(), true
	case reflect.Struct:
		f, ok := rv.Type().FieldByName(name)
		if !ok || !f.IsExported() {
			return nil, false
		}
		return rv.FieldByIndex(f.Index).Interface(), true
	}
	return nil, false
}

// paragraph replaces the placeholders in p's own text runs.
func (rd *renderer) paragraph(p *node, sc *scope) {
	ts := paragraphTexts(p)
	if len(ts) == 0 {
		return
	}
	texts := make([]string, len(ts))
	starts := make([]int, len(ts))
	var all strings.Builder
	for i, t := range ts {
		starts[i] = all.Len()
		texts[i] = t.text()
		all.WriteString(texts[i])
	}
	matches := placeholder.FindAllStringSubmatchIndex(all.String(), -1)
	if len(matches) == 0 {
		return
	}
	// locate maps an offset in the paragraph text to a run and an offset in
	// it. Empty runs share their start with the next run, so the last run
	// starting at or before off is the one containing it.
	locate := func(off int) (int, int) {
		i := sort.Search(len(starts), func(i int) bool { return starts[i] > off }) - 1
		return i, off - starts[i]
	}
	changed := make([]bool, len(ts))
	// Replace from the end so earlier offsets stay valid.
	for k := len(matches) - 1; k >= 0; k-- {
		m := matches[k]
		name := all.String()[m[2]:m[3]]
		value, ok := rd.lookup(name, sc)
		if !ok {
			rd.missing[name] = true
			continue
		}
		ti, os := locate(m[0])
		tj, oe := locate(m[1] - 1)
		oe++
		if ti == tj {
			texts[ti] = texts[ti][:os] + value + texts[ti][oe:]
		} else {
			texts[ti] = texts[ti][:os] + value
			for x := ti + 1; x < tj; x++ {
				texts[x] = ""
				changed[x] = true
			}
			texts[tj] = texts[tj][oe:]
			changed[tj] = true
		}
		changed[ti] = true
	}
	for i, t := range ts {
		if changed[i] {
			*t = node{kind: rawNode, raw: runText(texts[i])}
		}
	}
}

// paragraphTexts returns the <w:t> elements of p, excluding those of
// paragraphs nested in it (text boxes).
func paragraphTexts(p *node) []*node {
	var out []*node
	var visit func(*node)
	visit = func(n *node) {
		for _, c := range n.children {
			if c.kind != elemNode || c.name == "w:p" {
				continue
			}
			if c.name == "w:t" {
				out = append(out, c)
				continue
			}
			visit(c)
		}
	}
	visit(p)
	return out
}

// runText returns run content for s: text, line breaks and tabs.
func runText(s string) string {
	var b strings.Builder
	seg := func(s string) {
		if s == "" {
			return
		}
		b.WriteString(`<w:t xml:space="preserve">`)
		_ = xml.EscapeText(&b, []byte(s))
		b.WriteString(`</w:t>`)
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			seg(s[start:i])
			b.WriteString(`<w:br/>`)
			start = i + 1
		case '\t':
			seg(s[start:i])
			b.WriteString(`<w:tab/>`)
			start = i + 1
		}
	}
	seg(s[start:])
	if b.Len() == 0 {
		return `<w:t xml:space="preserve"></w:t>`
	}
	return b.String()
}

// A minimal XML tree that writes back exactly what it read, so namespaces,
// prefixes and markup Render does not touch stay byte-for-byte identical.

type nodeKind int

const (
	rawNode  nodeKind = iota // text, comment, CDATA, processing instruction
	elemNode                 // element; raw is the start tag
)

type node struct {
	kind     nodeKind
	name     string
	raw      string
	end      string
	children []*node
}

func (n *node) write(b *strings.Builder) {
	b.WriteString(n.raw)
	for _, c := range n.children {
		c.write(b)
	}
	b.WriteString(n.end)
}

func (n *node) clone() *node {
	c := *n
	c.children = make([]*node, len(n.children))
	for i, ch := range n.children {
		c.children[i] = ch.clone()
	}
	return &c
}

// text returns the unescaped character data of n.
func (n *node) text() string {
	var b strings.Builder
	for _, c := range n.children {
		if c.kind == rawNode && !strings.HasPrefix(c.raw, "<") {
			b.WriteString(c.raw)
		}
	}
	return html.UnescapeString(b.String())
}

func parse(s string) (*node, error) {
	root := &node{kind: elemNode}
	stack := []*node{root}
	add := func(n *node) {
		top := stack[len(stack)-1]
		top.children = append(top.children, n)
	}
	for i := 0; i < len(s); {
		if s[i] != '<' {
			j := strings.IndexByte(s[i:], '<')
			if j < 0 {
				j = len(s) - i
			}
			add(&node{kind: rawNode, raw: s[i : i+j]})
			i += j
			continue
		}
		var end string
		switch rest := s[i:]; {
		case strings.HasPrefix(rest, "<!--"):
			end = "-->"
		case strings.HasPrefix(rest, "<![CDATA["):
			end = "]]>"
		case strings.HasPrefix(rest, "<?"):
			end = "?>"
		case strings.HasPrefix(rest, "<!"):
			end = ">"
		}
		if end != "" {
			j := strings.Index(s[i:], end)
			if j < 0 {
				return nil, errors.New("unterminated markup")
			}
			add(&node{kind: rawNode, raw: s[i : i+j+len(end)]})
			i += j + len(end)
			continue
		}
		j := tagEnd(s, i)
		if j < 0 {
			return nil, errors.New("unterminated tag")
		}
		tag := s[i:j]
		i = j
		if strings.HasPrefix(tag, "</") {
			name := strings.TrimSpace(tag[2 : len(tag)-1])
			top := stack[len(stack)-1]
			if len(stack) == 1 || top.name != name {
				return nil, fmt.Errorf("unexpected </%s>", name)
			}
			top.end = tag
			stack = stack[:len(stack)-1]
			continue
		}
		name := tag[1 : len(tag)-1]
		if k := strings.IndexAny(name, " \t\r\n/"); k >= 0 {
			name = name[:k]
		}
		n := &node{kind: elemNode, name: name, raw: tag}
		add(n)
		if !strings.HasSuffix(tag, "/>") {
			stack = append(stack, n)
		}
	}
	if len(stack) != 1 {
		return nil, fmt.Errorf("unclosed <%s>", stack[len(stack)-1].name)
	}
	return root, nil
}

// tagEnd returns the index just past the '>' closing the tag at s[i],
// skipping quoted attribute values, or -1.
func tagEnd(s string, i int) int {
	var quote byte
	for j := i + 1; j < len(s); j++ {
		switch c := s[j]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return j + 1
		}
	}
	return -1
}
