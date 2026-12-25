// Package ui provides typed, request-local server component composition.
// Markup bodies are compiled from .templ files by cicadel ui generate.
package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/a-h/templ"
	templruntime "github.com/a-h/templ/runtime"
	"github.com/cicadalabsmv/cicadel/pkg/response"
)

// Diagnostic is the stable JSON error envelope. Locations are one-based.
type Diagnostic struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	File    string   `json:"file,omitempty"`
	Line    int      `json:"line,omitempty"`
	Column  int      `json:"column,omitempty"`
	FixHint string   `json:"fix_hint,omitempty"`
	Stack   []string `json:"stack,omitempty"`
	Cause   error    `json:"-"`
}

func (d *Diagnostic) Error() string {
	return fmt.Sprintf("%s %s:%d:%d: %s [%s]", d.Code, d.File, d.Line, d.Column, d.Message, strings.Join(d.Stack, " → "))
}
func (d *Diagnostic) Unwrap() error      { return d.Cause }
func failure(code, message string) error { return &Diagnostic{Code: code, Message: message} }

// Content is an HTML fragment, never an attribute, script, or CSS value.
// Its zero value is empty content. Only trusted Go component implementations can
// construct content from a templ.Component; request strings use Text.
type Content struct{ component templ.Component }

func (c Content) Render(ctx context.Context, w io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.component == nil {
		return nil
	}
	return c.component.Render(ctx, w)
}
func (c Content) Empty() bool { return c.component == nil }
func Text(s string) Content {
	return Content{templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		_, err := io.WriteString(w, html.EscapeString(s))
		return err
	})}
}

// Fragment adapts trusted compiled markup. Never implement it by writing input
// strings as HTML. No string-to-trusted-HTML or SafeURL escape hatch is provided.
func Fragment(c templ.Component) Content { return Content{c} }
func Group(children ...Content) Content {
	copyOf := append([]Content(nil), children...)
	return Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		for _, c := range copyOf {
			if err := c.Render(ctx, w); err != nil {
				return err
			}
		}
		return nil
	}))
}

type NoSlots struct{}

// Definition owns a public Go props and slots contract. Validate and Defaults
// must be pure and must not mutate maps/pointers in caller-owned values.
type Definition[P, S any] struct {
	Name     string
	Source   string
	Defaults func(P) P
	Validate func(P, S) error
	Body     func(P, S) templ.Component
}

func (d Definition[P, S]) Call(initial P, s S) Content {
	return Fragment(templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		p := initial
		state, _ := ctx.Value(renderKey{}).(*renderState)
		if state == nil {
			state = &renderState{limit: 64}
			state.stack = state.buf[:0]
			ctx = context.WithValue(ctx, renderKey{}, state)
		}
		if state.limit == 0 {
			state.limit = 64
		}
		prevLen := len(state.stack)
		state.stack = append(state.stack, d.Name)
		if len(state.stack) > state.limit {
			err := annotate(fmt.Errorf("component depth limit exceeded"), d.Source, 0, 0, state.stack)
			popRenderFrame(state, prevLen)
			return err
		}
		if err := ctx.Err(); err != nil {
			err = annotate(err, d.Source, 0, 0, state.stack)
			popRenderFrame(state, prevLen)
			return err
		}
		if d.Body == nil {
			err := annotate(fmt.Errorf("component has no body"), d.Source, 0, 0, state.stack)
			popRenderFrame(state, prevLen)
			return err
		}
		if d.Defaults != nil {
			p = d.Defaults(p)
		}
		if d.Validate != nil {
			if err := d.Validate(p, s); err != nil {
				err = annotate(err, d.Source, 0, 0, state.stack)
				popRenderFrame(state, prevLen)
				return err
			}
		}
		body := d.Body(p, s)
		if body == nil {
			err := annotate(fmt.Errorf("component body is nil"), d.Source, 0, 0, state.stack)
			popRenderFrame(state, prevLen)
			return err
		}
		err := body.Render(ctx, w)
		if err != nil {
			err = annotate(err, d.Source, 0, 0, state.stack)
		}
		popRenderFrame(state, prevLen)
		return err
	}))
}

func popRenderFrame(state *renderState, prevLen int) {
	state.stack[prevLen] = ""
	state.stack = state.stack[:prevLen]
}

type renderKey struct{}
type renderState struct {
	stack []string
	buf   [64]string
	limit int
}

const maxPooledBoundedCap = 64 << 10

