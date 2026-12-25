package uic

import (
	"fmt"
	"strconv"
	"strings"
)

const classHint = "Use complete Tailwind class literals with clsx or cva variants."

func (p *tsxParser) literal() tsxValue {
	t := p.peek()
	switch {
	case strings.HasPrefix(t, "\""), strings.HasPrefix(t, "'"):
		return tsxValue{strconv.Quote(p.quoted()), "string"}
	case t == "true" || t == "false":
		p.pos += len(t)
		return tsxValue{t, "bool"}
	case len(t) > 0 && t[0] >= '0' && t[0] <= '9':
		if len(t) > 1 && t[0] == '0' && t[1] != '.' {
			p.fail(p.pos, "invalid number", tsxHint)
		}
		p.pos += len(t)
		return tsxValue{t, "float64"}
	}
	p.fail(p.pos, "expected literal", tsxHint)
	return tsxValue{}
}

func (p *tsxParser) lookup(n string) tsxValue {
	if v, ok := p.bindings[n]; ok {
		return v
	}
	if n == p.param {
		p.need(".")
		return p.field(p.props, p.id())
	}
	p.fail(p.pos-len(n), "unknown binding "+n, "Use a declared prop, map parameter or supported helper.")
	return tsxValue{}
}

func (p *tsxParser) atom() tsxValue {
	defer p.enter()()
	t := p.peek()
	switch {
	case p.take("!"):
		return tsxValue{"!(" + p.atom().condition() + ")", "bool"}
	case p.take("("):
		v := p.expr()
		p.need(")")
		return v
	case t == "true" || t == "false" || len(t) > 0 && (t[0] == '"' || t[0] == '\'' || t[0] >= '0' && t[0] <= '9'):
		return p.literal()
	case t == "`":
		p.fail(p.pos, "template strings are unsupported", classHint)
	}
	n := p.id()
	switch n {
	case "clsx", "cva":
		return p.classes(n)
	case "urls", "static", "reverse", "staticURL":
		if n == "urls" || n == "static" {
			p.need(".")
			if n == "urls" {
				p.need("Reverse")
			} else {
				p.need("URL")
			}
		}
		if n == "reverse" {
			n = "urls"
		} else if n == "staticURL" {
			n = "static"
		}
		if p.peek() == "(" {
			return p.bridge(n)
		}
	}
	if _, ok := p.variants[n]; ok {
		return p.classes(n)
	}
	v := p.lookup(n)
	for p.peek() == "." {
		at := p.pos
		p.need(".")
		key := p.id()
		if key == "map" && p.peek() == "(" {
			p.pos = at
			break
		}
		if key == "length" && strings.HasPrefix(v.typ, "[]") {
			v = tsxValue{"len(" + v.code + ")", "int"}
			continue
		}
		field := p.field(v.typ, key)
		v = tsxValue{v.code + "." + exported(key), field.typ}
	}
	return v
}

func (p *tsxParser) bridge(module string) tsxValue {
	p.uses[module] = true
	p.need("(")
	args := []string{"ctx"}
	for !p.take(")") {
		if p.take("{") {
			for !p.take("}") {
				key := p.id()
				var value tsxValue
				if p.take(":") {
					value = p.expr()
				} else {
					value = p.lookup(key)
				}
				args = append(args, strconv.Quote(key), value.code)
				if !p.take(",") {
					p.need("}")
					break
				}
			}
		} else {
			args = append(args, p.expr().code)
		}
		if !p.take(",") {
			p.need(")")
			break
		}
	}
	fn := "urls.Reverse"
	if module == "static" {
		fn = "static.URL"
	}
	return tsxValue{fn + "(" + strings.Join(args, ",") + ")", "url"}
}

func (v tsxValue) condition() string {
	switch v.typ {
	case "ui.Content":
		return "!" + v.code + ".Empty()"
	case "string":
		return v.code + ` != ""`
	case "float64", "int":
		return v.code + " != 0"
	}
	return v.code
}

