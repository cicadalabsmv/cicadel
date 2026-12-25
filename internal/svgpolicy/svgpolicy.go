// Package svgpolicy is the allowlist for inline SVG shared by the component
// compiler (uic) and runtime icon loading (ui.LoadIcons). It admits static
// vector drawing only: no scripts, styles, foreign content, links, external
// images, animation or event handlers.
package svgpolicy

import "strings"

// elements are compared lowercased; SVG source keeps its own case.
var elements = map[string]bool{
	"svg": true, "g": true, "path": true, "circle": true, "ellipse": true,
	"line": true, "polyline": true, "polygon": true, "rect": true,
	"title": true, "desc": true, "defs": true, "symbol": true, "use": true,
	"lineargradient": true, "radialgradient": true, "stop": true,
	"clippath": true, "mask": true, "pattern": true, "marker": true,
	"text": true, "tspan": true,
}

// textElements may contain character data.
var textElements = map[string]bool{"title": true, "desc": true, "text": true, "tspan": true}

var attributes = map[string]bool{
	"id": true, "class": true, "role": true, "viewbox": true, "width": true, "height": true,
	"x": true, "y": true, "x1": true, "y1": true, "x2": true, "y2": true,
	"cx": true, "cy": true, "r": true, "rx": true, "ry": true, "fx": true, "fy": true,
	"dx": true, "dy": true, "d": true, "points": true, "pathlength": true,
	"fill": true, "fill-rule": true, "fill-opacity": true, "clip-rule": true,
	"clip-path": true, "mask": true, "marker-start": true, "marker-mid": true, "marker-end": true,
	"stroke": true, "stroke-width": true, "stroke-linecap": true, "stroke-linejoin": true,
	"stroke-miterlimit": true, "stroke-dasharray": true, "stroke-dashoffset": true,
	"stroke-opacity": true, "opacity": true, "transform": true, "preserveaspectratio": true,
	"focusable": true, "offset": true, "stop-color": true, "stop-opacity": true,
	"gradientunits": true, "gradienttransform": true, "spreadmethod": true,
	"clippathunits": true, "maskunits": true, "maskcontentunits": true,
	"patternunits": true, "patterncontentunits": true, "patterntransform": true,
	"markerwidth": true, "markerheight": true, "markerunits": true, "refx": true, "refy": true, "orient": true,
	"vector-effect": true, "shape-rendering": true, "color": true, "visibility": true, "display": true,
	"font-size": true, "font-family": true, "font-weight": true, "font-style": true,
	"text-anchor": true, "dominant-baseline": true, "letter-spacing": true,
	"version": true, "xml:space": true, "xmlns": true, "xmlns:xlink": true, "tabindex": true,
}

// Namespaces are the only values accepted for xmlns attributes.
const (
	Namespace      = "http://www.w3.org/2000/svg"
	XLinkNamespace = "http://www.w3.org/1999/xlink"
)

// Element reports whether name (any case) may appear inside an svg element.
func Element(name string) bool { return elements[strings.ToLower(name)] }

// Text reports whether name may contain character data.
func Text(name string) bool { return textElements[strings.ToLower(name)] }

// Reference reports whether attr is an href that must be a same-document
// fragment ("#id") on a use element.
func Reference(attr string) bool {
	attr = strings.ToLower(attr)
	return attr == "href" || attr == "xlink:href"
}

// Attribute reports whether attr may appear on an SVG element. ARIA and data
// attributes are allowed; href is checked separately with Reference.
func Attribute(attr string) bool {
	attr = strings.ToLower(attr)
	return attributes[attr] || strings.HasPrefix(attr, "aria-") || strings.HasPrefix(attr, "data-")
}

// Value checks a literal attribute value. Paint and reference values may only
// point inside the document (url(#id)); xmlns values must be the SVG and XLink
// namespaces; references must be "#id" on use.
func Value(element, attr, value string) bool {
	attr = strings.ToLower(attr)
	switch {
	case attr == "xmlns":
		return value == Namespace
	case attr == "xmlns:xlink":
		return value == XLinkNamespace
	case Reference(attr):
		return strings.EqualFold(element, "use") && Fragment(value)
	}
	lower := strings.ToLower(value)
	for i := strings.Index(lower, "url("); i >= 0; i = strings.Index(lower, "url(") {
		rest := strings.TrimLeft(lower[i+4:], " \t\n\r\f'\"")
		if !strings.HasPrefix(rest, "#") {
			return false
		}
		lower = rest
	}
	return !strings.ContainsAny(value, "\x00") && !strings.Contains(lower, "javascript:") && !strings.Contains(lower, "expression(")
}

// Fragment reports whether v is a same-document reference such as "#icon-1".
func Fragment(v string) bool {
	if len(v) < 2 || v[0] != '#' {
		return false
	}
	for _, c := range v[1:] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}
