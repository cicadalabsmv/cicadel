package ui

import (
	"context"
	"fmt"
	"regexp"
)

var helperOwner = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
var helperName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type helperSpec struct{ owner, name string }

// Helper identifies a typed, app-owned render helper. Declare it once and
// register its implementation in the owning app. Inputs and outputs are Go
// values; strings still require normal contextual HTML escaping.
type Helper[I, O any] struct{ spec *helperSpec }

// NewHelper declares a helper. Invalid labels panic, as with events.New.
func NewHelper[I, O any](owner, name string) *Helper[I, O] {
	if !helperOwner.MatchString(owner) || !helperName.MatchString(name) {
		panic(fmt.Sprintf("ui: invalid helper name %q.%q", owner, name))
	}
	return &Helper[I, O]{spec: &helperSpec{owner, name}}
}

// HelperExport associates a helper with an implementation. Create one with
// Helper.Export; zero exports and nil implementations are rejected at startup.
type HelperExport struct {
	spec *helperSpec
	fn   any
}

func (h *Helper[I, O]) Export(fn func(context.Context, I) (O, error)) HelperExport {
	if h == nil || h.spec == nil || fn == nil {
		return HelperExport{}
	}
	return HelperExport{spec: h.spec, fn: fn}
}

// HelperApp groups contributions from one installed app.
type HelperApp struct {
	Name    string
	Helpers []HelperExport
}

// HelperRegistry is immutable after construction. Implementations must be safe
// for concurrent use and must respect context cancellation.
type HelperRegistry struct{ entries map[*helperSpec]any }

// NewHelperRegistry validates ownership and rejects duplicate names.
func NewHelperRegistry(apps []HelperApp) (*HelperRegistry, error) {
	r := &HelperRegistry{entries: make(map[*helperSpec]any)}
	names := make(map[string]bool)
	for _, app := range apps {
		for _, export := range app.Helpers {
			if export.spec == nil || export.fn == nil || export.spec.owner != app.Name {
				return nil, fmt.Errorf("ui: invalid helper export in app %q", app.Name)
			}
			name := export.spec.owner + "." + export.spec.name
			if names[name] {
				return nil, fmt.Errorf("ui: duplicate helper %s", name)
			}
			names[name] = true
			r.entries[export.spec] = export.fn
		}
	}
	return r, nil
}

type helperRegistryKey struct{}

// WithHelperRegistry attaches a registry for work outside an Application.
func WithHelperRegistry(ctx context.Context, r *HelperRegistry) context.Context {
	return context.WithValue(ctx, helperRegistryKey{}, r)
}

// Call invokes the installed implementation. Missing registrations fail rather
// than silently falling back to a different package's helper.
func (h *Helper[I, O]) Call(ctx context.Context, input I) (O, error) {
	var zero O
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	r, _ := ctx.Value(helperRegistryKey{}).(*HelperRegistry)
	if h == nil || h.spec == nil || r == nil {
		return zero, fmt.Errorf("ui: helper is not installed")
	}
	fn, ok := r.entries[h.spec].(func(context.Context, I) (O, error))
	if !ok {
		return zero, fmt.Errorf("ui: helper %s.%s is not installed", h.spec.owner, h.spec.name)
	}
	return fn(ctx, input)
}
