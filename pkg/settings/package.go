package settings

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Redacted replaces the value of a secret package setting wherever settings
// are described.
const Redacted = "[redacted]"

// Field describes one environment-overridable package setting. Value is the
// resolved value formatted for display; it is Redacted for secret fields and
// empty before resolution. Env is the conventional variable declared with
// env=NAME, if any. Source is "default", "environment" (read from Key) or
// "conventional" (read from Env).
type Field struct {
	Name   string `json:"name"`
	Key    string `json:"key"`
	Env    string `json:"env,omitempty"`
	Type   string `json:"type"`
	Secret bool   `json:"secret"`
	Value  string `json:"value"`
	Source string `json:"source,omitempty"`
}

// PackageSettings is the untyped view the application uses to resolve, check
// and describe an installable app's settings. *Package[T] implements it.
type PackageSettings interface {
	// ResolvePackage applies environment overrides for app once. Later calls
	// keep the first result; resolving under another app name is an error.
	ResolvePackage(app string, lookup func(string) (string, bool)) error
	// PackageFields returns the declared fields in declaration order.
	PackageFields(app string) ([]Field, error)
	// PackageErr is the resolution or validation error, if any.
	PackageErr() error
}

// Package holds an installable app's typed settings. Construct a fresh one per
// application from the defaults the project passed in Go. The application
// resolves it before Start with Settings.Env; read the result with Value.
//
// T must be a struct. Exported fields tagged `setting:"NAME"` may be
// overridden by CICADEL_<APP>_<NAME>; `setting:"NAME,secret"` marks a value
// that is never displayed. `setting:"NAME,env=CONVENTIONAL"` also reads a
// conventional variable such as OPENROUTER_API_KEY when CICADEL_<APP>_<NAME>
// is unset; options may be combined in any order. Untagged fields (handles,
// callbacks) are left as given. Supported types are string, bool, signed and unsigned integers,
// floats, time.Duration and []string (comma separated). If T implements
// Validate() error, it runs after overrides; its errors must not include values.
type Package[T any] struct {
	mu       sync.Mutex
	defaults T
	app      string
	value    atomic.Pointer[T] // published once, including on validation failure
	sources  map[string]string
	err      error
}

// NewPackage records defaults without reading the environment.
func NewPackage[T any](defaults T) *Package[T] {
	return &Package[T]{defaults: defaults}
}

// Resolve applies overrides for app (once) and returns the resolved value.
// Construction-time packages call it themselves before using the value.
func (p *Package[T]) Resolve(app string, lookup func(string) (string, bool)) (T, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if value := p.value.Load(); value != nil {
		if p.app != app {
			var zero T
			return zero, fmt.Errorf("app %s settings are already resolved for app %s", app, p.app)
		}
		return *value, p.err
	}
	value, sources, err := loadPackage(app, p.defaults, lookup)
	p.app, p.sources, p.err = app, sources, err
	p.value.Store(&value)
	return value, err
}

// ResolvePackage implements PackageSettings.
func (p *Package[T]) ResolvePackage(app string, lookup func(string) (string, bool)) error {
	_, err := p.Resolve(app, lookup)
	return err
}

// Value returns the resolved settings, or the defaults before resolution.
// After a successful Start the value is valid.
func (p *Package[T]) Value() T {
	if value := p.value.Load(); value != nil {
		return *value
	}
	return p.defaults
}