func (p *tsxParser) expr() tsxValue {
	v := p.atom()
	switch op := p.peek(); op {
	case "===", "!==", ">", "<", ">=", "<=":
		p.pos += len(op)
		rhs := p.atom()
		if len(op) == 3 {
			op = op[:2]
		}
		v = tsxValue{v.code + " " + op + " " + rhs.code, "bool"}
	case "+":
		p.fail(p.pos, "dynamic concatenation is unsupported", classHint)
	}
	return v
}

// Scalar ternaries lower to a typed Go expression. Markup branches are
// handled separately by node, which emits ordinary templ control flow.
func (p *tsxParser) scalar() tsxValue {
	v := p.expr()
	if p.take("?") {
		a := p.expr()
		p.need(":")
		b := p.expr()
		if a.typ != b.typ || a.typ != "string" && a.typ != "float64" && a.typ != "bool" {
			p.fail(p.pos, "incompatible branches", tsxHint)
		}
		return tsxValue{fmt.Sprintf("func() %s { if %s { return %s }; return %s }()", a.typ, v.condition(), a.code, b.code), a.typ}
	}
	return v
}

// A CVA table is consumed at compile time. Preserve source order so that
// identical inputs generate identical class lists.
type variant struct {
	base     string
	choices  []variantChoice
	defaults map[string]tsxValue
}

type variantChoice struct{ axis, key, classes string }

func (p *tsxParser) object(visit func(string)) {
	p.need("{")
	for !p.take("}") {
		var key string
		if t := p.peek(); strings.HasPrefix(t, "\"") || strings.HasPrefix(t, "'") {
			key = p.quoted()
		} else {
			key = p.id()
		}
		p.need(":")
		visit(key)
		if !p.take(",") {
			p.need("}")
			break
		}
	}
}

func (p *tsxParser) parseVariant() {
	name := p.id()
	p.need("=")
	p.need("cva")
	p.need("(")
	v := variant{base: strconv.Quote(p.quoted()), defaults: map[string]tsxValue{}}
	if p.take(",") {
		p.object(func(key string) {
			switch key {
			case "variants":
				p.object(func(axis string) {
					p.object(func(option string) {
						v.choices = append(v.choices, variantChoice{axis, option, strconv.Quote(p.quoted())})
					})
				})
			case "defaultVariants":
				p.object(func(axis string) { v.defaults[axis] = p.literal() })
			default:
				p.fail(p.pos, "unsupported cva option", classHint)
			}
		})
	}
	p.take(",")
	p.need(")")
	p.take(";")
	p.variants[name] = v
}

func (p *tsxParser) classes(n string) tsxValue {
	p.need("(")
	var list []string
	if v, ok := p.variants[n]; ok {
		list = append(list, v.base)
		args := map[string]tsxValue{}
		if p.peek() == "{" {
			p.need("{")
			for !p.take("}") {
				key := p.id()
				if p.take(":") {
					arg := p.expr()
					if strings.Contains(arg.code, "templ.Classes(") {
						p.fail(p.pos, "nested variant expansion is unsupported", classHint)
					}
					args[key] = arg
				} else {
					args[key] = p.lookup(key)
				}
				if !p.take(",") {
					p.need("}")
					break
				}
			}
		}
		p.need(")")
		for _, choice := range v.choices {
			arg, ok := args[choice.axis]
			if !ok {
				arg, ok = v.defaults[choice.axis]
			}
			if !ok {
				continue
			}
			key := strconv.Quote(choice.key)
			if arg.typ == "bool" && (choice.key == "true" || choice.key == "false") {
				key = choice.key
			}
			list = append(list, "templ.KV("+choice.classes+","+arg.code+" == "+key+")")
		}
	} else {
		for !p.take(")") {
			if p.peek() == "{" {
				p.object(func(key string) { list = append(list, "templ.KV("+strconv.Quote(key)+","+p.expr().condition()+")") })
			} else {
				a := p.scalar()
				if p.take("&&") {
					list = append(list, "templ.KV("+strconv.Quote(p.quoted())+","+a.condition()+")")
				} else {
					list = append(list, a.code)
				}
			}
			if !p.take(",") {
				p.need(")")
				break
			}
		}
	}
	return tsxValue{"templ.Classes(" + strings.Join(list, ",") + ").String()", "string"}
}
