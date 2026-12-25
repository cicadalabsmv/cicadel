package uic

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/templates"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

const simple = "package sample\n\ntempl Hello(name string) {\n <p>{ name }</p>\n}\n"

func TestDeterministicAndInvalidation(t *testing.T) {
	a, e := Compile("hello.templ", []byte(simple))
	if e != nil {
		t.Fatal(e)
	}
	b, e := Compile("hello.templ", []byte(simple))
	if e != nil || !bytes.Equal(a, b) {
		t.Fatal("nondeterministic", e)
	}
	c, e := Compile("hello.templ", []byte(simple+"\n"))
	if e != nil || bytes.Equal(a, c) {
		t.Fatal("source change not invalidated")
	}
	root := t.TempDir()
	path := filepath.Join(root, "hello.templ")
	os.WriteFile(path, []byte(simple), 0644)
	if e = Generate(root, true); e == nil {
		t.Fatal("missing generated file accepted")
	}
	if e = Generate(root, false); e != nil {
		t.Fatal(e)
	}
	if e = Generate(root, true); e != nil {
		t.Fatal(e)
	}
	os.WriteFile(path, []byte(simple+"\n"), 0644)
	if e = Generate(root, true); e == nil {
		t.Fatal("stale accepted")
	}
	os.Remove(path)
	if e = Generate(root, true); e == nil {
		t.Fatal("orphan accepted")
	}
}
func TestDiagnostics(t *testing.T) {
	for _, body := range []string{`<div><p></div>`, `<script>alert(1)</script>`, `<SCRIPT>{ name }</SCRIPT>`, `<STYLE>{ name }</STYLE>`, `<TEXTAREA>@Hello("x")</TEXTAREA>`, `<xmp>{ name }</xmp>`, `<div onclick="bad()"></div>`, `<div style="color:red"></div>`, `<textarea>@Hello("x")</textarea>`, `{ children... }`} {
		_, err := Compile("bad.templ", []byte("package sample\ntempl Hello(name string) {\n"+body+"\n}\n"))
		var d *ui.Diagnostic
		if !errors.As(err, &d) || d.File != "bad.templ" || d.Line < 1 || d.Column < 1 {
			t.Errorf("%q: %v", body, err)
		}
	}
}
func TestGoContractFailures(t *testing.T) {
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	mod := "module example.com/bad\n\ngo 1.26.12\nrequire github.com/cicadalabsmv/cicadel v0.0.0\nreplace github.com/cicadalabsmv/cicadel => " + root + "\n"
	for _, tc := range []struct{ name, call, want string }{
		{"invalid text", `{ []string{"x"} }`, "does not satisfy"},
		{"invalid attribute", `<p title={ []string{"x"} }></p>`, "does not satisfy"},
		{"unknown component", `@Unknown()`, "undefined: Unknown"},
		{"missing prop", `@Hello()`, "not enough arguments"},
		{"incompatible prop", `@Hello(42)`, "cannot use 42"},
		{"unknown prop", `@layout.Page.Call(layout.Props{Bogus:"x"},layout.Slots{})`, "unknown field Bogus"},
		{"unknown slot", `@layout.Page.Call(layout.Props{Title:"x"},layout.Slots{Unknown:ui.Text("x")})`, "unknown field Unknown"},
		{"incompatible slot", `@layout.Page.Call(layout.Props{Title:"x"},layout.Slots{Children:"unsafe"})`, "cannot use"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "go.mod"), mod)
			source := strings.Replace(simple, "package sample", "package sample\nimport \"github.com/cicadalabsmv/cicadel/pkg/ui\"\nimport \"github.com/cicadalabsmv/cicadel/pkg/ui/layout\"", 1) + "\ntempl Use() {\n" + tc.call + "\n}\n"
			b, err := Compile("bad.templ", []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "bad_templ.go"), string(b))
			cmd := exec.Command("go", "test", "-mod=mod", "./...")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOWORK=off")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%s %v", out, err)
			}
		})
	}
}
func FuzzCompile(f *testing.F) {
	f.Add(simple)
	f.Add("package x\ntempl X() {\n<div>{\n")
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) > 8192 {
			return
		}
		a, err := Compile("fuzz.templ", []byte(source))
		if err != nil {
			return
		}
		b, err := Compile("fuzz.templ", []byte(source))
		if err != nil || !bytes.Equal(a, b) {
			t.Fatal("nondeterministic compiler")
		}
	})
}
func BenchmarkCompile(b *testing.B) {
	for b.Loop() {
		if _, e := Compile("hello.templ", []byte(simple)); e != nil {
			b.Fatal(e)
		}
	}
}