// PackageErr implements PackageSettings.
func (p *Package[T]) PackageErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// PackageFields implements PackageSettings. Secret values are redacted.
func (p *Package[T]) PackageFields(app string) ([]Field, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	specs, err := packageSpecs(app, reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	value := reflect.ValueOf(p.defaults)
	if resolved := p.value.Load(); resolved != nil && p.err == nil {
		value = reflect.ValueOf(*resolved)
	}
	fields := make([]Field, len(specs))
	for i, s := range specs {
		f := Field{Name: s.name, Key: s.key, Env: s.env, Type: s.kind, Secret: s.secret, Value: Redacted, Source: "default"}
		if p.sources != nil && p.err == nil {
			f.Source = p.sources[s.key]
		}
		if !s.secret {
			f.Value = format(value.Field(s.index))
		}
		fields[i] = f
	}
	return fields, nil
}

// LoadPackage resolves typed package settings without retaining them.
func LoadPackage[T any](app string, defaults T, lookup func(string) (string, bool)) (T, error) {
	value, _, err := loadPackage(app, defaults, lookup)
	return value, err
}

// PackagePrefix returns the environment namespace for app, CICADEL_<APP>_.
func PackagePrefix(app string) string { return "CICADEL_" + strings.ToUpper(app) + "_" }

// CoreKeys lists the environment variables Load reads for project settings.
// Package keys may not collide with them.
func CoreKeys() []string {
	return []string{"CICADEL_ADDRESS", "CICADEL_ALLOWED_HOSTS", "CICADEL_CACHE_URL", "CICADEL_CONN_MAX_IDLE_TIME", "CICADEL_CONN_MAX_LIFETIME", "CICADEL_CONTENT_SECURITY_POLICY", "CICADEL_CSRF_TRUSTED_ORIGINS", "CICADEL_DEBUG", "CICADEL_FRAME_SOURCES", "CICADEL_HSTS_SECONDS", "CICADEL_IDLE_TIMEOUT", "CICADEL_MAX_BODY_BYTES", "CICADEL_MAX_IDLE_CONNS", "CICADEL_MAX_OPEN_CONNS", "CICADEL_READ_TIMEOUT", "CICADEL_SECRET_KEY", "CICADEL_SECRET_KEY_FALLBACKS", "CICADEL_SECURE_COOKIES", "CICADEL_SECURE_REDIRECT", "CICADEL_SHUTDOWN_TIMEOUT", "CICADEL_SKIP_DEFAULT_TRANSACTION", "CICADEL_STATIC_URL", "CICADEL_STYLE_ATTRIBUTES", "CICADEL_TRUSTED_PROXIES", "CICADEL_WRITE_TIMEOUT", "DATABASE_URL"}
}

var (
	packageApp  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	settingName = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)
	envName     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
	duration    = reflect.TypeFor[time.Duration]()
	stringList  = reflect.TypeFor[[]string]()
)

type spec struct {
	index  int
	name   string
	key    string
	kind   string
	secret bool
	env    string
}

func packageSpecs(app string, t reflect.Type) ([]spec, error) {
	if !packageApp.MatchString(app) {
		return nil, fmt.Errorf("package settings require a lowercase app name of at most 40 characters")
	}
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("app %s settings must be a struct", app)
	}
	var specs []spec
	seen, seenEnv := map[string]string{}, map[string]string{}
	for i := range t.NumField() {
		field := t.Field(i)
		tag, ok := field.Tag.Lookup("setting")
		if !ok {
			continue
		}
		if !field.IsExported() {
			return nil, fmt.Errorf("app %s setting %s must be exported", app, field.Name)
		}
		name, options, hasOptions := strings.Cut(tag, ",")
		if !settingName.MatchString(name) {
			return nil, fmt.Errorf("app %s setting %s: tag must be NAME[,secret][,env=VAR] with NAME in upper snake case", app, field.Name)
		}
		if other, dup := seen[name]; dup {
			return nil, fmt.Errorf("app %s settings %s and %s share name %s", app, other, field.Name, name)
		}
		seen[name] = field.Name
		secret, conventional, err := settingOptions(options, hasOptions)
		if err != nil {
			return nil, fmt.Errorf("app %s setting %s: %w", app, field.Name, err)
		}
		if conventional != "" {
			if other, dup := seenEnv[conventional]; dup {
				return nil, fmt.Errorf("app %s settings %s and %s share environment variable %s", app, other, field.Name, conventional)
			}
			seenEnv[conventional] = field.Name
		}
		kind := kindOf(field.Type)
		if kind == "" {
			return nil, fmt.Errorf("app %s setting %s has unsupported type %s", app, field.Name, field.Type)
		}
		specs = append(specs, spec{index: i, name: field.Name, key: PackagePrefix(app) + name, kind: kind, secret: secret, env: conventional})
	}
	return specs, nil
}

