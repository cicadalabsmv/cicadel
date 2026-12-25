package api

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type ruleKind uint8

const (
	ruleRequired ruleKind = iota + 1
	ruleEmail
	ruleURL
	ruleOneOf
	rulePattern
	ruleMin
	ruleMax
)

type compiledRule struct {
	kind       ruleKind
	oneof      []string
	pattern    *regexp.Regexp
	patternBad bool
	limit      float64
	limitBad   bool
}

type compiledField struct {
	index    int
	jsonName string
	skipJSON bool
	queryTag string
	pathTag  string
	required bool
	rules    []compiledRule
}

type structMeta struct {
	fields      []compiledField
	queryFields []compiledField
	pathFields  []compiledField
}

var structMetaCache sync.Map // map[reflect.Type]*structMeta

func getStructMeta(t reflect.Type) *structMeta {
	if cached, ok := structMetaCache.Load(t); ok {
		return cached.(*structMeta)
	}
	meta := &structMeta{
		fields: make([]compiledField, 0, t.NumField()),
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		jsonTag := f.Tag.Get("json")
		jsonName, _, _ := strings.Cut(jsonTag, ",")
		skipJSON := jsonName == "-"
		if jsonName == "" {
			jsonName = f.Name
		}
		queryTag := f.Tag.Get("query")
		if queryTag == "-" {
			queryTag = ""
		}
		pathTag := f.Tag.Get("path")
		if pathTag == "-" {
			pathTag = ""
		}
		rules, required := compileRules(f.Tag.Get("api"))
		cf := compiledField{
			index:    i,
			jsonName: jsonName,
			skipJSON: skipJSON,
			queryTag: queryTag,
			pathTag:  pathTag,
			required: required,
			rules:    rules,
		}
		if !skipJSON {
			meta.fields = append(meta.fields, cf)
		}
		if queryTag != "" {
			meta.queryFields = append(meta.queryFields, cf)
		}
		if pathTag != "" {
			meta.pathFields = append(meta.pathFields, cf)
		}
	}
	actual, _ := structMetaCache.LoadOrStore(t, meta)
	return actual.(*structMeta)
}

func compileRules(raw string) ([]compiledRule, bool) {
	if raw == "" {
		return nil, false
	}
	parts := strings.Split(raw, ",")
	rules := make([]compiledRule, 0, len(parts))
	required := false
	for _, rule := range parts {
		switch {
		case rule == "required":
			required = true
			rules = append(rules, compiledRule{kind: ruleRequired})
		case rule == "email":
			rules = append(rules, compiledRule{kind: ruleEmail})
		case rule == "url":
			rules = append(rules, compiledRule{kind: ruleURL})
		case strings.HasPrefix(rule, "oneof="):
			rules = append(rules, compiledRule{
				kind:  ruleOneOf,
				oneof: strings.Split(strings.TrimPrefix(rule, "oneof="), "|"),
			})
		case strings.HasPrefix(rule, "pattern="):
			re, err := regexp.Compile(strings.TrimPrefix(rule, "pattern="))
			rules = append(rules, compiledRule{
				kind:       rulePattern,
				pattern:    re,
				patternBad: err != nil,
			})
		case strings.HasPrefix(rule, "min="):
			limit, err := strconv.ParseFloat(rule[4:], 64)
			rules = append(rules, compiledRule{
				kind:     ruleMin,
				limit:    limit,
				limitBad: err != nil,
			})
		case strings.HasPrefix(rule, "max="):
			limit, err := strconv.ParseFloat(rule[4:], 64)
			rules = append(rules, compiledRule{
				kind:     ruleMax,
				limit:    limit,
				limitBad: err != nil,
			})
		}
	}
	return rules, required
}

// DecodeRequest decodes a JSON object and validates its exported fields. Fields
// use JSON names and `api` rules: required, email, url, min=N, max=N. For
// strings min/max count Unicode characters; for numbers they bound the value.
// A pointer distinguishes an omitted or null field from its zero value.
func DecodeRequest[T any](r *http.Request, maxBytes int64) (T, error) {
	var value T
	if err := DecodeLimited(r, &value, maxBytes); err != nil {
		return value, err
	}
	if err := Validate(value); err != nil {
		return value, err
	}
	return value, nil
}

// Validate applies `api` rules to a struct and returns client-safe field
// errors. Email and URL rules reuse the forms validators.
func Validate(value any) error {
	v := reflect.ValueOf(value)
	for v.IsValid() && v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return fmt.Errorf("api: nil validation value")
		}
		v = v.Elem()
	}
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return fmt.Errorf("api: validation requires a struct")
	}
	meta := getStructMeta(v.Type())
	var errs map[string]string
	for i := range meta.fields {
		f := &meta.fields[i]
		if len(f.rules) == 0 {
			continue
		}
		if msg := checkCompiledRules(v.Field(f.index), f.rules, f.required); msg != "" {
			if errs == nil {
				errs = make(map[string]string, 2)
			}
			errs[f.jsonName] = msg
		}
	}
	if len(errs) != 0 {
		return &RequestError{Status: http.StatusUnprocessableEntity, Code: "validation_error", Message: "Validation failed", Fields: errs}
	}
	return nil
}