var (
	renderStatePool = sync.Pool{
		New: func() any { return new(renderState) },
	}
	templBufferPool = sync.Pool{
		New: func() any { return new(templruntime.Buffer) },
	}
	boundedPool = sync.Pool{
		New: func() any { return new(bounded) },
	}
)

func getRenderState(depth int) *renderState {
	s := renderStatePool.Get().(*renderState)
	s.limit = depth
	s.stack = s.buf[:0]
	return s
}

func putRenderState(s *renderState) {
	clear(s.stack)
	s.stack = nil
	s.limit = 0
	renderStatePool.Put(s)
}

func getTemplBuffer(w io.Writer) *templruntime.Buffer {
	b := templBufferPool.Get().(*templruntime.Buffer)
	b.Reset(w)
	return b
}

func putTemplBuffer(b *templruntime.Buffer) {
	b.Reset(io.Discard)
	b.Underlying = nil
	templBufferPool.Put(b)
}

func getBounded(ctx context.Context, max int) *bounded {
	b := boundedPool.Get().(*bounded)
	b.Reset()
	b.ctx = ctx
	b.max = max
	return b
}

func putBounded(b *bounded) {
	b.ctx = nil
	b.max = 0
	if b.Cap() > maxPooledBoundedCap {
		return
	}
	b.Reset()
	boundedPool.Put(b)
}

// Renderer owns limits, not request state. Zero values use 64 frames / 4 MiB.
// Rendering is always buffered. On render failure no bytes/headers are written.
type Renderer struct{ MaxDepth, MaxBytes int }
type bounded struct {
	bytes.Buffer
	ctx context.Context
	max int
}