// settingOptions parses the options after NAME: secret and env=VAR, each at
// most once. VAR must be an upper-case environment identifier outside the
// CICADEL_ namespace and not a project settings key.
func settingOptions(options string, present bool) (secret bool, conventional string, err error) {
	if !present {
		return false, "", nil
	}
	for _, option := range strings.Split(options, ",") {
		switch value, isEnv := strings.CutPrefix(option, "env="); {
		case option == "secret" && !secret:
			secret = true
		case isEnv && conventional == "":
			if !envName.MatchString(value) {
				return false, "", errors.New("env= needs an upper-case environment variable name")
			}
			if strings.HasPrefix(value, "CICADEL_") || slices.Contains(CoreKeys(), value) {
				return false, "", fmt.Errorf("env=%s is reserved for Cicadel settings", value)
			}
			conventional = value
		default:
			return false, "", fmt.Errorf("tag option %q is unknown or repeated; use secret and env=VAR at most once each", option)
		}
	}
	return secret, conventional, nil
}

func kindOf(t reflect.Type) string {
	switch {
	case t == duration:
		return "duration"
	case t == stringList:
		return "list"
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "int"
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "uint"
	case reflect.Float32, reflect.Float64:
		return "float"
	}
	return ""
}

func loadPackage[T any](app string, defaults T, lookup func(string) (string, bool)) (T, map[string]string, error) {
	specs, err := packageSpecs(app, reflect.TypeFor[T]())
	if err != nil {
		return defaults, nil, err
	}
	out := reflect.New(reflect.TypeFor[T]()).Elem()
	out.Set(reflect.ValueOf(defaults))
	sources := make(map[string]string, len(specs))
	var errs []error
	for _, s := range specs {
		dst := out.Field(s.index)
		if s.kind == "list" {
			// Own slice storage so overrides never alias project defaults.
			dst.Set(reflect.ValueOf(slices.Clone(dst.Interface().([]string))))
		}
		sources[s.key] = "default"
		if lookup == nil {
			continue
		}
		key, source := s.key, "environment"
		raw, ok := lookup(key)
		if !ok && s.env != "" {
			key, source = s.env, "conventional"
			raw, ok = lookup(key)
		}
		if !ok {
			continue
		}
		sources[s.key] = source
		if e := parseInto(dst, s.kind, raw); e != nil {
			errs = append(errs, fmt.Errorf("%s must be %s", key, e.Error()))
		}
	}
	value := out.Interface().(T)
	if len(errs) == 0 {
		if v, ok := any(&value).(interface{ Validate() error }); ok {
			if e := v.Validate(); e != nil {
				errs = append(errs, fmt.Errorf("app %s settings: %w", app, e))
			}
		}
	}
	return value, sources, errors.Join(errs...)
}

// parseInto returns a description of the expected form, never the input.
func parseInto(dst reflect.Value, kind, raw string) error {
	switch kind {
	case "string":
		dst.SetString(raw)
	case "list":
		var items []string
		for _, item := range strings.Split(raw, ",") {
			if item = strings.TrimSpace(item); item != "" {
				items = append(items, item)
			}
		}
		dst.Set(reflect.ValueOf(items))
	case "bool":
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return errors.New("a boolean")
		}
		dst.SetBool(b)
	case "duration":
		d, err := time.ParseDuration(raw)
		if err != nil {
			return errors.New("a duration")
		}
		dst.SetInt(int64(d))
	case "int":
		n, err := strconv.ParseInt(raw, 10, dst.Type().Bits())
		if err != nil {
			return errors.New("an integer in range")
		}
		dst.SetInt(n)
	case "uint":
		n, err := strconv.ParseUint(raw, 10, dst.Type().Bits())
		if err != nil {
			return errors.New("a non-negative integer in range")
		}
		dst.SetUint(n)
	case "float":
		n, err := strconv.ParseFloat(raw, dst.Type().Bits())
		if err != nil {
			return errors.New("a number")
		}
		dst.SetFloat(n)
	}
	return nil
}

func format(v reflect.Value) string {
	if v.Type() == duration {
		return time.Duration(v.Int()).String()
	}
	if v.Type() == stringList {
		return strings.Join(v.Interface().([]string), ",")
	}
	return fmt.Sprint(v.Interface())
}
