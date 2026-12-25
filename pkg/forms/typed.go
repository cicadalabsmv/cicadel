package forms

import (
	"cmp"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Errors contains safe display messages; the empty key is a form-wide error.
type Errors map[string]string

func (e Errors) Error() string { return "form validation failed" }

type Choice struct{ Value, Label string }
type Options struct {
	Name, Label, Help, Widget, Step string
	Required                        bool
	Initial                         []string
	Choices                         []Choice
}
type Validator[T any] func(T) string

// Field is constructed with Typed or a built-in constructor. Parsers and
// validators are pure and concurrency-safe; parser error details are not displayed.
type Field struct {
	options  Options
	multiple bool
	clean    func([]string) (any, string)
}
type Definition struct {
	fields []Field
	checks []func(*Bound) Errors
}
type Bound struct {
	definition *Definition
	raw        url.Values
	cleaned    map[string]any
	errors     Errors
	submitted  bool
}
type BoundField struct {
	Multiple bool
	Options
	Values []string
	Error  string
}

func Typed[T any](o Options, parse func(string) (T, error), validators ...Validator[T]) Field {
	if o.Widget == "number" && o.Step == "" {
		switch any(*new(T)).(type) {
		case float32, float64:
			o.Step = "any"
		}
	}
	return Field{options: o, clean: func(raw []string) (any, string) {
		text := ""
		if len(raw) > 0 {
			text = raw[0]
		}
		v, err := parse(text)
		if err != nil {
			return nil, "Enter a valid value."
		}
		for _, check := range validators {
			if msg := check(v); msg != "" {
				return nil, msg
			}
		}
		return v, ""
	}}
}
func Text(o Options, validators ...Validator[string]) Field {
	return Typed(o, func(s string) (string, error) { return s, nil }, validators...)
}
func Integer(o Options, validators ...Validator[int64]) Field {
	if o.Widget == "" {
		o.Widget = "number"
	}
	return Typed(o, func(s string) (int64, error) {
		if s == "" {
			return 0, nil
		}
		return strconv.ParseInt(s, 10, 64)
	}, validators...)
}
func Number(o Options, validators ...Validator[float64]) Field {
	if o.Widget == "" {
		o.Widget = "number"
	}
	if o.Widget == "number" && o.Step == "" {
		o.Step = "any"
	}
	return Typed(o, func(s string) (float64, error) {
		if s == "" {
			return 0, nil
		}
		v, e := strconv.ParseFloat(s, 64)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			e = fmt.Errorf("non-finite")
		}
		return v, e
	}, validators...)
}
func Boolean(o Options, validators ...Validator[bool]) Field {
	if o.Widget == "" {
		o.Widget = "checkbox"
	}
	return Typed(o, func(s string) (bool, error) {
		switch s {
		case "", "false", "0":
			return false, nil
		case "on", "true", "1":
			return true, nil
		}
		return false, fmt.Errorf("invalid boolean")
	}, validators...)
}
func Date(o Options, validators ...Validator[time.Time]) Field {
	if o.Widget == "" {
		o.Widget = "date"
	}
	return Typed(o, func(s string) (time.Time, error) {
		if s == "" {
			return time.Time{}, nil
		}
		return time.Parse("2006-01-02", s)
	}, validators...)
}

