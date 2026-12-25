package uic

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// The server language is deliberately closed. Only identifiers resolved in
// scope, typed selectors and quoted literals can reach a Go expression.
type tsxParser struct {
	file, src, pkg, name, props, param string
	pos, depth, decl                   int
	client                             bool
	types                              map[string][]tsxField
	imports                            map[string]string
	uses                               map[string]bool
	bindings                           map[string]tsxValue
	defaults                           map[string]tsxValue
	loops                              []tsxValue
	helpers                            []string
	variants                           map[string]variant
}

type tsxField struct {
	name, typ string
	optional  bool
}

type tsxValue struct{ code, typ string }

const tsxHint = "Use a typed exported function with one JSX return. See docs/component-authoring.md."
const hookHint = "Pass server data as props, use hx-get or hx-post, or move browser state into a \"use client\" island."

func (p *tsxParser) location(at int) (int, int) {
	before := p.src[:at]
	return strings.Count(before, "\n") + 1, utf8.RuneCountInString(before[strings.LastIndexByte(before, '\n')+1:]) + 1
}

func (p *tsxParser) fail(at int, message, hint string) {
	line, col := p.location(at)
	panic(&ui.Diagnostic{Code: "UI_TSX", File: p.file, Line: line, Column: col, Message: message, FixHint: hint})
}

func (p *tsxParser) enter() func() {
	p.depth++
	if p.depth > 128 {
		p.fail(p.pos, "TSX nesting limit exceeded", "Extract a smaller component.")
	}
	return func() { p.depth-- }
}

var tsxToken = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*|^[0-9]+(\.[0-9]+)?|^"(\\.|[^"\\\r\n])*"|^'(\\.|[^'\\\r\n])*'|^\.\.\.|^=>|^===|^!==|^&&|^\|\||^>=|^<=|^.`)

func (p *tsxParser) peek() string {
	for {
		s := p.src[p.pos:]
		switch {
		case strings.HasPrefix(s, "//"):
			p.pos += len(strings.SplitN(s, "\n", 2)[0])
		case strings.HasPrefix(s, "/*"):
			end := strings.Index(s[2:], "*/")
			if end < 0 {
				p.fail(p.pos, "unterminated comment", tsxHint)
			}
			p.pos += end + 4
		case len(s) > 0 && strings.ContainsRune(" \t\r\n", rune(s[0])):
			p.pos++
		default:
			return tsxToken.FindString(s)
		}
	}
}

func (p *tsxParser) take(t string) bool {
	if p.peek() != t {
		return false
	}
	p.pos += len(t)
	return true
}

func (p *tsxParser) need(t string) {
	if !p.take(t) {
		p.fail(p.pos, "expected "+t, tsxHint)
	}
}

func (p *tsxParser) id() string {
	s := p.peek()
	if s == "" || s == "_" || !(s[0] >= 'A' && s[0] <= 'Z' || s[0] >= 'a' && s[0] <= 'z' || s[0] == '_') {
		p.fail(p.pos, "expected an identifier", tsxHint)
	}
	if !p.client && (s == "useState" || s == "useEffect" || s == "useRef" || s == "useContext") {
		p.fail(p.pos, "React hooks require a client component", hookHint)
	}
	p.pos += len(s)
	return s
}

