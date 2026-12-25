package uic

import (
	"fmt"
	"go/token"
	"html"
	"strconv"
	"strings"
)

func (p *tsxParser) node() string {
	defer p.enter()()
	switch {
	case p.take("("):
		body := p.node()
		p.need(")")
		return body
	case p.take("<"):
		return p.element()
	case p.take("null"):
		return ""
	}
	v := p.expr()
	switch {
	case p.take("."):
		return p.list(v)
	case p.take("&&"):
		return "if " + v.condition() + " {\n" + p.node() + "\n}\n"
	case p.take("?"):
		a := p.node()
		p.need(":")
		b := p.node()
		return "if " + v.condition() + " {\n" + a + "\n} else {\n" + b + "\n}\n"
	case v.typ == "ui.Content":
		return "@" + v.code + "\n"
	}
	return "{ " + v.code + " }"
}

func (p *tsxParser) list(v tsxValue) string {
	if !strings.HasPrefix(v.typ, "[]") {
		p.fail(p.pos, "map requires an array prop", tsxHint)
	}
	p.need("map")
	p.need("(")
	paren := p.take("(")
	item := p.id()
	index := ""
	if paren {
		if p.take(",") {
			index = p.id()
		}
		p.need(")")
	}
	p.need("=>")
	start := len(p.loops)
	bind := func(n, t string) string {
		if n == "" {
			return "_"
		}
		if _, ok := p.bindings[n]; ok || n == p.param {
			p.fail(p.pos, "shadowed binding "+n, tsxHint)
		}
		value := tsxValue{fmt.Sprintf("loop%d", len(p.loops)), t}
		p.bindings[n] = value
		p.loops = append(p.loops, value)
		return value.code
	}
	value := bind(item, v.typ[2:])
	i := bind(index, "int")
	body := p.node()
	p.need(")")
	delete(p.bindings, item)
	delete(p.bindings, index)
	p.loops = p.loops[:start]
	// A React key can be the only reference to an item or index.
	// Explicit discards also work for nested lists and literal "loop0" text.
	body = "{{ _ = " + value + " }}\n" + body
	if i != "_" {
		body = "{{ _ = " + i + " }}\n" + body
	}
	lhs := i + ", " + value + " := "
	return "for " + lhs + "range " + v.code + " {\n" + body + "\n}\n"
}

func (p *tsxParser) children(tag string) string {
	var b strings.Builder
	for p.pos < len(p.src) {
		s := p.src[p.pos:]
		switch {
		case strings.HasPrefix(s, "</"):
			p.pos += 2
			if tag != "" && p.tag() != tag {
				p.fail(p.pos, "mismatched closing tag", tsxHint)
			}
			p.need(">")
			return b.String()
		case s[0] == '<':
			p.pos++
			b.WriteString(p.element())
		case s[0] == '{':
			p.pos++
			if !p.take("}") {
				b.WriteString(p.node())
				p.need("}")
			}
		default:
			end := strings.IndexAny(s, "<{")
			if end < 0 {
				end = len(s)
			}
			text := s[:end]
			p.pos += end
			if strings.ContainsAny(text, "\n\r") {
				text = strings.Join(strings.Fields(text), " ")
			}
			// Literal JSX text never becomes templ syntax.
			if text != "" {
				b.WriteString("{ " + strconv.Quote(html.UnescapeString(text)) + " }")
			}
		}
	}
	p.fail(p.pos, "unclosed "+tag, tsxHint)
	return ""
}

func (p *tsxParser) tag() string {
	n := p.id()
	for p.take("-") {
		n += "-" + p.id()
	}
	return n
}

type jsxAttr struct {
	name  string
	value tsxValue
}

func (p *tsxParser) element() string {
	defer p.enter()()
	if p.take(">") {
		return p.children("")
	}
	at := p.pos
	tag := p.tag()
	switch strings.ToLower(tag) {
	case "iframe":
		p.fail(at, "raw iframe is unsupported", "Use ui.Embed in a typed templ component.")
	case "script", "style", "object", "embed", "math", "xmp", "plaintext", "noembed", "noframes", "noscript":
		p.fail(at, "active element "+tag+" is unsupported", "Use ui.Script for external scripts and a stylesheet for CSS.")
	}
	component := token.IsExported(tag)
	if component && !token.IsIdentifier(tag) {
		p.fail(at, "invalid component name", tsxHint)
	}
	var attrs []jsxAttr
	seen := map[string]bool{}
	for p.peek() != ">" && p.peek() != "/" {
		if p.take("{") {
			p.need("...")
			v := p.expr()
			p.need("}")
			if component || v.typ != "ui.Attributes" {
				p.fail(at, "invalid attribute spread", "Spread a ui.Attributes field onto an HTML element.")
			}
			attrs = append(attrs, jsxAttr{"", v})
			continue
		}
		start := p.pos
		key := p.tag()
		lower := strings.ToLower(key)
		switch {
		case lower == "dangerouslysetinnerhtml" || lower == "srcdoc":
			p.fail(start, "raw HTML injection is forbidden", "Interpolate text or use a typed ReactNode slot.")
		case lower == "style":
			p.fail(start, "inline styles are unsupported", "Use Tailwind classes or ui.Style in a templ component.")
		case strings.HasPrefix(lower, "on") || strings.HasPrefix(lower, "hx-on") || strings.HasPrefix(lower, "data-hx-on"):
			p.fail(start, "event handlers require client code", "Use hx-post, hx-get, a <form> or a \"use client\" island.")
		}
		if !component {
			switch key {
			case "className":
				key = "class"
			case "htmlFor":
				key = "for"
			default:
				key = lower
			}
		}
		if seen[key] {
			p.fail(start, "duplicate attribute "+key, tsxHint)
		}
		seen[key] = true
		v := tsxValue{"true", "bool"}
		if p.take("=") {
			if p.take("{") {
				if p.peek() == "<" && component {
					v = tsxValue{p.fragment(p.node()), "ui.Content"}
				} else {
					v = p.scalar()
				}
				p.need("}")
			} else {
				v = tsxValue{strconv.Quote(html.UnescapeString(p.quoted())), "string"}
			}
		}
		if key != "key" {
			attrs = append(attrs, jsxAttr{key, v})
		}
	}
	closed := p.take("/")
	p.need(">")
	var children string
	if !closed {
		children = p.children(tag)
	}
	if component {
		if p.imports[tag] == "lucide-react" {
			return p.icon(at, tag, attrs, children)
		}
		if children != "" {
			attrs = append(attrs, jsxAttr{"children", tsxValue{p.fragment(children), "ui.Content"}})
		}
		return p.call(tag, attrs)
	}
	return p.html(tag, attrs, children, closed)
}

