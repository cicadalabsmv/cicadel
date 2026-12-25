package templates

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestEscapingAndOverrides(t *testing.T) {
	e, err := New(nil, fstest.MapFS{"app/page.html": {Data: []byte(`project {{.}}`)}}, fstest.MapFS{"app/page.html": {Data: []byte(`app {{.}}`)}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Render("app/page.html", `<script>alert(1)</script>`)
	if err != nil || !strings.HasPrefix(string(b), "project ") || strings.Contains(string(b), "<script>") {
		t.Fatalf("%s %v", b, err)
	}
	if _, err = e.Render("missing", nil); err == nil {
		t.Fatal("missing template accepted")
	}
}
func BenchmarkRender(b *testing.B) {
	e, _ := New(nil, fstest.MapFS{"page.html": {Data: []byte(`<h1>{{.}}</h1>`)}})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := e.Render("page.html", "Hello"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestNamedLayoutAndHelpers(t *testing.T) {
	e, err := New(map[string]any{"url": func(name string) (string, error) { return "/articles/42", nil }}, fstest.MapFS{"articles/base.html": {Data: []byte(`{{define "articles/layout"}}<main>{{template "articles/card" .}}</main>{{end}}`)}, "articles/card.html": {Data: []byte(`{{define "articles/card"}}<a href="{{url "detail"}}">{{.}}</a>{{end}}`)}, "articles/page.html": {Data: []byte(`{{template "articles/layout" .}}`)}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Render("articles/page.html", "<Title>")
	if err != nil || string(b) != `<main><a href="/articles/42">&lt;Title&gt;</a></main>` {
		t.Fatalf("%s %v", b, err)
	}
}