func exported(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

func (p *tsxParser) quoted() string {
	s := p.peek()
	if len(s) < 2 || s[0] != '"' && s[0] != '\'' {
		p.fail(p.pos, "expected a quoted string", tsxHint)
	}
	var b strings.Builder
	for rest := s[1 : len(s)-1]; rest != ""; {
		r, _, tail, err := strconv.UnquoteChar(rest, s[0])
		if err != nil {
			p.fail(p.pos, "invalid string escape", tsxHint)
		}
		b.WriteRune(r)
		rest = tail
	}
	p.pos += len(s)
	return b.String()
}

func (p *tsxParser) parseImport() {
	p.take("type")
	var names []string
	if p.peek() != "{" {
		names = append(names, p.id())
		p.take(",")
	}
	if p.take("{") {
		for !p.take("}") {
			p.take("type")
			names = append(names, p.id())
			if !p.take(",") {
				p.need("}")
				break
			}
		}
	}
	p.need("from")
	at := p.pos
	module := p.quoted()
	p.take(";")
	if !p.client {
		switch module {
		case "react", "@cicadel/ui/kit", "@cicadel/urls", "@cicadel/static", "@cicadel/ui", "clsx", "class-variance-authority", "lucide-react":
		default:
			if !strings.HasPrefix(module, "./") || strings.Contains(module[2:], "/") {
				p.fail(at, "unsupported server import", "Use a sibling component or @cicadel/ui/kit.")
			}
		}
	}
	for _, n := range names {
		p.imports[n] = module
	}
}

func (p *tsxParser) fields(name string) {
	defer p.enter()()
	if _, ok := p.types[name]; ok {
		p.fail(p.pos, "duplicate type "+name, tsxHint)
	}
	p.types[name] = nil
	p.need("{")
	seen := map[string]bool{}
	for !p.take("}") {
		n := p.id()
		if seen[exported(n)] || !token.IsExported(exported(n)) {
			p.fail(p.pos, "invalid or duplicate prop "+n, tsxHint)
		}
		seen[exported(n)] = true
		optional := p.take("?")
		p.need(":")
		var typ string
		if p.peek() == "{" {
			typ = name + exported(n)
			p.fields(typ)
		} else {
			typ = p.id()
			end := p.pos
			if p.take(".") {
				typ += "." + p.id()
			} else {
				p.pos = end
			}
		}
		switch typ {
		case "React.ReactNode", "ReactNode", "JSX.Element":
			typ = "ui.Content"
		case "Attributes", "ui.Attributes":
			typ = "ui.Attributes"
		case "number":
			typ = "float64"
		case "boolean":
			typ = "bool"
		case "string":
		default:
			if !token.IsIdentifier(typ) || !token.IsExported(typ) {
				p.fail(p.pos, "unsupported type "+typ, "Use string, number, boolean, a local interface, an array or ReactNode.")
			}
		}
		before := p.pos
		if p.take("[") {
			p.need("]")
			typ = "[]" + typ
		} else {
			p.pos = before
		}
		p.types[name] = append(p.types[name], tsxField{n, typ, optional})
		end := p.pos
		if !p.take(";") && !p.take(",") && p.peek() != "}" && !strings.Contains(p.src[end:p.pos], "\n") {
			p.fail(p.pos, "expected a field separator", tsxHint)
		}
	}
}

func (p *tsxParser) goType(t string) string {
	base := strings.TrimPrefix(t, "[]")
	if _, ok := p.types[base]; ok {
		return strings.TrimSuffix(t, base) + p.name + base
	}
	return t
}

func (p *tsxParser) field(t, n string) tsxValue {
	for _, f := range p.types[t] {
		if f.name == n {
			prefix := "p."
			if f.typ == "ui.Content" {
				prefix = "s."
			}
			return tsxValue{prefix + exported(n), f.typ}
		}
	}
	p.fail(p.pos-len(n), "unknown field "+n, "Declare this field in "+t+".")
	return tsxValue{}
}

func (p *tsxParser) header() {
	if s := p.peek(); s == `"use client"` || s == "'use client'" {
		p.client = true
		p.pos += len(s)
		p.take(";")
	}
	for {
		if p.take("import") {
			p.parseImport()
			continue
		}
		if !p.client && p.take("const") {
			p.parseVariant()
			continue
		}
		exp := p.take("export")
		alias := p.take("type")
		if alias || p.take("interface") {
			n := p.id()
			if alias {
				p.need("=")
			}
			p.fields(n)
			p.take(";")
			continue
		}
		if !exp {
			p.fail(p.pos, "expected exported component function", tsxHint)
		}
		p.take("default")
		p.need("function")
		p.peek()
		p.decl = p.pos
		p.name = p.id()
		if !token.IsExported(p.name) {
			p.fail(p.decl, "component must be exported", "Use a PascalCase name.")
		}
		break
	}
	p.need("(")
	if p.take(")") {
		p.types[""] = nil
	} else {
		var names []string
		if p.take("{") {
			for !p.take("}") {
				n := p.id()
				names = append(names, n)
				if p.take("=") {
					p.defaults[n] = p.literal()
				}
				if !p.take(",") {
					p.need("}")
					break
				}
			}
		} else {
			p.param = p.id()
		}
		p.need(":")
		p.props = p.id()
		p.need(")")
		if _, ok := p.types[p.props]; !ok {
			p.fail(p.decl, "unknown props type "+p.props, tsxHint)
		}
		for _, n := range names {
			if _, ok := p.bindings[n]; ok {
				p.fail(p.decl, "duplicate parameter "+n, tsxHint)
			}
			p.bindings[n] = p.field(p.props, n)
			if d, ok := p.defaults[n]; ok && d.typ != p.bindings[n].typ {
				p.fail(p.decl, "default type mismatch: "+n, tsxHint)
			}
		}
	}
	if p.take(":") {
		p.need("JSX")
		p.need(".")
		p.need("Element")
	}
	p.need("{")
}

func (p *tsxParser) contract() string {
	var types, props, slots, defaults, validate strings.Builder
	var keys []string
	for k := range p.types {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k != p.props {
			fmt.Fprintf(&types, "type %s%s struct {\n", p.name, k)
		}
		for _, f := range p.types[k] {
			name := exported(f.name)
			base := strings.TrimPrefix(f.typ, "[]")
			switch base {
			case "ui.Content":
				if p.client || k != p.props || f.typ != base {
					p.fail(p.decl, "slots require a top-level server prop", "Use JSON data for client and nested fields.")
				}
				fmt.Fprintf(&slots, "%s ui.Content\n", name)
				if !f.optional {
					fmt.Fprintf(&validate, "if s.%s.Empty() { return ui.Required(%q, \"\") }\n", name, name+" slot")
				}
				continue
			case "ui.Attributes":
				if p.client {
					p.fail(p.decl, "client props must be JSON data", tsxHint)
				}
			case "string", "bool", "float64":
			default:
				if _, ok := p.types[base]; !ok || base == p.props {
					p.fail(p.decl, "unknown or recursive type "+base, tsxHint)
				}
			}
			target := &types
			if k == p.props {
				target = &props
				if d, ok := p.defaults[f.name]; ok {
					zero := map[string]string{"string": `""`, "bool": "false", "float64": "0"}[f.typ]
					fmt.Fprintf(&defaults, "if p.%s == %s { p.%s = %s }\n", name, zero, name, d.code)
				} else if !f.optional && f.typ == "string" && (name == "Title" || name == "Label") {
					fmt.Fprintf(&validate, "if err := ui.Required(%q,p.%s); err != nil {return err}\n", name, name)
				}
			}
			tag := f.name
			if f.optional && p.client {
				tag += ",omitempty"
			}
			fmt.Fprintf(target, "%s %s `json:%q`\n", name, p.goType(f.typ), tag)
		}
		if k != p.props {
			types.WriteString("}\n")
		}
	}
	n := p.name
	fmt.Fprintf(&types, `type %sProps struct {
%s}

type %sSlots struct {
%s}
var %s = ui.Definition[%sProps, %sSlots]{
Name:%q, Source:%q,
Defaults:func(p %sProps) %sProps {
%sreturn p
},
Validate:func(p %sProps,s %sSlots) error {
%sreturn nil
},
Body:tsx%s,
}
`, n, props.String(), n, slots.String(), n, n, n, p.pkg+":"+strings.ToLower(n), p.file, n, n, defaults.String(), n, n, validate.String(), n)
	return types.String()
}

type tsxOutput struct {
	markup, asset string
	bundle        []byte
	line, column  int
}

// convertTSX constructs the complete intermediate templ file, including the
// contract. The ordinary templ compiler produces a single reviewable Go file.
func convertTSX(file, pkg, dir string, source []byte) (out tsxOutput, err error) {
	defer func() {
		if e := recover(); e != nil {
			if d, ok := e.(*ui.Diagnostic); ok {
				err = d
				return
			}
			panic(e)
		}
	}()
	p := &tsxParser{
		file: file, src: string(source), pkg: pkg,
		types: map[string][]tsxField{}, imports: map[string]string{}, uses: map[string]bool{},
		bindings: map[string]tsxValue{}, defaults: map[string]tsxValue{}, variants: map[string]variant{},
	}
	if !token.IsIdentifier(pkg) || pkg == "_" || !utf8.Valid(source) {
		p.fail(0, "invalid package or TSX encoding", "Use a Go package directory and UTF-8 source.")
	}
	p.header()
	contract := p.contract()
	var body string
	if p.client {
		if dir == "" {
			p.fail(p.decl, "client islands require a project directory", "Run cicadel ui build.")
		}
		body, out.asset, out.bundle = p.island(dir)
	} else {
		if p.peek() != "return" {
			at := p.pos
			// Locate a hook even inside a local assignment, without matching quoted text.
			for t := p.peek(); t != "" && t != ";" && t != "return"; t = p.peek() {
				if strings.HasPrefix(t, "use") {
					p.id()
				} else {
					p.pos += len(t)
				}
			}
			p.fail(at, "server components only support a return statement", hookHint)
		}
		p.need("return")
		body = p.node()
		p.take(";")
		p.need("}")
		p.take(";")
		p.need("")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\nimport (\n", pkg)
	if p.client {
		b.WriteString("\"crypto/rand\"\n")
	}
	for _, mod := range []string{"ui", "ui/kit", "urls", "static"} {
		if mod == "ui" || p.uses[path.Base(mod)] {
			fmt.Fprintf(&b, "\"github.com/cicadalabsmv/cicadel/pkg/%s\"\n", mod)
		}
	}
	b.WriteString(")\n\n" + contract + "\n")
	fmt.Fprintf(&b, "templ tsx%s(p %sProps, s %sSlots) {\n%s\n}\n", p.name, p.name, p.name, body)
	b.WriteString(strings.Join(p.helpers, "\n"))
	out.markup = b.String()
	out.line, out.column = p.location(p.decl)
	return out, nil
}

// A package may differ from the directory name, including main at module root.
func compileTSX(job compileJob, src []byte) compileResult {
	dir := filepath.Dir(job.sourcePath)
	abs, err := filepath.Abs(dir)
	if err != nil {
		return compileResult{err: err}
	}
	pkg := filepath.Base(abs)
	files, err := os.ReadDir(dir)
	if err != nil {
		return compileResult{err: err}
	}
	for _, entry := range files {
		n := entry.Name()
		if (!strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, ".templ")) || strings.HasSuffix(n, "_test.go") || strings.HasSuffix(n, "_tsx_templ.go") || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
			continue
		}
		f, e := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, n), nil, parser.PackageClauseOnly)
		if e == nil {
			pkg = f.Name.Name
			break
		}
	}
	return compileTSXSource(job.relative, pkg, dir, src)
}

func compileTSXSource(file, pkg, dir string, src []byte) compileResult {
	tsx, err := convertTSX(file, pkg, dir, src)
	if err != nil {
		return compileResult{err: err}
	}
	b, err := compileMarkup(file, src, &tsx)
	if err != nil {
		return compileResult{err: &ui.Diagnostic{Code: "UI_TSX", File: file, Line: tsx.line, Column: tsx.column, Message: err.Error(), FixHint: tsxHint}}
	}
	return compileResult{output: b, asset: tsx.asset, bundle: tsx.bundle}
}

// CompileTSX compiles one server component for generators that need an
// in-memory preview. Client assets require GenerateReport's module directory.
func CompileTSX(file, pkg string, source []byte) ([]byte, error) {
	r := compileTSXSource(file, pkg, "", source)
	return r.output, r.err
}
