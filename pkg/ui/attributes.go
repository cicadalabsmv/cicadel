package ui

import (
	"fmt"
	"github.com/a-h/templ"
	"net/url"
	"sort"
	"strings"
	"unicode"
)

// Attributes is an ordered forwarding input. Later values win except class,
// which merges unique whitespace-delimited tokens in first-seen order.
type Attribute struct {
	Name  string
	Value any
}
type Attributes []Attribute

var boolAttrs = map[string]bool{"disabled": true, "required": true, "checked": true, "selected": true, "multiple": true, "readonly": true, "autofocus": true, "hidden": true, "open": true}
var textAttrs = map[string]bool{"id": true, "class": true, "title": true, "name": true, "value": true, "type": true, "role": true, "placeholder": true, "autocomplete": true, "for": true, "maxlength": true, "min": true, "max": true, "step": true, "method": true, "alt": true, "width": true, "height": true, "tabindex": true}

// URL rejects control characters, protocol-relative URLs and unsafe schemes.
func URL(s string) (string, error) {
	if strings.TrimSpace(s) != s || strings.Contains(s, "\\") || strings.HasPrefix(s, "//") {
		return "", failure("UI_URL", "unsafe URL")
	}
	for _, c := range s {
		if unicode.IsControl(c) {
			return "", failure("UI_URL", "URL contains control characters")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", failure("UI_URL", "malformed URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "", "https", "http", "mailto", "tel":
		return s, nil
	default:
		return "", failure("UI_URL", "unsupported URL scheme")
	}
}
func Merge(groups ...Attributes) (templ.Attributes, error) {
	values := templ.Attributes{}
	var classes []string
	var seen map[string]bool
	hasClass := false
	for _, group := range groups {
		for _, a := range group {
			name := a.Name
			if name == "" {
				return nil, failure("UI_ATTRIBUTE", "attribute names must be lowercase")
			}
			for i := 0; i < len(name); i++ {
				c := name[i]
				if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
					continue
				}
				if c >= 'A' && c <= 'Z' {
					return nil, failure("UI_ATTRIBUTE", "attribute names must be lowercase")
				}
				// Check non-ASCII uppercase characters to match strings.ToLower error wording.
				if c >= 0x80 && strings.ToLower(name) != name {
					return nil, failure("UI_ATTRIBUTE", "attribute names must be lowercase")
				}
				return nil, failure("UI_ATTRIBUTE", "invalid attribute name")
			}
			if boolAttrs[name] {
				v, ok := a.Value.(bool)
				if !ok {
					return nil, failure("UI_ATTRIBUTE", "boolean required for "+name)
				}
				values[name] = v
				continue
			}
			v, ok := a.Value.(string)
			if !ok {
				return nil, failure("UI_ATTRIBUTE", "string required for "+name)
			}
			isURL := name == "href" || name == "src" || name == "action" || name == "formaction" || name == "poster" || strings.Contains(name, "url") || strings.Contains(name, "uri") || strings.Contains(name, "src") || strings.HasSuffix(name, "-href")
			if !(textAttrs[name] || isURL || strings.HasPrefix(name, "aria-") || strings.HasPrefix(name, "data-")) {
				return nil, failure("UI_ATTRIBUTE", "forwarding forbidden for "+name)
			}
			if strings.HasPrefix(name, "on") || name == "srcdoc" || name == "srcset" {
				return nil, failure("UI_ATTRIBUTE", "forwarding forbidden for "+name)
			}
			if isURL {
				var err error
				v, err = URL(v)
				if err != nil {
					return nil, err
				}
			}
			if name == "class" {
				hasClass = true
				for _, token := range strings.Fields(v) {
					if seen == nil {
						seen = map[string]bool{}
					}
					if !seen[token] {
						classes = append(classes, token)
						seen[token] = true
					}
				}
				continue
			}
			values[name] = v
		}
	}
	if hasClass {
		values["class"] = strings.Join(classes, " ")
	}
	return values, nil
}

// AttributeNames is useful when inspecting the normalized forwarding contract.
func AttributeNames(a templ.Attributes) []string {
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func Required(name, value string) error {
	if value == "" {
		return fmt.Errorf("required prop %s is empty", name)
	}
	return nil
}
