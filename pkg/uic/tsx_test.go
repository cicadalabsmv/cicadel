package uic

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

var componentsTSX = map[string]string{
	"Card": `import { Check } from "lucide-react";
import { clsx } from "clsx";
import { cva } from "class-variance-authority";
const tone = cva("rounded", {variants:{active:{true:"bg-indigo-600",false:"bg-gray-200"}}});
export interface Props {title: string; active?:boolean; header?:JSX.Element; children:ReactNode; attrs?:ui.Attributes}
export function Card({title="Default",active,header,children,attrs}:Props) {
 return <section className={clsx(tone({active}), active && "p-2")} {...attrs}>
 {header && <header>{header}</header>}<Check className="size-4"/>
 <h1>{title}</h1>{children}</section>
}`,
	"DataTable": `interface Item {id:string; name:string; price:number}
type Props={items:Item[]}
export function DataTable(props:Props) {
 return <table><tbody>{props.items.map((item,i)=>(<tr key={item.id}><td>{i}</td><td>{item.name}</td><td>{item.price}</td></tr>))}</tbody></table>
}`,
	"ModelForm": `type Props={user:{name:string}; disabled?:boolean; action:string}
export function ModelForm({user,disabled,action}:Props) {
 return <form method="post" action={action}><label htmlFor="name">Name</label><input id="name" value={user.name} disabled={disabled}/>{disabled ? <p>Locked</p> : <button>Save</button>}</form>
}`,
	"Dashboard": `import { AppShell, Badge } from "@cicadel/ui/kit";
import { Card } from "./Card";
interface Props {title:string}
export function Dashboard({title}:Props){
 return <AppShell title={title}><Card title={title} header={<Badge label="Live" />}>Content</Card></AppShell>
}`,
	"List": `type Props={items:string[]}
export function List({items}:Props){
 return <><button hx-get="/items" hx-target="#items">Refresh</button>
 <ul id="items">{items.length > 0 && items.map(item=><li key={item}><Card title={item}>{item}</Card></li>)}</ul></>
}`,
	"Counter": `"use client";
import { useState } from "react";
type Props={label:string;start:number};
export function Counter({label,start}:Props){
 const [n,setN]=useState(start);
 return <button onClick={()=>setN(n+1)}>{label}: {n}</button>
}`,
}

func TestTSXApplication(t *testing.T) {
	root, _ := filepath.Abs("../..")
	dir := t.TempDir()
	t.Setenv("GOWORK", "off")
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/tsx\n\ngo 1.26.12\nrequire github.com/cicadalabsmv/cicadel v0.0.0\nreplace github.com/cicadalabsmv/cicadel => "+root+"\n")
	for name, src := range componentsTSX {
		writeFile(t, filepath.Join(dir, "views", name+".tsx"), src)
	}
	// Exercise the actual module resolver offline, without downloading React.
	for name, source := range map[string]string{
		"react/index.js":       `export const useState=n=>[n,()=>{}];export const createElement=(f,p)=>f(p);`,
		"react/jsx-runtime.js": `export const jsxs= (tag, props)=>({tag,props});`,
		"react-dom/client.js":  `export const createRoot=node=>({render(view){node.view=view}})`,
		"ignored/bad.tsx":      "invalid",
	} {
		writeFile(t, filepath.Join(dir, "node_modules", name), source)
	}
	writeFile(t, filepath.Join(dir, "views", "render_test.go"), tsxRenderTest)
	report, err := BuildDir(t.Context(), dir, false)
	if err != nil {
		var d *ui.Diagnostic
		if errors.As(err, &d) {
			src, _ := os.ReadFile(filepath.Join(dir, d.File))
			m, _ := convertTSX(d.File, "views", filepath.Join(dir, "views"), src)
			t.Log(m.markup)
		}
		t.Fatal(err)
	}
	if len(report.Written) != 7 {
		t.Fatal(report)
	}
	cmd := exec.Command("go", "test", "-mod=mod", "./views")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, _, err := CheckDir(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	info, err := List(t.Context(), dir)
	if err != nil || len(info) != 6 || info[0].Source != "views/Card.tsx" || len(info[0].Slots) != 2 {
		t.Fatalf("%+v %v", info, err)
	}
	bundles, _ := filepath.Glob(filepath.Join(dir, "project/static/islands/*.js"))
	if len(bundles) != 1 {
		t.Fatal(bundles)
	}
	js, _ := os.ReadFile(bundles[0])
	if !bytes.Contains(js, []byte("onClick")) || !bytes.Contains(js, []byte("querySelectorAll")) {
		t.Fatal(string(js))
	}
	card := filepath.Join(dir, "views/Card.tsx")
	writeFile(t, card, componentsTSX["Card"]+"\n")
	if err := Generate(dir, true); err == nil || !strings.Contains(err.Error(), "UI_STALE") {
		t.Fatalf("stale TSX accepted: %v", err)
	}
	writeFile(t, card, componentsTSX["Card"])
	writeFile(t, bundles[0], "stale")
	if err := Generate(dir, true); err == nil {
		t.Fatal("stale bundle accepted")
	}
	if err := Generate(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "views/Card.tsx")); err != nil {
		t.Fatal(err)
	}
	if err := Generate(dir, true); err == nil || !strings.Contains(err.Error(), "UI_ORPHAN") {
		t.Fatal(err)
	}
}