func checkCompiledRules(v reflect.Value, rules []compiledRule, required bool) string {
	if len(rules) == 0 {
		return ""
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			if required {
				return "This field is required."
			}
			return ""
		}
		v = v.Elem()
	}
	isStr := v.Kind() == reflect.String
	var s string
	if isStr {
		s = v.String()
	}
	for i := range rules {
		r := &rules[i]
		switch r.kind {
		case ruleRequired:
			if v.IsZero() {
				return "This field is required."
			}
		case ruleEmail:
			if isStr {
				if msg := forms.Email(s); msg != "" {
					return msg
				}
			}
		case ruleURL:
			if isStr {
				if msg := forms.WebURL(s); msg != "" {
					return msg
				}
			}
		case ruleOneOf:
			if isStr && !contains(r.oneof, s) {
				return "Choose an allowed value."
			}
		case rulePattern:
			if isStr {
				if r.patternBad {
					return "Invalid validation rule."
				}
				if !r.pattern.MatchString(s) {
					return "Enter a value in the required format."
				}
			}
		case ruleMin, ruleMax:
			if r.limitBad {
				return "Invalid validation rule."
			}
			minimum := r.kind == ruleMin
			if isStr {
				n := utf8.RuneCountInString(s)
				if minimum && float64(n) < r.limit {
					return fmt.Sprintf("Use at least %g characters.", r.limit)
				}
				if !minimum && float64(n) > r.limit {
					return fmt.Sprintf("Use at most %g characters.", r.limit)
				}
			} else if n, ok := numeric(v); ok {
				if minimum && n < r.limit {
					return fmt.Sprintf("Use a value of at least %g.", r.limit)
				}
				if !minimum && n > r.limit {
					return fmt.Sprintf("Use a value of at most %g.", r.limit)
				}
			}
		}
	}
	return ""
}

func numeric(v reflect.Value) (float64, bool) {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(v.Uint()), true
	case reflect.Float32, reflect.Float64:
		return v.Float(), true
	}
	return 0, false
}

// BindQuery and BindPath bind only explicitly tagged exported fields. Supported
// types are string, bool, signed and unsigned integers, floats and time.Time
// (RFC3339). Duplicate query values are rejected.
func BindQuery[T any](r *http.Request) (T, error) {
	var out T
	v := reflect.ValueOf(&out).Elem()
	if v.Kind() != reflect.Struct {
		return out, fmt.Errorf("api: query binding requires a struct")
	}
	meta := getStructMeta(v.Type())
	var query url.Values
	if r.URL.RawQuery != "" {
		query = r.URL.Query()
	}
	var fields map[string]string
	for i := range meta.queryFields {
		f := &meta.queryFields[i]
		values := query[f.queryTag]
		if len(values) > 1 {
			if fields == nil {
				fields = make(map[string]string, 2)
			}
			fields[f.queryTag] = "Submit one value."
			continue
		}
		if len(values) == 0 {
			if f.required {
				if fields == nil {
					fields = make(map[string]string, 2)
				}
				fields[f.queryTag] = "This field is required."
			}
			continue
		}
		fv := v.Field(f.index)
		if err := setScalar(fv, values[0]); err != nil {
			if fields == nil {
				fields = make(map[string]string, 2)
			}
			fields[f.queryTag] = "Enter a valid value."
			continue
		}
		if msg := checkCompiledRules(fv, f.rules, f.required); msg != "" {
			if fields == nil {
				fields = make(map[string]string, 2)
			}
			fields[f.queryTag] = msg
		}
	}
	if len(fields) != 0 {
		return out, &RequestError{Status: http.StatusBadRequest, Code: "invalid_parameters", Message: "Invalid parameters", Fields: fields}
	}
	return out, nil
}

func BindPath[T any](r *http.Request) (T, error) {
	var out T
	v := reflect.ValueOf(&out).Elem()
	if v.Kind() != reflect.Struct {
		return out, fmt.Errorf("api: path binding requires a struct")
	}
	meta := getStructMeta(v.Type())
	var fields map[string]string
	for i := range meta.pathFields {
		f := &meta.pathFields[i]
		val := urls.Param(r, f.pathTag)
		if val == "" {
			if f.required {
				if fields == nil {
					fields = make(map[string]string, 2)
				}
				fields[f.pathTag] = "This field is required."
			}
			continue
		}
		fv := v.Field(f.index)
		if err := setScalar(fv, val); err != nil {
			if fields == nil {
				fields = make(map[string]string, 2)
			}
			fields[f.pathTag] = "Enter a valid value."
			continue
		}
		if msg := checkCompiledRules(fv, f.rules, f.required); msg != "" {
			if fields == nil {
				fields = make(map[string]string, 2)
			}
			fields[f.pathTag] = msg
		}
	}
	if len(fields) != 0 {
		return out, &RequestError{Status: http.StatusBadRequest, Code: "invalid_parameters", Message: "Invalid parameters", Fields: fields}
	}
	return out, nil
}

func setScalar(v reflect.Value, raw string) error {
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		v = v.Elem()
	}
	if v.Type() == reflect.TypeFor[time.Time]() {
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err == nil {
			v.Set(reflect.ValueOf(t.UTC()))
		}
		return err
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		n, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		v.SetBool(n)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(raw, v.Type().Bits())
		if err != nil {
			return err
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("non-finite number")
		}
		v.SetFloat(n)
	default:
		return fmt.Errorf("unsupported scalar type")
	}
	return nil
}

// Values returns a copy suitable for composing with forms.Definition.Bind.
func Values(r *http.Request) url.Values {
	v := url.Values{}
	for key, values := range r.URL.Query() {
		v[key] = append([]string(nil), values...)
	}
	return v
}