// Timestamp requires an explicit RFC3339 offset and returns UTC.
func Timestamp(o Options, validators ...Validator[time.Time]) Field {
	return Typed(o, func(s string) (time.Time, error) {
		if s == "" {
			return time.Time{}, nil
		}
		v, e := time.Parse(time.RFC3339Nano, s)
		return v.UTC(), e
	}, validators...)
}
func Select(o Options) Field {
	if o.Widget == "" {
		o.Widget = "select"
	}
	allowed := make(map[string]struct{}, len(o.Choices))
	for _, c := range o.Choices {
		allowed[c.Value] = struct{}{}
	}
	return Text(o, func(v string) string {
		if v == "" && !o.Required {
			return ""
		}
		if _, ok := allowed[v]; ok {
			return ""
		}
		return "Select an available choice."
	})
}
func Multiple(o Options) Field {
	if o.Widget == "" {
		o.Widget = "select"
	}
	allowed := make(map[string]struct{}, len(o.Choices))
	for _, c := range o.Choices {
		allowed[c.Value] = struct{}{}
	}
	return Field{options: o, multiple: true, clean: func(v []string) (any, string) {
		var seen map[string]struct{}
		if len(v) > 1 {
			seen = make(map[string]struct{}, len(v))
		}
		for _, x := range v {
			if seen != nil {
				if _, dup := seen[x]; dup {
					return nil, "Submit each choice once."
				}
				seen[x] = struct{}{}
			}
			if _, ok := allowed[x]; !ok {
				return nil, "Select available choices."
			}
		}
		return append([]string(nil), v...), ""
	}}
}
func New(fields []Field, checks ...func(*Bound) Errors) (*Definition, error) {
	d := &Definition{checks: append([]func(*Bound) Errors(nil), checks...)}
	seen := map[string]bool{}
	for _, f := range fields {
		if f.options.Name == "" || seen[f.options.Name] || f.clean == nil {
			return nil, fmt.Errorf("invalid or duplicate field %q", f.options.Name)
		}
		seen[f.options.Name] = true
		f.options.Initial = append([]string(nil), f.options.Initial...)
		f.options.Choices = append([]Choice(nil), f.options.Choices...)
		if f.options.Label == "" {
			f.options.Label = f.options.Name
		}
		if f.options.Widget == "" {
			f.options.Widget = "text"
		}
		options := map[string]bool{}
		for _, c := range f.options.Choices {
			if options[c.Value] {
				return nil, fmt.Errorf("duplicate choice in %s", f.options.Name)
			}
			options[c.Value] = true
		}
		d.fields = append(d.fields, f)
	}
	for _, c := range checks {
		if c == nil {
			return nil, fmt.Errorf("nil form validator")
		}
	}
	return d, nil
}
func copyValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, x := range v {
		out[k] = append([]string(nil), x...)
	}
	return out
}
func (d *Definition) Initial() *Bound {
	v := make(url.Values, len(d.fields))
	for _, f := range d.fields {
		v[f.options.Name] = append([]string(nil), f.options.Initial...)
	}
	return &Bound{definition: d, raw: v}
}
func (d *Definition) Bind(values url.Values) *Bound {
	b := &Bound{definition: d, raw: copyValues(values), cleaned: make(map[string]any, len(d.fields)), submitted: true}
	setErr := func(name, msg string) {
		if b.errors == nil {
			b.errors = Errors{}
		}
		b.errors[name] = msg
	}
	for _, f := range d.fields {
		v := b.raw[f.options.Name]
		if !f.multiple && len(v) > 1 {
			setErr(f.options.Name, "Submit one value.")
			continue
		}
		valid := true
		for _, s := range v {
			if !utf8.ValidString(s) {
				valid = false
				break
			}
		}
		if !valid {
			setErr(f.options.Name, "Enter valid text.")
			continue
		}
		if f.options.Required && (len(v) == 0 || (len(v) == 1 && strings.TrimSpace(v[0]) == "")) {
			setErr(f.options.Name, "This field is required.")
			continue
		}
		value, msg := f.clean(v)
		if msg != "" {
			setErr(f.options.Name, msg)
		} else {
			b.cleaned[f.options.Name] = value
		}
	}
	if len(b.errors) == 0 {
		for _, check := range d.checks {
			for k, msg := range check(b) {
				if msg != "" {
					setErr(k, msg)
				}
			}
		}
	}
	return b
}
func (b *Bound) Valid() bool { return b.submitted && len(b.errors) == 0 }
func (b *Bound) Errors() Errors {
	out := make(Errors, len(b.errors))
	for k, v := range b.errors {
		out[k] = v
	}
	return out
}
func (b *Bound) Values() url.Values { return copyValues(b.raw) }
func Value[T any](b *Bound, name string) (T, bool) {
	v, ok := b.cleaned[name].(T)
	if list, yes := any(v).([]string); yes {
		v = any(append([]string(nil), list...)).(T)
	}
	return v, ok
}
func (b *Bound) Fields() []BoundField {
	out := make([]BoundField, 0, len(b.definition.fields))
	for _, f := range b.definition.fields {
		o := f.options
		o.Initial = append([]string(nil), o.Initial...)
		o.Choices = append([]Choice(nil), o.Choices...)
		values := append([]string(nil), b.raw[o.Name]...)
		if o.Widget == "password" || o.Widget == "file" {
			values = nil
		}
		out = append(out, BoundField{f.multiple, o, values, b.errors[o.Name]})
	}
	return out
}
func Length(min, max int) Validator[string] {
	return func(v string) string {
		n := utf8.RuneCountInString(v)
		if n < min || (max > 0 && n > max) {
			if max <= 0 {
				return fmt.Sprintf("Use at least %d characters.", min)
			}
			return fmt.Sprintf("Use between %d and %d characters.", min, max)
		}
		return ""
	}
}
func Range[T cmp.Ordered](min, max T) Validator[T] {
	return func(v T) string {
		if v < min || v > max {
			return fmt.Sprintf("Use a value between %v and %v.", min, max)
		}
		return ""
	}
}

// Email accepts a bare mailbox of at most 254 bytes, or an empty optional value.
func Email(v string) string {
	if v == "" {
		return ""
	}
	if len(v) > 254 || strings.ContainsAny(v, "\r\n\x00") || !utf8.ValidString(v) {
		return "Enter an email address."
	}
	a, e := mail.ParseAddress(v)
	if e != nil || a.Address != v {
		return "Enter an email address."
	}
	return ""
}
func WebURL(v string) string {
	if v == "" {
		return ""
	}
	u, e := url.Parse(v)
	if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "Enter an HTTP or HTTPS URL."
	}
	return ""
}
func Pattern(re *regexp.Regexp, message string) Validator[string] {
	return func(v string) string {
		if re == nil || !re.MatchString(v) {
			return message
		}
		return ""
	}
}
func Accepted(v bool) string {
	if !v {
		return "This must be accepted."
	}
	return ""
}