const tsxRenderTest = `package views
import(
 "os"
 "strings"
 "testing"
 "github.com/a-h/templ"
 "github.com/cicadalabsmv/cicadel"
 "github.com/cicadalabsmv/cicadel/pkg/ui"
 "github.com/cicadalabsmv/cicadel/pkg/static"
)
func TestRender(t *testing.T){
 m,err:=static.NewManifest("/static/",[]static.Source{{App:"project",Files:os.DirFS("../project/static")}})
 if err!=nil{t.Fatal(err)}
 ctx:=static.WithManifest(t.Context(),m)
 bad:="</script><script>alert(1)</script>"
 check:=func(c ui.Content,want ...string){
  t.Helper()
  b,err:=(ui.Renderer{}).Render(ctx,c)
  if err!=nil||strings.Contains(string(b),bad){t.Fatalf("%s %v",b,err)}
  for _,w:=range want{if !strings.Contains(string(b),w){t.Fatalf("missing %q in %s",w,b)}}
 }
 if _,err:=(ui.Renderer{}).Render(ctx,Card.Call(CardProps{Attrs:ui.Attributes{{Name:"onclick",Value:"alert(1)"}}},CardSlots{Children:ui.Text("body")}));err==nil{t.Fatal("accepted unsafe spread")}
 check(Card.Call(CardProps{Active:true,Attrs:ui.Attributes{{Name:"class",Value:"p-2 extra"}}},CardSlots{Children:ui.Text(bad)}),"Default","rounded bg-indigo-600 p-2 extra","&lt;script&gt;","<svg")
 check(DataTable.Call(DataTableProps{Items:[]DataTableItem{{Name:bad,Price:2.5}}},DataTableSlots{}),"<td>0</td>","&lt;script&gt;","2.5")
 check(ModelForm.Call(ModelFormProps{User:ModelFormPropsUser{Name:bad},Disabled:true,Action:"javascript:alert(1)"},ModelFormSlots{}),"for=\"name\"","disabled","Locked","&lt;script&gt;","about:invalid")
 check(ModelForm.Call(ModelFormProps{},ModelFormSlots{}),"Save")
 check(Dashboard.Call(DashboardProps{Title:"Hello"},DashboardSlots{}),"Hello","Live","Content","<header")
 check(List.Call(ListProps{Items:[]string{bad}},ListSlots{}),"hx-get=\"/items\"","&lt;script&gt;")
 url,err:=m.URL("project",m.Files()[0].Name)
 if strings.HasSuffix(url,m.Files()[0].Name){t.Fatalf("unhashed URL %s",url)}
 if err!=nil{t.Fatal(err)}
 check(Counter.Call(CounterProps{Label:bad,Start:3},CounterSlots{}),"application/json","\\u003cscript","\"start\":3","type=\"module\"","src=\""+url+"\"")
 replacement:=Card
 replacement.Body=func(CardProps,CardSlots)templ.Component{return ui.Text("replaced")}
 registry,err:=cicadel.ComponentRegistry([]cicadel.App{{Name:"views",Components:[]ui.Export{Card.Export(1)}},{Name:"project",ComponentOverrides:[]ui.Export{replacement.Override(1)}}})
 if err!=nil{t.Fatal(err)}
 resolved,err:=ui.Resolve(registry,Card);if err!=nil{t.Fatal(err)}
 check(resolved.Call(CardProps{},CardSlots{Children:ui.Text("body")}),"replaced")
}
`

