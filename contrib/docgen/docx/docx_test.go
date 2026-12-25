package docx

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"
)

const wns = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

func build(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml", "word/header1.xml", "word/footer1.xml", "word/styles.xml"} {
		body, ok := parts[name]
		if !ok {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func doc(body string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<w:document ` + wns + `><w:body>` + body + `</w:body></w:document>`
}

func read(t *testing.T, docx []byte, name string) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(docx), int64(len(docx)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name == name {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			return string(b)
		}
	}
	t.Fatalf("no %s", name)
	return ""
}

var tagRE = regexp.MustCompile(`<w:br/>|<w:tab/>|</w:p>|<[^>]*>`)

// plain returns the visible text: paragraphs end with "|", breaks are "\n".
func plain(xml string) string {
	s := tagRE.ReplaceAllStringFunc(xml, func(tag string) string {
		switch tag {
		case "<w:br/>":
			return "\n"
		case "<w:tab/>":
			return "\t"
		case "</w:p>":
			return "|"
		}
		return ""
	})
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&#34;", `"`, "&#39;", "'").Replace(strings.TrimSpace(s[strings.Index(s, "\n")+1:]))
}

func TestSplitRunsKeepFirstRunFormatting(t *testing.T) {
	tpl := build(t, map[string]string{
		"word/document.xml": doc(`<w:p><w:r><w:t xml:space="preserve">Dear </w:t></w:r>` +
			`<w:r><w:rPr><w:b/></w:rPr><w:t>{{ cust</w:t></w:r><w:proofErr w:type="spellStart"/>` +
			`<w:r><w:rPr><w:i/></w:rPr><w:t>omer_</w:t></w:r><w:r><w:t>name }</w:t></w:r>` +
			`<w:r><w:rPr><w:u w:val="single"/></w:rPr><w:t>}, welcome</w:t></w:r></w:p>`),
		"word/styles.xml": `<styles/>`,
	})
	out, err := RenderBytes(tpl, Data{"customer_name": `Ali & "Co" <x>`})
	if err != nil {
		t.Fatal(err)
	}
	xml := read(t, out, "word/document.xml")
	if got := plain(xml); got != `Dear Ali & "Co" <x>, welcome|` {
		t.Fatalf("text %q", got)
	}
	if !strings.Contains(xml, `<w:rPr><w:b/></w:rPr><w:t xml:space="preserve">Ali &amp; &#34;Co&#34; &lt;x&gt;</w:t>`) {
		t.Fatalf("value not in first run with its formatting: %s", xml)
	}
	if !strings.Contains(xml, `<w:u w:val="single"/></w:rPr><w:t xml:space="preserve">, welcome</w:t>`) {
		t.Fatalf("trailing text lost its run: %s", xml)
	}
	if read(t, out, "word/styles.xml") != `<styles/>` {
		t.Fatal("other parts must be copied unchanged")
	}
}

func TestHeadersFootersMultipleAndNewlines(t *testing.T) {
	part := func(root, body string) string { return `<w:` + root + ` ` + wns + `>` + body + `</w:` + root + `>` }
	tpl := build(t, map[string]string{
		"word/document.xml": doc(`<w:p><w:r><w:t>{{a}}-{{b}}{{</w:t></w:r><w:r><w:t>a}}</w:t></w:r></w:p>` +
			`<w:p><w:r><w:t>{{address}}</w:t></w:r></w:p><w:p><w:r><w:t>{not} {{ }} {{9x}}</w:t></w:r></w:p>`),
		"word/header1.xml": part("hdr", `<w:p><w:r><w:t>Invoice {{inv</w:t></w:r><w:r><w:t>oice.number}}</w:t></w:r></w:p>`),
		"word/footer1.xml": part("ftr", `<w:p><w:r><w:t>Page footer {{company}}</w:t></w:r></w:p>`),
	})
	out, err := RenderBytes(tpl, Data{
		"a": 1, "b": nil, "address": "Line 1\nLine 2\tTabbed",
		"invoice": map[string]any{"number": "INV-0042"}, "company": "Acme {{a}}",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := plain(read(t, out, "word/document.xml")); got != "1-1|Line 1\nLine 2\tTabbed|{not} {{ }} {{9x}}|" {
		t.Fatalf("document %q", got)
	}
	if got := plain(read(t, out, "word/header1.xml")); got != "Invoice INV-0042|" {
		t.Fatalf("header %q", got)
	}
	if got := plain(read(t, out, "word/footer1.xml")); got != "Page footer Acme {{a}}|" {
		t.Fatalf("values must not be expanded again: %q", got)
	}
}

func TestRepeatedRowsAndParagraphs(t *testing.T) {
	cell := func(s string) string { return `<w:tc><w:p><w:r><w:t>` + s + `</w:t></w:r></w:p></w:tc>` }
	type item struct {
		Name string
		Qty  int
	}
	tpl := build(t, map[string]string{"word/document.xml": doc(
		`<w:tbl><w:tr>` + cell("Item") + cell("Qty") + `</w:tr>` +
			`<w:tr>` + cell("{{items.Na</w:t></w:r><w:r><w:t>me}}") + cell("{{items.Qty}} for {{customer}}") + `</w:tr></w:tbl>` +
			`<w:p><w:r><w:t>- {{notes.text}}</w:t></w:r></w:p><w:p><w:r><w:t>{{empty.x}}</w:t></w:r></w:p><w:p><w:r><w:t>end</w:t></w:r></w:p>`)})
	out, err := RenderBytes(tpl, Data{
		"customer": "Ali",
		"items":    []item{{"Pen", 2}, {"Book", 1}},
		"notes":    []map[string]string{{"text": "first"}, {"text": "second"}},
		"empty":    []map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	xml := read(t, out, "word/document.xml")
	if got := plain(xml); got != "Item|Qty|Pen|2 for Ali|Book|1 for Ali|- first|- second|end|" {
		t.Fatalf("text %q", got)
	}
	if strings.Count(xml, "<w:tr>") != 3 {
		t.Fatal("expected header plus two rows")
	}
}

func TestMissingAndErrors(t *testing.T) {
	tpl := build(t, map[string]string{"word/document.xml": doc(`<w:p><w:r><w:t>{{known}} {{unknown}} {{known.deep}}</w:t></w:r></w:p>`)})
	var b bytes.Buffer
	err := Render(&b, bytes.NewReader(tpl), int64(len(tpl)), Data{"known": "k"})
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "known.deep, unknown") {
		t.Fatalf("err %v", err)
	}
	if got := plain(read(t, b.Bytes(), "word/document.xml")); got != "k {{unknown}} {{known.deep}}|" {
		t.Fatalf("partial %q", got)
	}

	two := build(t, map[string]string{"word/document.xml": doc(`<w:p><w:r><w:t>{{a.x}}{{b.x}}</w:t></w:r></w:p>`)})
	if _, err := RenderBytes(two, Data{"a": []int{1}, "b": []int{1}}); err == nil {
		t.Fatal("two lists in one paragraph must fail")
	}
	if _, err := RenderBytes([]byte("not a zip"), nil); err == nil {
		t.Fatal("accepted non-zip")
	}
	if _, err := RenderBytes(build(t, map[string]string{"word/styles.xml": "<x/>"}), nil); err == nil {
		t.Fatal("accepted zip without document")
	}
	if _, err := RenderBytes(build(t, map[string]string{"word/document.xml": "<w:p><w:r></w:p>"}), nil); err == nil {
		t.Fatal("accepted malformed XML")
	}
}

func TestParseRoundTrip(t *testing.T) {
	src := `<?xml version="1.0"?><!-- c > --><a x="1>2" y='q'><![CDATA[<b>]]><b/>t &amp; u</a>`
	root, err := parse(src)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	root.write(&b)
	if b.String() != src {
		t.Fatalf("round trip %q", b.String())
	}
}
