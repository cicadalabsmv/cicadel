package ui_test

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/internal/fixture"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func renderCtx(t *testing.T, ctx context.Context, c ui.Content) (string, error) {
	t.Helper()
	b, err := (ui.Renderer{}).Render(ctx, c)
	return string(b), err
}

func code(err error) string {
	var d *ui.Diagnostic
	if errors.As(err, &d) {
		return d.Code
	}
	return ""
}

func TestInlineSVGRendersEscaped(t *testing.T) {
	out, err := renderCtx(t, t.Context(), ui.Fragment(fixture.Drawing(`M0 0"/><script>x</script>`, `<b>"label"`, []string{"<i>"}, true)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<svg viewBox="0 0 24 24"`, `d="M0 0&#34;/&gt;&lt;script&gt;x&lt;/script&gt;"`, `<title>&lt;b&gt;&#34;label&#34;</title>`, `<circle cx="12"`, `<text x="0" y="10">&lt;i&gt;</text>`, `<use href="#g">`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "<script") || strings.Contains(out, "<b>") {
		t.Fatal(out)
	}
}

func TestStyle(t *testing.T) {
	out, err := renderCtx(t, t.Context(), ui.Fragment(fixture.Bar(42.5, "#0af")))
	if err != nil || !strings.Contains(out, `style="width:42.5%;--bar-color:#0af;"`) {
		t.Fatal(out, err)
	}
	if _, err = renderCtx(t, t.Context(), ui.Fragment(fixture.Bar(10, "red;background:url(https://evil)"))); code(err) != "UI_STYLE" {
		t.Fatalf("unsafe color accepted: %v", err)
	}
	got, err := ui.Style(ui.Prop("background-image", ui.ImageURL("/static/a b.png")), ui.Prop("opacity", ui.Number(0.5)), ui.Prop("z-index", ui.Number(3)))
	if err != nil || got != `background-image:url("/static/a b.png");opacity:0.5;z-index:3;` {
		t.Fatal(got, err)
	}
	for name, decls := range map[string][]ui.Declaration{
		"unknown property":   {ui.Prop("position", ui.Px(1))},
		"expression":         {ui.Prop("behavior", ui.Px(1))},
		"wrong kind":         {ui.Prop("width", ui.Color("#fff"))},
		"color for opacity":  {ui.Prop("opacity", ui.Px(1))},
		"NaN":                {ui.Prop("width", ui.Px(math.NaN()))},
		"infinity":           {ui.Prop("opacity", ui.Number(math.Inf(1)))},
		"zero length":        {ui.Prop("width", ui.Length{})},
		"script URL":         {ui.Prop("background-image", ui.ImageURL("javascript:alert(1)"))},
		"quote in URL":       {ui.Prop("background-image", ui.ImageURL(`/a")`))},
		"named color":        {ui.Prop("color", ui.Color("expression(alert(1))"))},
		"repeat":             {ui.Prop("width", ui.Px(1)), ui.Prop("width", ui.Px(2))},
		"nil value":          {ui.Prop("width", nil)},
		"bad custom":         {ui.Prop("--Bad", ui.Px(1))},
		"custom injection":   {ui.Prop("--x;color", ui.Px(1))},
		"uppercase property": {ui.Prop("WIDTH", ui.Px(1))},
	} {
		if _, err := ui.Style(decls...); code(err) != "UI_STYLE" && code(err) != "UI_URL" {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func TestReverseFromComponent(t *testing.T) {
	var out string
	var router *urls.Router
	router, err := urls.New(urls.Include("/blog", "blog", urls.Path("GET", "/{slug}/", "post", func(w http.ResponseWriter, r *http.Request) {
		var e error
		out, e = renderCtx(t, urls.WithRouter(r.Context(), router), ui.Fragment(fixture.Nav("a b")))
		if e != nil {
			t.Error(e)
		}
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/blog/x/", nil))
	if out != `<a href="/blog/a%20b/" data-current="blog:post">Post</a>` {
		t.Fatal(out)
	}
	if _, err = renderCtx(t, t.Context(), ui.Fragment(fixture.Nav("x"))); err == nil || !strings.Contains(err.Error(), "no router in context") {
		t.Fatalf("missing router accepted: %v", err)
	}
	if _, err = renderCtx(t, urls.WithRouter(t.Context(), router), ui.Fragment(fixture.Nav(".."))); err == nil {
		t.Fatal("unsafe parameter accepted")
	}
}

func TestIcons(t *testing.T) {
	fsys := fstest.MapFS{
		"icons/check.svg": {Data: []byte(`<?xml version="1.0"?><!-- c --><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 24 24" class="base" aria-hidden="false"><defs><linearGradient id="a"><stop offset="0"/></linearGradient></defs><path d="M1 1&amp;" fill="url(#a)"/><use xlink:href="#a"/></svg>`)},
		"icons/notes.txt": {Data: []byte("ignored")},
	}
	icons, err := ui.LoadIcons(fsys, "icons")
	if err != nil {
		t.Fatal(err)
	}
	if !icons.Has("check") || strings.Join(icons.Names(), ",") != "check" {
		t.Fatal(icons.Names())
	}
	out, err := renderCtx(t, t.Context(), icons.Icon("check", `size-4 "x"`))
	want := `<svg viewBox="0 0 24 24" class="base size-4 &#34;x&#34;" aria-hidden="true" focusable="false"><defs><linearGradient id="a"><stop offset="0"></stop></linearGradient></defs><path d="M1 1&amp;" fill="url(#a)"></path><use xlink:href="#a"></use></svg>`
	if err != nil || out != want {
		t.Fatalf("%v\n%s\n%s", err, out, want)
	}
	out, err = renderCtx(t, t.Context(), icons.Labeled("check", "", `Done <now>`))
	if err != nil || !strings.Contains(out, `role="img" aria-label="Done &lt;now&gt;"`) || strings.Contains(out, "aria-hidden") {
		t.Fatal(out, err)
	}
	if _, err = renderCtx(t, t.Context(), icons.Labeled("check", "", "")); code(err) != "UI_ICON" {
		t.Fatal(err)
	}
	if _, err = renderCtx(t, t.Context(), icons.Icon("missing", "")); code(err) != "UI_ICON" {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"script":         `<svg><script>alert(1)</script></svg>`,
		"style element":  `<svg><style>*{}</style></svg>`,
		"style attr":     `<svg><path style="fill:red"/></svg>`,
		"event":          `<svg onload="x()"></svg>`,
		"foreign object": `<svg><foreignObject><div/></foreignObject></svg>`,
		"link":           `<svg><a href="https://x"><path/></a></svg>`,
		"image":          `<svg><image href="https://x/a.png"/></svg>`,
		"external use":   `<svg><use href="https://x/s.svg#a"/></svg>`,
		"href on path":   `<svg><path href="#a"/></svg>`,
		"external paint": `<svg><path fill="url(https://x/#a)"/></svg>`,
		"animation":      `<svg><animate attributeName="href" to="javascript:x"/></svg>`,
		"not svg":        `<html/>`,
		"two roots":      `<svg></svg><svg></svg>`,
		"stray text":     `<svg>text</svg>`,
		"bad namespace":  `<svg xmlns="http://www.w3.org/1999/xhtml"></svg>`,
		"entity":         `<!DOCTYPE svg [<!ENTITY x "y">]><svg><title>&x;</title></svg>`,
		"malformed":      `<svg><path></svg>`,
	} {
		if _, err := ui.LoadIcons(fstest.MapFS{"i/bad.svg": {Data: []byte(src)}}, "i"); code(err) != "UI_ICON" {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	if _, err := ui.LoadIcons(fstest.MapFS{"i/big.svg": {Data: []byte("<svg>" + strings.Repeat(" ", ui.MaxIconBytes) + "</svg>")}}, "i"); code(err) != "UI_ICON" {
		t.Fatal("oversized icon accepted")
	}
	if _, err := ui.LoadIcons(fstest.MapFS{"i/x.txt": {}}, "i"); code(err) != "UI_ICON" {
		t.Fatal("empty icon set accepted")
	}
}

func TestEmbed(t *testing.T) {
	ctx := ui.WithFrameSources(t.Context(), []string{"https://www.youtube-nocookie.com"})
	props := ui.EmbedProps{Src: "https://www.youtube-nocookie.com/embed/abc?x=1&y=2", Title: `Guide "1"`, Class: "aspect-video", Allow: []string{"encrypted-media", "picture-in-picture"}, AllowFullscreen: true}
	out, err := renderCtx(t, ctx, ui.Embed(props))
	want := `<iframe src="https://www.youtube-nocookie.com/embed/abc?x=1&amp;y=2" title="Guide &#34;1&#34;" class="aspect-video" allow="encrypted-media; picture-in-picture" allowfullscreen loading="lazy" referrerpolicy="strict-origin-when-cross-origin"></iframe>`
	if err != nil || out != want {
		t.Fatalf("%v\n%s", err, out)
	}
	props.Sandbox, props.Eager, props.Allow, props.AllowFullscreen = []string{}, true, nil, false
	if out, err = renderCtx(t, ctx, ui.Embed(props)); err != nil || !strings.Contains(out, `sandbox=""`) || strings.Contains(out, "loading") {
		t.Fatal(out, err)
	}
	for name, p := range map[string]ui.EmbedProps{
		"other origin":      {Src: "https://www.youtube-nocookie.com.evil.test/embed/a", Title: "x"},
		"other scheme":      {Src: "http://www.youtube-nocookie.com/embed/a", Title: "x"},
		"script URL":        {Src: "javascript:alert(1)", Title: "x"},
		"relative":          {Src: "/embed/a", Title: "x"},
		"credentials":       {Src: "https://u:p@www.youtube-nocookie.com/a", Title: "x"},
		"no title":          {Src: "https://www.youtube-nocookie.com/embed/a"},
		"bad feature":       {Src: "https://www.youtube-nocookie.com/embed/a", Title: "x", Allow: []string{`camera 'none'"`}},
		"bad sandbox":       {Src: "https://www.youtube-nocookie.com/embed/a", Title: "x", Sandbox: []string{"allow-top-navigation"}},
		"protocol relative": {Src: "//www.youtube-nocookie.com/embed/a", Title: "x"},
	} {
		if _, err := renderCtx(t, ctx, ui.Embed(p)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := renderCtx(t, t.Context(), ui.Embed(ui.EmbedProps{Src: "https://www.youtube-nocookie.com/embed/a", Title: "x"})); code(err) != "UI_EMBED" {
		t.Fatal("embed without frame sources accepted")
	}
}

func TestScriptAndData(t *testing.T) {
	out, err := renderCtx(t, t.Context(), ui.Script(ui.ScriptProps{Src: "/static/app.js?v=1&x", Module: true, Integrity: "sha384-abc+/=", CrossOrigin: "anonymous"}))
	if err != nil || out != `<script src="/static/app.js?v=1&amp;x" type="module" integrity="sha384-abc+/=" crossorigin="anonymous"></script>` {
		t.Fatal(out, err)
	}
	if out, err = renderCtx(t, t.Context(), ui.Script(ui.ScriptProps{Src: "/a.js", Defer: true, Async: true})); err != nil || out != `<script src="/a.js" defer async></script>` {
		t.Fatal(out, err)
	}
	for name, p := range map[string]ui.ScriptProps{
		"empty":           {},
		"both":            {Src: "/a.js", App: "x", Path: "a.js"},
		"javascript":      {Src: "javascript:alert(1)"},
		"mailto":          {Src: "mailto:a@b"},
		"bad integrity":   {Src: "/a.js", Integrity: `x" onload="y`},
		"bad crossorigin": {Src: "/a.js", CrossOrigin: "x"},
		"no manifest":     {App: "project", Path: "app.js"},
	} {
		if _, err := renderCtx(t, t.Context(), ui.Script(p)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	out, err = renderCtx(t, t.Context(), ui.JSONData("page-data", map[string]string{"x": "</script><script>alert(1)</script>&\u2028"}))
	if err != nil || out != `<script type="application/json" id="page-data">{"x":"\u003c/script\u003e\u003cscript\u003ealert(1)\u003c/script\u003e\u0026\u2028"}</script>` {
		t.Fatal(out, err)
	}
	if _, err = renderCtx(t, t.Context(), ui.JSONData(`x" onload="y`, 1)); code(err) != "UI_DATA" {
		t.Fatal(err)
	}
	if _, err = renderCtx(t, t.Context(), ui.JSONData("x", func() {})); code(err) != "UI_DATA" {
		t.Fatal(err)
	}
}

func FuzzIcons(f *testing.F) {
	f.Add(`<svg viewBox="0 0 1 1"><path d="M0 0"/></svg>`)
	f.Add(`<svg><use href="#a"/><text>x</text></svg>`)
	f.Fuzz(func(t *testing.T, src string) {
		icons, err := ui.LoadIcons(fstest.MapFS{"i/x.svg": {Data: []byte(src)}}, "i")
		if err != nil {
			return
		}
		out, err := renderCtx(t, t.Context(), icons.Icon("x", "c"))
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(out)
		// Text and attribute values are escaped, so only allowlisted tags remain.
		for _, bad := range []string{"<script", "<style", "<foreignobject", "<a ", "<a>", "<image", "<iframe", "<animate", "<set"} {
			if strings.Contains(lower, bad) {
				t.Fatalf("%q rendered %q", src, out)
			}
		}
	})
}
