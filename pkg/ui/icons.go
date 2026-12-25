package ui

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/internal/svgpolicy"
)

// Icons is an immutable set of SVG icons loaded from files and checked against
// the inline SVG policy: static vector elements and attributes only, no
// scripts, styles, links, external references or event handlers. Load it once
// at startup and share it; it is safe for concurrent use.
type Icons struct{ icons map[string]icon }

type icon struct {
	openPrefix string // pre-serialized "<svg" + escaped root attrs (except class/aria/role/focusable)
	class      string // normalized space-separated root classes from source file
	inner      string // sanitized, escaped child markup
}

// MaxIconBytes bounds each icon file.
const MaxIconBytes = 64 << 10

// LoadIcons reads every *.svg file directly inside dir of fsys. The icon name
// is the file name without .svg. A file outside the policy is an error naming
// it, so a bad icon fails at startup instead of rendering.
func LoadIcons(fsys fs.FS, dir string) (*Icons, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	set := &Icons{icons: map[string]icon{}}
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".svg" {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".svg")
		file := path.Join(dir, e.Name())
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		if len(data) > MaxIconBytes {
			return nil, &Diagnostic{Code: "UI_ICON", File: file, Message: "icon exceeds MaxIconBytes"}
		}
		parsed, err := parseIcon(data)
		if err != nil {
			return nil, &Diagnostic{Code: "UI_ICON", File: file, Message: err.Error(), Cause: err}
		}
		set.icons[name] = parsed
	}
	if len(set.icons) == 0 {
		return nil, &Diagnostic{Code: "UI_ICON", File: dir, Message: "no .svg icons found"}
	}
	return set, nil
}

// Names returns the loaded icon names in sorted order.
func (s *Icons) Names() []string {
	names := make([]string, 0, len(s.icons))
	for n := range s.icons {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Has reports whether name is loaded.
func (s *Icons) Has(name string) bool { _, ok := s.icons[name]; return ok }

// Icon renders a decorative icon (aria-hidden) with class added to the file's
// classes. An unknown name fails the render with a UI_ICON diagnostic.
func (s *Icons) Icon(name, class string) Content { return s.render(name, class, "") }

// Labeled renders an icon that conveys meaning on its own, with role="img"
// and aria-label. label must not be empty.
func (s *Icons) Labeled(name, class, label string) Content {
	if label == "" {
		return Fragment(templ.ComponentFunc(func(context.Context, io.Writer) error {
			return &Diagnostic{Code: "UI_ICON", Message: "icon " + name + " requires a label"}
		}))
	}
	return s.render(name, class, label)
}

func (s *Icons) render(name, class, label string) Content {
	return Fragment(templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		ic, ok := s.icons[name]
		if !ok {
			return &Diagnostic{Code: "UI_ICON", Message: "unknown icon " + name}
		}
		if _, err := io.WriteString(w, ic.openPrefix); err != nil {
			return err
		}
		classes := joinIconClasses(ic.class, class)
		if classes != "" {
			if _, err := io.WriteString(w, ` class="`); err != nil {
				return err
			}
			if _, err := io.WriteString(w, html.EscapeString(classes)); err != nil {
				return err
			}
			if _, err := io.WriteString(w, `"`); err != nil {
				return err
			}
		}
		if label == "" {
			if _, err := io.WriteString(w, ` aria-hidden="true" focusable="false">`); err != nil {
				return err
			}
		} else {
			if _, err := io.WriteString(w, ` role="img" aria-label="`); err != nil {
				return err
			}
			if _, err := io.WriteString(w, html.EscapeString(label)); err != nil {
				return err
			}
			if _, err := io.WriteString(w, `" focusable="false">`); err != nil {
				return err
			}
		}
		if ic.inner != "" {
			if _, err := io.WriteString(w, ic.inner); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "</svg>")
		return err
	}))
}

func joinIconClasses(base, extra string) string {
	extraTrim := strings.TrimSpace(extra)
	if extraTrim == "" {
		return base
	}
	if !strings.ContainsAny(extraTrim, "\t\n\v\f\r") && !strings.Contains(extraTrim, "  ") {
		if base == "" {
			return extraTrim
		}
		return base + " " + extraTrim
	}
	if base == "" {
		return strings.Join(strings.Fields(extraTrim), " ")
	}
	return base + " " + strings.Join(strings.Fields(extraTrim), " ")
}

// parseIcon re-serializes an SVG document through the policy. Comments,
// processing instructions and doctypes are dropped; anything else outside the
// policy is an error rather than being silently removed.
func parseIcon(data []byte) (icon, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	var out icon
	var inner strings.Builder
	var stack []string
	root := false
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return icon{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := qualified(t.Name)
			if len(stack) == 0 {
				if root || name != "svg" {
					return icon{}, errors.New("an icon file holds exactly one root svg element")
				}
				root = true
			} else if !svgpolicy.Element(name) {
				return icon{}, errors.New("svg element " + name + " is unsupported")
			}
			var attrs [][2]string
			for _, a := range t.Attr {
				an := qualified(a.Name)
				switch {
				case an == "xmlns" || an == "xmlns:xlink":
					if !svgpolicy.Value(name, an, a.Value) {
						return icon{}, errors.New("unexpected namespace " + a.Value)
					}
					continue // the browser's HTML parser assigns the SVG namespace
				case svgpolicy.Reference(an):
					if !svgpolicy.Value(name, an, a.Value) {
						return icon{}, errors.New("svg href must be a same-document reference (#id) on a use element")
					}
				case !svgpolicy.Attribute(an):
					return icon{}, errors.New("svg attribute " + an + " is unsupported")
				case !svgpolicy.Value(name, an, a.Value):
					return icon{}, errors.New("svg attribute " + an + " may only reference the document (url(#id))")
				}
				attrs = append(attrs, [2]string{an, a.Value})
			}
			if len(stack) == 0 {
				var open strings.Builder
				open.WriteString("<svg")
				for _, a := range attrs {
					switch strings.ToLower(a[0]) {
					case "class":
						out.class = strings.Join(strings.Fields(a[1]), " ")
					case "aria-hidden", "aria-label", "role", "focusable":
					default:
						open.WriteByte(' ')
						open.WriteString(a[0])
						open.WriteString(`="`)
						open.WriteString(html.EscapeString(a[1]))
						open.WriteByte('"')
					}
				}
				out.openPrefix = open.String()
			} else {
				inner.WriteString("<" + name)
				for _, a := range attrs {
					inner.WriteString(" " + a[0] + `="` + html.EscapeString(a[1]) + `"`)
				}
				inner.WriteString(">")
			}
			stack = append(stack, name)
		case xml.EndElement:
			if len(stack) == 0 {
				return icon{}, errors.New("unbalanced svg")
			}
			name := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if len(stack) > 0 {
				inner.WriteString("</" + name + ">")
			}
		case xml.CharData:
			if len(stack) == 0 || strings.TrimSpace(string(t)) == "" {
				if len(stack) > 1 {
					inner.WriteString(html.EscapeString(string(t)))
				}
				continue
			}
			if !svgpolicy.Text(stack[len(stack)-1]) {
				return icon{}, errors.New("text is only allowed in title, desc, text and tspan")
			}
			inner.WriteString(html.EscapeString(string(t)))
		case xml.Comment, xml.ProcInst, xml.Directive:
		}
	}
	if !root || len(stack) != 0 {
		return icon{}, errors.New("an icon file holds exactly one root svg element")
	}
	out.inner = inner.String()
	return out, nil
}

func qualified(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}
