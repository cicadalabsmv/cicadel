// Package events provides typed application events: an installed app declares
// the events it emits, other apps subscribe to them, and the application
// validates both when it is constructed.
//
// Events replace Django signals with explicit registration. There is no global
// registry and no import-time connection: an app lists its declarations in
// App.Events and its handlers in App.Subscriptions, and cicadel.New builds an
// immutable Dispatcher from the installed apps. Handlers run synchronously, in
// app dependency order and then declaration order, on the emitting goroutine.
//
// Emit finds the dispatcher in the context. Requests, app Start and cleanup
// hooks, and commands run through management receive it automatically; other
// work, such as a background job, attaches it with Application.Context. Without
// a dispatcher in the context Emit has no subscribers and returns nil.
package events

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

// MaxDepth bounds nested emission: a handler may emit further events, but a
// chain deeper than MaxDepth fails with ErrDepth instead of overflowing the
// stack through an accidental cycle.
const MaxDepth = 16

// ErrDepth reports emission nested more than MaxDepth levels.
var ErrDepth = errors.New("events: nested emission exceeds MaxDepth")

var (
	ownerLabel = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	eventLabel = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// spec is the identity of a declared event. Its address, not its name, is what
// subscriptions refer to, so two declarations can never be confused.
type spec struct{ owner, name string }

// Declaration is an event of any payload type. *Event[T] implements it; other
// packages cannot, which keeps every declaration constructed by New.
type Declaration interface {
	// Name is "<owner>.<name>", for example "accounts.logged_in".
	Name() string
	// Owner is the label of the app that declares and emits the event.
	Owner() string
	identity() *spec
}

// Event is a declared event whose handlers receive a payload of type T.
// Declare it once as a package-level variable of the owning app and list it in
// that app's App.Events.
type Event[T any] struct{ s spec }

// New declares an event owned by the app labelled owner. Both labels are
// lowercase identifiers. It panics on an invalid label because declarations
// are package-level variables, like regexp.MustCompile.
func New[T any](owner, name string) *Event[T] {
	if !ownerLabel.MatchString(owner) {
		panic(fmt.Sprintf("events: invalid owner app label %q", owner))
	}
	if !eventLabel.MatchString(name) {
		panic(fmt.Sprintf("events: invalid event name %q", name))
	}
	return &Event[T]{spec{owner, name}}
}

func (e *Event[T]) Name() string    { return e.s.owner + "." + e.s.name }
func (e *Event[T]) Owner() string   { return e.s.owner }
func (e *Event[T]) identity() *spec { return &e.s }

// Handler receives an event payload. An error stops the emission and is
// returned to the emitter wrapped in a *HandlerError.
type Handler[T any] func(context.Context, T) error

// Handle subscribes fn to the event. List the result in App.Subscriptions;
// a nil fn is rejected when the application is constructed.
func (e *Event[T]) Handle(fn Handler[T]) Subscription {
	s := Subscription{event: e}
	if fn != nil {
		s.handler = func(ctx context.Context, payload any) error { return fn(ctx, payload.(T)) }
	}
	return s
}

// Emit runs the event's handlers with payload, in order, and stops at the
// first error, which it returns as a *HandlerError. It checks ctx before each
// handler and returns ctx.Err() once ctx is done. A handler panic propagates
// to the emitter, as an HTTP handler panic would.
//
// Emitters decide what a handler error means. The convention for first-party
// apps is: emit inside the transaction that made the change and pass the
// transaction in the payload, so a handler error rolls the change back and a
// handler can defer side effects with database.OnCommit.
func (e *Event[T]) Emit(ctx context.Context, payload T) error {
	d := FromContext(ctx)
	if d == nil {
		return nil
	}
	return d.emit(ctx, e, payload)
}

// Subscription connects a handler to a declared event. Create it with
// Event.Handle.
type Subscription struct {
	event   Declaration
	handler func(context.Context, any) error
}

// Event returns the subscribed event, or nil for a zero Subscription.
func (s Subscription) Event() Declaration { return s.event }

// HandlerError reports which subscriber failed an emission.
type HandlerError struct {
	Event string // declared event name
	App   string // subscribing app
	Err   error
}

func (e *HandlerError) Error() string {
	return fmt.Sprintf("event %s: handler in app %s: %v", e.Event, e.App, e.Err)
}
func (e *HandlerError) Unwrap() error { return e.Err }

// App lists one installed app's event contributions. cicadel.New builds these
// from App.Events and App.Subscriptions; tests of an emitting package may
// build a Dispatcher directly.
type App struct {
	Name          string
	Events        []Declaration
	Subscriptions []Subscription
}

type entry struct {
	app string
	fn  func(context.Context, any) error
}

// Dispatcher holds the validated subscriptions of one application. It is
// immutable after construction and safe for concurrent use.
type Dispatcher struct {
	declared map[*spec]string // spec -> owning app
	handlers map[*spec][]entry
}

// NewDispatcher validates apps, given in dependency order, and returns their
// dispatcher. Every event must be declared by the app that owns its label,
// at most once, with a name no other declaration uses. Every subscription
// must name an event declared by one of apps and have a handler.
func NewDispatcher(apps ...App) (*Dispatcher, error) {
	d := &Dispatcher{declared: map[*spec]string{}, handlers: map[*spec][]entry{}}
	names := map[string]bool{}
	seenApps := map[string]bool{}
	for _, app := range apps {
		if app.Name == "" || seenApps[app.Name] {
			return nil, fmt.Errorf("events: missing or duplicate app name %q", app.Name)
		}
		seenApps[app.Name] = true
		for _, declaration := range app.Events {
			if declaration == nil {
				return nil, fmt.Errorf("app %s: nil event declaration", app.Name)
			}
			s := declaration.identity()
			if s.owner != app.Name {
				return nil, fmt.Errorf("app %s: declares event %s, which belongs to app %s", app.Name, declaration.Name(), s.owner)
			}
			if _, exists := d.declared[s]; exists {
				return nil, fmt.Errorf("app %s: event %s is declared twice", app.Name, declaration.Name())
			}
			if names[declaration.Name()] {
				return nil, fmt.Errorf("app %s: event name %s is already declared by another event value", app.Name, declaration.Name())
			}
			names[declaration.Name()] = true
			d.declared[s] = app.Name
		}
	}
	for _, app := range apps {
		for i, subscription := range app.Subscriptions {
			if subscription.event == nil {
				return nil, fmt.Errorf("app %s: subscription %d has no event; create it with Event.Handle", app.Name, i)
			}
			name := subscription.event.Name()
			if subscription.handler == nil {
				return nil, fmt.Errorf("app %s: subscription to %s has a nil handler", app.Name, name)
			}
			s := subscription.event.identity()
			if _, ok := d.declared[s]; !ok {
				return nil, fmt.Errorf("app %s: subscribes to %s, which no installed app declares (is app %s installed?)", app.Name, name, s.owner)
			}
			d.handlers[s] = append(d.handlers[s], entry{app.Name, subscription.handler})
		}
	}
	return d, nil
}

// Subscribers lists the apps subscribed to event, in the order their handlers
// run; an app appears once per subscription.
func (d *Dispatcher) Subscribers(event Declaration) []string {
	if d == nil || event == nil {
		return nil
	}
	handlers := d.handlers[event.identity()]
	out := make([]string, len(handlers))
	for i, h := range handlers {
		out[i] = h.app
	}
	return out
}

type dispatcherKey struct{}
type depthKey struct{}

// WithDispatcher returns ctx carrying d. A nil d removes any dispatcher, so
// events emitted with the result have no subscribers.
func WithDispatcher(ctx context.Context, d *Dispatcher) context.Context {
	return context.WithValue(ctx, dispatcherKey{}, d)
}

// FromContext returns the dispatcher carried by ctx, or nil.
func FromContext(ctx context.Context) *Dispatcher {
	d, _ := ctx.Value(dispatcherKey{}).(*Dispatcher)
	return d
}

func (d *Dispatcher) emit(ctx context.Context, event Declaration, payload any) error {
	handlers := d.handlers[event.identity()]
	if len(handlers) == 0 {
		return nil
	}
	depth, _ := ctx.Value(depthKey{}).(int)
	if depth >= MaxDepth {
		return fmt.Errorf("event %s: %w", event.Name(), ErrDepth)
	}
	nested := context.WithValue(ctx, depthKey{}, depth+1)
	for _, h := range handlers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.fn(nested, payload); err != nil {
			return &HandlerError{Event: event.Name(), App: h.app, Err: err}
		}
	}
	return nil
}
