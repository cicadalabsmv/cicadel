package ui

import (
	"math"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// StyleValue is a typed CSS value: a Length, Number, Color or ImageURL.
// Values are validated when Style builds the declaration list.
type StyleValue interface {
	css() (string, styleKind, error)
}

type styleKind int

const (
	kindLength styleKind = 1 << iota
	kindNumber
	kindColor
	kindImage
)

// Length is a CSS length or percentage. Build one with Px, Rem, Em, Percent,
// Vw or Vh.
type Length struct {
	value float64
	unit  string
}

func Px(v float64) Length      { return Length{v, "px"} }
func Rem(v float64) Length     { return Length{v, "rem"} }
func Em(v float64) Length      { return Length{v, "em"} }
func Percent(v float64) Length { return Length{v, "%"} }
func Vw(v float64) Length      { return Length{v, "vw"} }
func Vh(v float64) Length      { return Length{v, "vh"} }

func (l Length) css() (string, styleKind, error) {
	if l.unit == "" {
		return "", 0, failure("UI_STYLE", "length requires a unit constructor such as ui.Px")
	}
	n, err := number(l.value)
	return n + l.unit, kindLength, err
}

// Number is a unitless CSS number such as an opacity or z-index.
type Number float64

func (n Number) css() (string, styleKind, error) {
	s, err := number(float64(n))
	return s, kindNumber, err
}

func number(v float64) (string, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "", failure("UI_STYLE", "style numbers must be finite")
	}
	return strconv.FormatFloat(v, 'f', -1, 64), nil
}

// Color is a hex color (#rgb, #rgba, #rrggbb or #rrggbbaa), "currentColor" or
// "transparent". Other syntaxes are rejected rather than sanitized.
type Color string

func isHexColor(s string) bool {
	if len(s) == 0 || s[0] != '#' {
		return false
	}
	n := len(s) - 1
	if n != 3 && n != 4 && n != 6 && n != 8 {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func (c Color) css() (string, styleKind, error) {
	if isHexColor(string(c)) || c == "currentColor" || c == "transparent" {
		return string(c), kindColor, nil
	}
	return "", 0, failure("UI_STYLE", "colors must be hex, currentColor or transparent")
}

// ImageURL is a background image location. It must pass ui.URL; it is emitted
// as a quoted url(). The Content-Security-Policy img-src still applies.
type ImageURL string

func (u ImageURL) css() (string, styleKind, error) {
	s, err := URL(string(u))
	if err != nil {
		return "", 0, err
	}
	if s == "" || strings.ContainsAny(s, "\"'()\n\r\f") {
		return "", 0, failure("UI_STYLE", "image URL contains characters that cannot appear in url()")
	}
	return `url("` + s + `")`, kindImage, nil
}

// Declaration is one property and its typed value. Create it with Prop.
type Declaration struct {
	property string
	value    StyleValue
}

// Prop pairs a CSS property with a typed value. Standard properties are
// allowlisted by value kind; custom properties (--name) accept any value kind,
// so a Tailwind class such as w-(--progress) can read a computed value.
func Prop(property string, value StyleValue) Declaration {
	return Declaration{property: property, value: value}
}

func isCustomProperty(s string) bool {
	if len(s) < 3 || s[0] != '-' || s[1] != '-' {
		return false
	}
	c := s[2]
	if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
		return false
	}
	for i := 3; i < len(s); i++ {
		c = s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

var styleProperties = map[string]styleKind{}

func init() {
	for _, p := range strings.Fields(`width height min-width min-height max-width max-height
		top right bottom left inset margin margin-top margin-right margin-bottom margin-left
		padding padding-top padding-right padding-bottom padding-left gap row-gap column-gap
		flex-basis font-size line-height letter-spacing border-width border-radius
		outline-offset text-indent translate`) {
		styleProperties[p] = kindLength
	}
	for _, p := range strings.Fields(`opacity z-index order flex-grow flex-shrink`) {
		styleProperties[p] = kindNumber
	}
	styleProperties["line-height"] |= kindNumber
	for _, p := range strings.Fields(`color background-color border-color outline-color
		accent-color caret-color fill stroke text-decoration-color`) {
		styleProperties[p] = kindColor
	}
	styleProperties["background-image"] = kindImage
}

// Style validates declarations and returns a value for a component's style
// expression attribute: style={ ui.Style(ui.Prop("width", ui.Percent(40))) }.
// Static styles belong in classes. Browsers apply style attributes only when
// the Content-Security-Policy allows them; set Settings.StyleAttributes.
func Style(declarations ...Declaration) (templ.SafeCSS, error) {
	if len(declarations) == 0 {
		return "", nil
	}
	var b strings.Builder
	var seen map[string]bool
	if len(declarations) > 8 {
		seen = make(map[string]bool, len(declarations))
	}
	for i, d := range declarations {
		if d.value == nil {
			return "", failure("UI_STYLE", "style property "+d.property+" has no value")
		}
		value, kind, err := d.value.css()
		if err != nil {
			return "", err
		}
		allowed, ok := styleProperties[d.property]
		if !ok && isCustomProperty(d.property) {
			allowed, ok = kindLength|kindNumber|kindColor|kindImage, true
		}
		if !ok {
			return "", failure("UI_STYLE", "style property "+strconv.Quote(d.property)+" is unsupported; use a class")
		}
		if allowed&kind == 0 {
			return "", failure("UI_STYLE", "style property "+d.property+" does not accept this value type")
		}
		if seen != nil {
			if seen[d.property] {
				return "", failure("UI_STYLE", "style property "+d.property+" is repeated")
			}
			seen[d.property] = true
		} else {
			for j := 0; j < i; j++ {
				if declarations[j].property == d.property {
					return "", failure("UI_STYLE", "style property "+d.property+" is repeated")
				}
			}
		}
		b.WriteString(d.property)
		b.WriteByte(':')
		b.WriteString(value)
		b.WriteByte(';')
	}
	return templ.SafeCSS(b.String()), nil
}