func (b *bounded) WriteString(s string) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(s) > b.max-b.Len() {
		return 0, failure("UI_LIMIT", "render output exceeds byte limit")
	}
	return b.Buffer.WriteString(s)
}
func (b *bounded) Write(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > b.max-b.Len() {
		return 0, failure("UI_LIMIT", "render output exceeds byte limit")
	}
	return b.Buffer.Write(p)
}
func (r Renderer) renderInto(ctx context.Context, c Content, b *bounded) error {
	depth := r.MaxDepth
	if depth <= 0 {
		depth = 64
	}
	state := getRenderState(depth)
	defer putRenderState(state)
	ctx = context.WithValue(ctx, renderKey{}, state)
	buffer := getTemplBuffer(b)
	defer putTemplBuffer(buffer)
	if err := c.Render(ctx, buffer); err != nil {
		return err
	}
	if err := buffer.Flush(); err != nil {
		return err
	}
	return ctx.Err()
}
func (r Renderer) Render(ctx context.Context, c Content) ([]byte, error) {
	size := r.MaxBytes
	if size <= 0 {
		size = 4 << 20
	}
	b := &bounded{ctx: ctx, max: size}
	if err := r.renderInto(ctx, c, b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
func (r Renderer) HTML(ctx context.Context, w http.ResponseWriter, status int, c Content) error {
	size := r.MaxBytes
	if size <= 0 {
		size = 4 << 20
	}
	b := getBounded(ctx, size)
	defer putBounded(b)
	if err := r.renderInto(ctx, c, b); err != nil {
		return err
	}
	if err := response.HTML(w, status, b.Bytes()); err != nil {
		return &CommitError{err}
	}
	return nil
}

// Export erases only the registration container, never the callable contract.
// Override must preserve the exact named Go props/slots types and version.
type Export struct {
	name, source string
	contract     reflect.Type
	value        any
	version      int
	override     bool
	valid        bool
	replace      func(any) any
}

func (d Definition[P, S]) Export(version int) Export {
	return Export{name: d.Name, source: d.Source, contract: reflect.TypeFor[Definition[P, S]](), value: d, version: version, valid: d.Body != nil, replace: func(old any) any {
		base := old.(Definition[P, S])
		base.Body = d.Body
		base.Source = d.Source
		return base
	}}
}
func (d Definition[P, S]) Override(version int) Export {
	e := d.Export(version)
	e.override = true
	return e
}

type Library struct {
	Namespace  string
	Components []Export
}
type Registry struct{ entries map[string]Export }

func NewRegistry(libraries []Library, overrides []Export) (*Registry, error) {
	r := &Registry{entries: map[string]Export{}}
	for _, lib := range libraries {
		for _, e := range lib.Components {
			if !strings.HasPrefix(e.name, lib.Namespace+":") || strings.Count(e.name, ":") != 1 || e.version < 1 || e.override || !e.valid || strings.TrimPrefix(e.name, lib.Namespace+":") == "" {
				return nil, failure("UI_NAMESPACE", "invalid component export "+e.name+" in "+lib.Namespace)
			}
			if _, ok := r.entries[e.name]; ok {
				return nil, failure("UI_COLLISION", "duplicate component "+e.name)
			}
			r.entries[e.name] = e
		}
	}
	for _, e := range overrides {
		old, ok := r.entries[e.name]
		if !ok {
			return nil, failure("UI_UNKNOWN", "override target missing: "+e.name)
		}
		if !e.valid || !e.override || old.contract != e.contract || old.version != e.version {
			return nil, failure("UI_CONTRACT", "incompatible override: "+e.name)
		}
		if old.override {
			return nil, failure("UI_COLLISION", "duplicate override: "+e.name)
		}
		e.value = e.replace(old.value)
		r.entries[e.name] = e
	}
	return r, nil
}

// Resolve returns a typed factory; call once during host construction, then pass
// the resolved definition explicitly to pages. Overrides never use ambient state.
func Resolve[P, S any](r *Registry, original Definition[P, S]) (Definition[P, S], error) {
	if r == nil {
		return original, failure("UI_UNKNOWN", "nil registry")
	}
	e, ok := r.entries[original.Name]
	if !ok {
		return original, failure("UI_UNKNOWN", "component not registered: "+original.Name)
	}
	d, ok := e.value.(Definition[P, S])
	if !ok {
		return original, failure("UI_CONTRACT", "wrong contract: "+original.Name)
	}
	return d, nil
}

// Frame is emitted by the compiler for every markup component, including private
// bodies. It checks recursion/cancellation and attributes errors to source calls.
func Frame(name, file string, line, column int, body templ.Component) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		state, _ := ctx.Value(renderKey{}).(*renderState)
		if state == nil {
			state = &renderState{limit: 64}
			state.stack = state.buf[:0]
			ctx = context.WithValue(ctx, renderKey{}, state)
		}
		if state.limit == 0 {
			state.limit = 64
		}
		prevLen := len(state.stack)
		state.stack = append(state.stack, name)
		var err error
		if len(state.stack) > state.limit {
			err = fmt.Errorf("component depth limit exceeded")
		} else if err = ctx.Err(); err == nil {
			if _, ok := w.(*templruntime.Buffer); ok {
				err = body.Render(ctx, w)
			} else {
				buffer := getTemplBuffer(w)
				err = body.Render(ctx, buffer)
				if err == nil {
					err = buffer.Flush()
				}
				putTemplBuffer(buffer)
			}
		}
		if err != nil {
			err = annotate(err, file, line, column, state.stack)
		}
		state.stack[prevLen] = ""
		state.stack = state.stack[:prevLen]
		return err
	})
}

// CommitError means the HTTP status/headers have already been sent. Log it; do
// not attempt another HTTP response. Render errors never have this type.
type CommitError struct{ Cause error }

func (e *CommitError) Error() string { return "UI_WRITE: response committed: " + e.Cause.Error() }
func (e *CommitError) Unwrap() error { return e.Cause }
func Committed(err error) bool       { var e *CommitError; return errors.As(err, &e) }

func annotate(err error, file string, line, column int, stack []string) error {
	if err == nil {
		return nil
	}
	var existing *Diagnostic
	if errors.As(err, &existing) {
		if len(existing.Stack) > 0 {
			return err
		}
		copied := *existing
		copied.Stack = append([]string(nil), stack...)
		if copied.File == "" {
			copied.File = file
			copied.Line = line
			copied.Column = column
		}
		return &copied
	}
	diagnostic := &Diagnostic{Code: "UI_RENDER", Message: err.Error(), File: file, Line: line, Column: column, Stack: append([]string(nil), stack...), Cause: err}
	var te templ.Error
	if errors.As(err, &te) {
		diagnostic.File = te.FileName
		diagnostic.Line = te.Line
		diagnostic.Column = te.Col
	}
	return diagnostic
}

// WriteLiteral is a compiler target for trusted source literals. Unlike the
// upstream development writer, it never reads environment variables or files.
// Application input belongs in Text, not this low-level generated-code API.
func WriteLiteral(w io.Writer, _ int, s string) error { _, err := io.WriteString(w, s); return err }