func (p *tsxParser) fragment(body string) string {
	fn := fmt.Sprintf("tsx%sPart%d", p.name, len(p.helpers))
	params := "p " + p.name + "Props, s " + p.name + "Slots"
	args := "p,s"
	for _, v := range p.loops {
		params += ", " + v.code + " " + p.goType(v.typ)
		args += "," + v.code
	}
	p.helpers = append(p.helpers, "\ntempl "+fn+"("+params+") {\n"+body+"\n}\n")
	return "ui.Fragment(" + fn + "(" + args + "))"
}

func (p *tsxParser) call(tag string, attrs []jsxAttr) string {
	target := tag
	slotsType := tag + "Slots"
	if p.imports[tag] == "@cicadel/ui/kit" {
		p.uses["kit"] = true
		target = "kit." + tag
		slotsType = "kit." + slotsType
		switch tag {
		case "Badge", "Button", "LinkButton", "Pagination", "DetailList", "SearchFilterBar", "FlashBanner", "Avatar", "Breadcrumbs", "Tabs", "StatGrid":
			slotsType = "ui.NoSlots"
		}
	}
	var props, slots []string
	for _, a := range attrs {
		arg := exported(a.name) + ":" + a.value.code
		if a.value.typ == "ui.Content" {
			slots = append(slots, arg)
		} else {
			props = append(props, arg)
		}
	}
	return "@" + target + ".Call(" + target + "Props{" + strings.Join(props, ",") + "}, " + slotsType + "{" + strings.Join(slots, ",") + "})\n"
}

func (p *tsxParser) html(tag string, attrs []jsxAttr, children string, closed bool) string {
	var b strings.Builder
	var groups []string
	spread := false
	for _, a := range attrs {
		if a.name == "" {
			spread = true
		}
	}
	var extra strings.Builder
	for _, a := range attrs {
		key, expr := a.name, a.value.code
		if key == "" {
			groups = append(groups, expr)
			continue
		}
		if spread && !strings.HasPrefix(key, "hx-") {
			groups = append(groups, fmt.Sprintf("ui.Attributes{{Name:%q,Value:%s}}", key, expr))
			continue
		}
		switch key {
		case "disabled", "checked", "selected", "required", "readonly", "multiple", "autofocus", "hidden", "open", "autoplay", "controls", "loop", "muted", "novalidate", "formnovalidate", "reversed", "inert":
			key += "?"
		}
		fmt.Fprintf(&extra, " %s={ %s }", key, expr)
	}
	if spread {
		fmt.Fprintf(&b, "if attrs, err := ui.Merge(%s); err != nil {\n{{ return err }}\n} else {\n", strings.Join(groups, ","))
		extra.WriteString(" { attrs... }")
	}
	fmt.Fprintf(&b, "<%s%s", tag, extra.String())
	if closed {
		b.WriteString("/>")
	} else {
		fmt.Fprintf(&b, ">%s</%s>", children, tag)
	}
	if spread {
		b.WriteString("\n}\n")
	}
	return b.String()
}

// Static vector data only. Every icon goes through the same SVG policy as templ.
var iconPaths = map[string]string{
	"Check":      "M20 6 9 17l-5-5",
	"Plus":       "M5 12h14M12 5v14",
	"X":          "M18 6 6 18M6 6l12 12",
	"ArrowRight": "M5 12h14m-7-7 7 7-7 7",
	"Search":     "M21 21l-4.35-4.35M19 11a8 8 0 1 1-16 0 8 8 0 1 1 16 0",
}

func (p *tsxParser) icon(at int, n string, attrs []jsxAttr, children string) string {
	path, ok := iconPaths[n]
	if !ok || children != "" {
		p.fail(at, "unsupported lucide icon", "Use Check, Plus, X, Search, ArrowRight or ui.LoadIcons in templ.")
	}
	class := ""
	for _, a := range attrs {
		v, err := strconv.Unquote(a.value.code)
		if a.name != "className" || err != nil || strings.ContainsAny(v, "<>{}\"&\n\r") {
			p.fail(at, "icon requires a static className", classHint)
		}
		class = ` class="` + v + `"`
	}
	return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"` + class + `><path d="` + path + `"/></svg>`
}
