package ui_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/a-h/templ"
	templruntime "github.com/a-h/templ/runtime"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	form "github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/ui/internal/fixture"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func render(t *testing.T, c ui.Content) string {
	t.Helper()
	b, e := (ui.Renderer{}).Render(t.Context(), c)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func TestCompositionEscapingAndSlots(t *testing.T) {
	attack := `</title><script>alert("x")</script>&`
	attrs, err := ui.Merge(ui.Attributes{{"class", "base shared"}, {"data-label", attack}, {"disabled", false}}, ui.Attributes{{"class", "shared custom"}, {"disabled", true}, {"aria-label", attack}})
	if err != nil {
		t.Fatal(err)
	}
	body := ui.Fragment(fixture.Card(attack, ui.Text(attack), ui.Fragment(fixture.Link("javascript:alert(1)", attack)), attrs))
	html := render(t, layout.Page.Call(layout.Props{Title: attack}, layout.Slots{Children: body, Header: ui.Text("Header"), Footer: ui.Text("Footer")}))
	for _, want := range []string{`class="base shared custom"`, `disabled`, `aria-label="&lt;/title&gt;`, `about:invalid#TemplFailedSanitizationURL`, `<header>Header</header>`, `<footer>Footer</footer>`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s: %s", want, html)
		}
	}
	if strings.Contains(html, "<script>") || strings.Contains(html, `href="javascript:`) {
		t.Fatal(html)
	}
}
func TestAttributes(t *testing.T) {
	for _, name := range []string{"onclick", "style", "srcdoc", "srcset", "hx-get", "xmlns", "data-\"x", "HREF"} {
		if _, err := ui.Merge(ui.Attributes{{name, "x"}}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, value := range []string{"javascript:alert(1)", "data:text/html,x", "//evil.test", "https:\\evil.test", " javaScript:x", "java\nscript:x"} {
		for _, key := range []string{"href", "src", "data-url", "data-href"} {
			if _, err := ui.Merge(ui.Attributes{{key, value}}); err == nil {
				t.Errorf("accepted %s %q", key, value)
			}
		}
	}
	for _, value := range []string{"/path?q=x&y=z", "https://example.com", "mailto:a@example.com", "#fragment", ""} {
		if _, err := ui.URL(value); err != nil {
			t.Errorf("%q: %v", value, err)
		}
	}
	if _, err := ui.Merge(ui.Attributes{{"disabled", "false"}}); err == nil {
		t.Fatal("string boolean")
	}
	if _, err := ui.Merge(ui.Attributes{{"title", true}}); err == nil {
		t.Fatal("boolean string")
	}
	a, _ := ui.Merge(ui.Attributes{{"id", "one"}}, ui.Attributes{{"id", "two"}})
	if a["id"] != "two" {
		t.Fatal(a)
	}
}
func TestForms(t *testing.T) {
	html := render(t, ui.Group(form.Field.Call(form.FieldProps{ID: "title", Name: "title", Label: "Title", Value: `"><script>`, Error: "Required", Required: true}, ui.NoSlots{}), form.CSRF.Call(form.CSRFProps{Token: `"secret`}, ui.NoSlots{})))
	for _, want := range []string{`for="title"`, `id="title"`, `aria-invalid="true"`, `aria-describedby="title-error"`, `id="title-error"`, `name="csrf_token"`, `value="&#34;secret"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s: %s", want, html)
		}
	}
	if strings.Contains(html, "<script>") {
		t.Fatal(html)
	}
	if _, err := (ui.Renderer{}).Render(t.Context(), form.CSRF.Call(form.CSRFProps{}, ui.NoSlots{})); err == nil {
		t.Fatal("missing token accepted")
	}
}
func TestFailureAtomicityAndStacks(t *testing.T) {
	cause := errors.New("broken child")
	child := ui.Fragment(fixture.Broken(func() (string, error) { return "", cause }))
	content := layout.Page.Call(layout.Props{Title: "test"}, layout.Slots{Children: child})
	w := httptest.NewRecorder()
	w.Header().Set("X-Test", "kept")
	err := (ui.Renderer{}).HTML(t.Context(), w, 201, content)
	var d *ui.Diagnostic
	if !errors.As(err, &d) || !errors.Is(err, cause) || len(d.Stack) < 3 || d.Line < 1 || d.Column < 1 || !strings.Contains(d.File, "view.templ") {
		t.Fatalf("%+v", err)
	}
	if w.Body.Len() != 0 || w.Code != 200 || w.Header().Get("Content-Type") != "" {
		t.Fatalf("committed: %+v", w)
	}
	if _, err = (ui.Renderer{MaxBytes: 4}).Render(t.Context(), ui.Text("12345")); err == nil {
		t.Fatal("limit ignored")
	}
	if _, err = (ui.Renderer{MaxDepth: 8}).Render(t.Context(), ui.Fragment(fixture.Recurse())); err == nil || !strings.Contains(err.Error(), "depth limit") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = (ui.Renderer{}).Render(ctx, content); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestWriterFailure(t *testing.T) {
	if err := fixture.Text("x").Render(t.Context(), failWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

type props struct {
	Title string
	Count int
}
type slots struct{ Children, Footer ui.Content }

func definition() ui.Definition[props, slots] {
	return ui.Definition[props, slots]{Name: "cards:card", Defaults: func(p props) props {
		if p.Count == 0 {
			p.Count = 1
		}
		return p
	}, Validate: func(p props, s slots) error {
		if err := ui.Required("Title", p.Title); err != nil {
			return err
		}
		if s.Children.Empty() {
			return fmt.Errorf("required slot Children")
		}
		return nil
	}, Body: func(p props, s slots) templ.Component {
		return fixture.Card(fmt.Sprintf("%s:%d", p.Title, p.Count), s.Children, s.Footer, nil)
	}}
}
func TestRegistryOverrides(t *testing.T) {
	base := definition()
	lib := ui.Library{Namespace: "cards", Components: []ui.Export{base.Export(1)}}
	replacement := base
	replacement.Body = func(p props, s slots) templ.Component {
		return fixture.Card("override "+p.Title, s.Children, s.Footer, nil)
	}
	r, err := ui.NewRegistry([]ui.Library{lib}, []ui.Export{replacement.Override(1)})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := ui.Resolve(r, base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(render(t, resolved.Call(props{Title: "ok"}, slots{Children: ui.Text("child"), Footer: ui.Text("footer")})), "override ok") {
		t.Fatal("override ignored")
	}
	for _, args := range []struct {
		p props
		s slots
	}{{props{}, slots{Children: ui.Text("x")}}, {props{Title: "x"}, slots{}}} {
		if _, err := (ui.Renderer{}).Render(t.Context(), resolved.Call(args.p, args.s)); err == nil {
			t.Fatal("required contract lost")
		}
	}
	incompatible := ui.Definition[string, slots]{Name: base.Name, Body: func(p string, s slots) templ.Component { return fixture.Text(p) }}
	for _, exports := range [][]ui.Export{{replacement.Override(2)}, {incompatible.Override(1)}, {replacement.Override(1), replacement.Override(1)}} {
		if _, err := ui.NewRegistry([]ui.Library{lib}, exports); err == nil {
			t.Fatal("bad override accepted")
		}
	}
	if _, err := ui.NewRegistry([]ui.Library{lib, lib}, nil); err == nil {
		t.Fatal("collision accepted")
	}
	if _, err := ui.NewRegistry(nil, []ui.Export{replacement.Override(1)}); err == nil {
		t.Fatal("unknown accepted")
	}
	if _, err := ui.Resolve(r, incompatible); err == nil {
		t.Fatal("wrong contract resolved")
	}
	nilBody := ui.Definition[props, slots]{Name: base.Name}
	if _, err := ui.NewRegistry([]ui.Library{{Namespace: "cards", Components: []ui.Export{nilBody.Export(1)}}}, nil); err == nil {
		t.Fatal("nil body accepted")
	}
}
func TestConcurrentIsolationAndDefaults(t *testing.T) {
	d := definition()
	shared := d.Call(props{Title: "shared"}, slots{Children: ui.Text("child")})
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Go(func() {
			value := fmt.Sprintf("request-%d!", i)
			for range 10 {
				b, e := (ui.Renderer{}).Render(t.Context(), d.Call(props{Title: value}, slots{Children: ui.Text(value)}))
				if e != nil || !strings.Contains(string(b), value+":1") {
					t.Errorf("%s %v", b, e)
				}
				if _, e = (ui.Renderer{}).Render(t.Context(), shared); e != nil {
					t.Error(e)
				}
			}
		})
	}
	wg.Wait()
}
func FuzzTextBoundary(f *testing.F) {
	for _, s := range []string{"hello", `</p><script>x</script>`, "\x00", "&quot;"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 10000 {
			return
		}
		b, err := (ui.Renderer{}).Render(t.Context(), ui.Fragment(fixture.Text(s)))
		if err != nil {
			t.Fatal(err)
		}
		body := strings.TrimSuffix(strings.TrimPrefix(string(b), "<h1>"), "</h1>")
		if strings.ContainsAny(body, "<>") {
			t.Fatalf("unescaped markup: %q", body)
		}
	})
}
func FuzzAttributes(f *testing.F) {
	f.Add("href", "javascript:alert(1)")
	f.Add("data-label", `"><img>`)
	f.Fuzz(func(t *testing.T, name, value string) {
		if len(name)+len(value) > 10000 {
			return
		}
		a, e := ui.Merge(ui.Attributes{{name, value}})
		if e != nil {
			return
		}
		b, e := (ui.Renderer{}).Render(t.Context(), ui.Fragment(fixture.Card("x", ui.Content{}, ui.Content{}, a)))
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(string(b), "<img>") {
			t.Fatal(string(b))
		}
	})
}
func BenchmarkRender(b *testing.B) {
	c := ui.Fragment(fixture.Text("Hello"))
	b.ReportAllocs()
	for b.Loop() {
		if _, e := (ui.Renderer{}).Render(context.Background(), c); e != nil {
			b.Fatal(e)
		}
	}
}

type failingResponse struct {
	header http.Header
	status int
}

func (w *failingResponse) Header() http.Header       { return w.header }
func (w *failingResponse) WriteHeader(s int)         { w.status = s }
func (w *failingResponse) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestCommittedError(t *testing.T) {
	w := &failingResponse{header: http.Header{}}
	err := (ui.Renderer{}).HTML(t.Context(), w, 201, ui.Text("hello"))
	if !ui.Committed(err) || !errors.Is(err, io.ErrClosedPipe) || w.status != 201 {
		t.Fatal(err, w)
	}
}

func TestCancellationDuringRender(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	content := ui.Group(ui.Text("before"), ui.Fragment(templ.ComponentFunc(func(context.Context, io.Writer) error { cancel(); return nil })), ui.Text("after"))
	b, err := (ui.Renderer{}).Render(ctx, content)
	if !errors.Is(err, context.Canceled) || b != nil {
		t.Fatalf("%q %v", b, err)
	}
}
func TestBuffersBelongToRequests(t *testing.T) {
	var underlying []io.Writer
	var buffers []*templruntime.Buffer
	renderSecret := func(secret string) string {
		component := ui.Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
			if b, ok := w.(*templruntime.Buffer); ok {
				buffers = append(buffers, b)
				underlying = append(underlying, b.Underlying)
			}
			_, err := io.WriteString(w, secret)
			return err
		}))
		out, err := (ui.Renderer{}).Render(t.Context(), component)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	first := renderSecret("private-one")
	second := renderSecret("private-two")
	if first != "private-one" || second != "private-two" {
		t.Fatalf("cross-request buffer contamination: %q %q", first, second)
	}
	if len(underlying) != 2 || underlying[0] == underlying[1] {
		t.Fatal("shared underlying render buffer across requests")
	}
	for _, b := range buffers {
		if b.Underlying != nil {
			t.Fatal("released render buffer retained underlying writer")
		}
	}
}
func TestConcurrentFailureAttribution(t *testing.T) {
	component := ui.Fragment(fixture.Broken(func() (string, error) { return "", io.ErrUnexpectedEOF }))
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			_, err := (ui.Renderer{}).Render(t.Context(), component)
			var d *ui.Diagnostic
			if !errors.As(err, &d) || d.Line < 1 || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestStylesheetURL(t *testing.T) {
	html := render(t, layout.Page.Call(layout.Props{Title: "Styles", Stylesheet: `javascript:alert(1)`}, layout.Slots{}))
	if !strings.Contains(html, `rel="stylesheet"`) || !strings.Contains(html, "about:invalid#TemplFailedSanitizationURL") || strings.Contains(html, `href="javascript:`) {
		t.Fatal(html)
	}
	plain := render(t, layout.Page.Call(layout.Props{Title: "No default stylesheet"}, layout.Slots{}))
	if strings.Contains(plain, `rel="stylesheet"`) {
		t.Fatal("layout silently imposed styling")
	}
}

func BenchmarkRenderList(b *testing.B) {
	rows := make([][10]string, 200)
	for i := range rows {
		rows[i] = [10]string{fmt.Sprint(i + 1), "Acme & Co", "Active", "London", "UK", "Retail", "42", "2026-01-01", "Alice", "Standard"}
	}
	benchmarkContent(b, ui.Fragment(fixture.List(rows)))
}

func BenchmarkRenderForm(b *testing.B) {
	fields := make([]ui.Content, 30)
	for i := range fields {
		name := fmt.Sprintf("field%d", i)
		fields[i] = form.Field.Call(form.FieldProps{
			ID: name, Name: name, Label: "Company name", Value: "Acme & Co", Required: true,
		}, ui.NoSlots{})
	}
	benchmarkContent(b, ui.Group(fields...))
}

func benchmarkContent(b *testing.B, c ui.Content) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := (ui.Renderer{}).Render(b.Context(), c); err != nil {
			b.Fatal(err)
		}
	}
}