func BenchmarkPrototypeCompile(b *testing.B) {
	for b.Loop() {
		if _, err := templates.New(nil, fstest.MapFS{"page.html": {Data: []byte(`<h1>{{.}}</h1>`)}}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMachineTypeLocation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bad_templ.go")
	b, err := Compile("pages/bad.templ", []byte(simple))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0644); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	line := 0
	for i, s := range lines {
		if strings.Contains(s, "cicadelui.JoinStringErrs(name)") {
			line = i + 1
			break
		}
	}
	if line == 0 {
		t.Fatal("expression not generated")
	}
	ds := GoDiagnostics(fmt.Sprintf("%s:%d:5: undefined: bad", path, line))
	if len(ds) != 1 || ds[0].File != "pages/bad.templ" || ds[0].Line != 3 || !strings.Contains(ds[0].Message, "generated") {
		t.Fatalf("%+v", ds)
	}
}

func TestCheckNeverRunsGoInitialization(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/offline\n\ngo 1.26.12\n"), 0644)
	os.WriteFile(filepath.Join(dir, "app.go"), []byte("package offline\nfunc init(){panic(\"must not execute\")}\n"), 0644)
	os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package offline\nimport \"testing\"\nfunc TestNothing(t *testing.T){}\n"), 0644)
	t.Chdir(dir)
	var out bytes.Buffer
	if err := Run(t.Context(), []string{"check", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "[]\n" {
		t.Fatal(out.String())
	}
}

func TestInlineSVGAndStylePolicy(t *testing.T) {
	compile := func(body string) error {
		_, err := Compile("svg.templ", []byte("package sample\nimport \"github.com/cicadalabsmv/cicadel/pkg/ui\"\ntempl Hello(name string, items []string) {\n"+body+"\n}\n"))
		return err
	}
	for _, body := range []string{
		`<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg" aria-hidden="true"><path d={ name } fill="currentColor" stroke-width="2"></path></svg>`,
		`<svg><defs><linearGradient id="g"><stop offset="0" stop-color="#fff"></stop></linearGradient></defs><rect fill="url(#g)" width="4" height="4"></rect><use href="#g"></use></svg>`,
		"<svg><title>{ name }</title>\nif name != \"\" {\n<circle r=\"2\"></circle>\n} else {\n<g></g>\n}\nfor _, i := range items {\n<text>{ i }</text>\n}\nswitch name {\ncase \"a\":\n<rect></rect>\n}\n</svg>",
		`<svg><g class={ name } if name != "" { data-x="1" }></g></svg>`,
		`<div style={ ui.Style(ui.Prop("width", ui.Percent(1))) }></div>`,
		`<div style={ name }></div>`,
	} {
		if err := compile(body); err != nil {
			t.Errorf("%s rejected: %v", body, err)
		}
	}
	for _, body := range []string{
		`<svg><script>x</script></svg>`,
		`<svg><style>*{}</style></svg>`,
		`<svg><foreignObject><div></div></foreignObject></svg>`,
		`<svg onload="x()"></svg>`,
		`<svg><path onclick={ name }></path></svg>`,
		`<svg><a href="https://x"><path></path></a></svg>`,
		`<svg><image href="#a"></image></svg>`,
		`<svg><use href="https://x/s.svg#a"></use></svg>`,
		`<svg><use href={ name }></use></svg>`,
		`<svg><use xlink:href="javascript:x"></use></svg>`,
		`<svg><path href="#a"></path></svg>`,
		`<svg><path fill="url(https://x/#a)"></path></svg>`,
		`<svg><path fill="url( 'https://x')"></path></svg>`,
		`<svg><animate attributeName="href"></animate></svg>`,
		`<svg><set to="x"></set></svg>`,
		`<svg>@Hello("x", nil)</svg>`,
		"<svg>\nif name != \"\" {\n<script></script>\n}\n</svg>",
		"<svg>\nfor _, i := range items {\n<a href={ i }></a>\n}\n</svg>",
		"<svg>\nswitch name {\ncase \"a\":\n<image></image>\n}\n</svg>",
		`<svg { templ.Attributes{} }></svg>`,
		`<svg style={ name }></svg>`,
		`<svg><path style="fill:red"></path></svg>`,
		`<svg xmlns="http://www.w3.org/1999/xhtml"></svg>`,
		`<svg xmlns={ name }></svg>`,
		`<svg><g if name != "" { onclick="x" }></g></svg>`,
		`<div style="color:red"></div>`,
		`<div style?={ name != "" }></div>`,
		`<iframe src="https://x"></iframe>`,
		`<math></math>`,
	} {
		err := compile(body)
		var d *ui.Diagnostic
		if !errors.As(err, &d) || d.Code != "UI_SYNTAX" || d.Line < 1 {
			t.Errorf("%s accepted: %v", body, err)
		}
	}
}

func TestExpressionTargets(t *testing.T) {
	const source = `package sample

type Name string
type Label string
func (l Label) String() string { return "<" + string(l) + ">" }

templ Row(value string, name Name, label Label, result func() (string, error)) {
 <a href={ value } title={ label } data-name={ name } data-result={ result() }>{ value }{ name }{ label }{ result() }</a>
 <img srcset={ value }/>
}
`
	out, err := Compile("row.templ", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"cicadelui.JoinStringErrs(value)", "cicadelui.JoinStringErrs(name)",
		"cicadelui.JoinStringErrs(label)", "cicadelui.JoinStringErrs(result())",
		"cicadelui.NewAttributeExpression(label).Resolve(ctx)",
		"cicadelui.NewAttributeExpression(name).Resolve(ctx)",
		"cicadelui.NewAttributeExpression(result()).Resolve(ctx)",
		"templruntime.NewAttributeExpression(value).ResolveURL(ctx)",
		"templruntime.NewAttributeExpression(value).ResolveSrcset(ctx)",
	} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("missing %s", want)
		}
	}
	if got := bytes.Count(out, []byte("templ.EscapeString(")); got != 4 {
		t.Errorf("got %d text escapes, want 4", got)
	}
}