func TestTSXDiagnostics(t *testing.T) {
	for _, bad := range []string{"dangerouslySetInnerHTML={x}", "onClick={run}", "onChange={run}", `style="color:red"`, `className={"bg-"+color+"-500"}`, "srcDoc={x}", "hx-on-click={x}"} {
		src := "type Props={color:string}\nexport function Bad({color}:Props){\n return <div " + bad + " />\n}"
		_, err := convertTSX("bad.tsx", "views", "", []byte(src))
		var d *ui.Diagnostic
		want := len(" return <div ") + 1
		if i := strings.Index(bad, "+"); i >= 0 {
			want += i
		}
		if !errors.As(err, &d) || d.File != "bad.tsx" || d.Line != 3 || d.Column != want || d.FixHint == "" {
			t.Errorf("%s: %v", bad, err)
		}
	}
	for _, bad := range []string{"<script/>", "<iframe/>", "useState()", "useRef()", "useEffect()", "useContext()", "<div>{missing}</div>"} {
		_, err := convertTSX("bad.tsx", "views", "", fmt.Appendf(nil, "type Props={}\nexport function Bad(p:Props){return %s}", bad))
		if err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func FuzzConvertTSX(f *testing.F) {
	for _, s := range componentsTSX {
		f.Add(s)
	}
	f.Add(`</script><script>alert(1)</script>`)
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 8192 {
			return
		}
		out, err := convertTSX("fuzz.tsx", "views", "", []byte(s))
		if err == nil {
			_, _ = compileMarkup("fuzz.tsx", []byte(s), &out)
		}
		raw := fmt.Sprintf(`type Props={} export function F(p:Props){return <p title={%q}>{%q}</p>}`, s, s)
		out, err = convertTSX("fuzz.tsx", "views", "", []byte(raw))
		if err != nil {
			return
		}
		b, err := compileMarkup("fuzz.tsx", []byte(raw), &out)
		if err == nil && (!bytes.Contains(b, []byte("EscapeString")) || !bytes.Contains(b, []byte("NewAttributeExpression"))) {
			t.Fatalf("missing contextual escaping: %s", b)
		}
	})
}

func TestTSXSourceAndBridges(t *testing.T) {
	src := []byte(`interface Props {slug:string}
export function Links({slug}:Props){
 return <a href={urls.Reverse("blog:post",{slug})}><img src={static.URL("project","logo.svg")}/></a>
}`)
	a, err := CompileTSX("Links.tsx", "views", src)
	if err != nil {
		t.Fatal(err)
	}
	b, err := CompileTSX("Links.tsx", "views", src)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatalf("nondeterministic output %v", err)
	}
	for _, part := range []string{`urls.Reverse(ctx, "blog:post", "slug", p.Slug)`, `static.URL(ctx, "project", "logo.svg")`} {
		if !bytes.Contains(a, []byte(part)) {
			t.Fatalf("missing %s in %s", part, a)
		}
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "Links_tsx_templ.go"), string(a))
	line := bytes.Count(a[:bytes.Index(a, []byte("urls.Reverse("))], []byte("\n")) + 1
	d := GoDiagnosticsIn(dir, fmt.Sprintf("Links_tsx_templ.go:%d:3: type mismatch", line))
	if len(d) != 1 || d[0].File != "Links.tsx" || d[0].Line != 2 || d[0].Column != 17 {
		t.Fatalf("%+v", d)
	}
}
