package ui

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

// Response represents a deferred component response. Handlers construct and
// return a *Response without writing to the http.ResponseWriter immediately,
// allowing middleware to inspect or adjust status, headers, layouts, fragments
// and pre-render hooks before any HTML is rendered or written.
type Response struct {
	// Status is the HTTP status code. Zero defaults to 200 OK.
	Status int
	// Content is the primary component rendered for full-page requests.
	Content Content
	// Fragment is an optional partial representation rendered when the request
	// is an htmx partial request (HX-Request: true, HX-Request-Type: partial,
	// not HX-History-Restore-Request: true).
	Fragment Content
	// Header holds deferred response headers copied to w before writing.
	Header http.Header
	// Renderer configures depth and byte limits. Zero values use defaults.
	Renderer Renderer
	// Stream renders directly to the response writer with flushing instead of
	// buffering the entire document first. Once headers are sent in streaming
	// mode, rendering errors are returned wrapped in *CommitError.
	Stream bool

	hooks []func(context.Context, *Response) error
}

// NewResponse constructs a deferred component response with status and content.
func NewResponse(status int, content Content) *Response {
	if status == 0 {
		status = http.StatusOK
	}
	return &Response{
		Status:  status,
		Content: content,
		Header:  make(http.Header),
	}
}

// WithFragment attaches a partial component for htmx partial requests.
func (r *Response) WithFragment(fragment Content) *Response {
	r.Fragment = fragment
	return r
}

// WithHeader sets a deferred response header.
func (r *Response) WithHeader(key, value string) *Response {
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	r.Header.Set(key, value)
	return r
}

// WithStream switches this response to incremental streamed rendering.
func (r *Response) WithStream() *Response {
	r.Stream = true
	return r
}

// Wrap transforms the primary Content (for example, wrapping a view body in a
// shared layout shell in middleware) before rendering begins.
func (r *Response) Wrap(fn func(Content) Content) *Response {
	if fn != nil {
		r.Content = fn(r.Content)
	}
	return r
}

// AddHook registers a callback executed with the request context immediately
// before rendering begins. Hooks run in registration order; if any hook returns
// an error, rendering is aborted before writing to the http.ResponseWriter.
func (r *Response) AddHook(fn func(context.Context, *Response) error) *Response {
	if fn != nil {
		r.hooks = append(r.hooks, fn)
	}
	return r
}

// WriteTo runs pre-render hooks, selects the full or partial representation,
// applies deferred headers, and renders the component to w.
//
// In buffered mode (the default), rendering errors happen before any headers or
// bytes are written, so Committed(err) is false and callers can return an error
// page. In streamed mode, headers are written before rendering starts and any
// write or render failure is wrapped in *CommitError (Committed(err) == true).
func (r *Response) WriteTo(w http.ResponseWriter, req *http.Request) error {
	if r == nil {
		return failure("UI_RESPONSE", "nil deferred response")
	}
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, hook := range r.hooks {
		if err := hook(ctx, r); err != nil {
			return err
		}
	}
	status := r.Status
	if status == 0 {
		status = http.StatusOK
	}
	target := r.Content
	hasFragment := !r.Fragment.Empty()
	if hasFragment && isHTMXPartial(req) {
		target = r.Fragment
	}

	if !r.Stream {
		size := r.Renderer.MaxBytes
		if size <= 0 {
			size = 4 << 20
		}
		b := getBounded(ctx, size)
		defer putBounded(b)
		if err := r.Renderer.renderInto(ctx, target, b); err != nil {
			return err
		}
		applyDeferredHeaders(w, r.Header, hasFragment)
		if err := response.HTML(w, status, b.Bytes()); err != nil {
			return &CommitError{err}
		}
		return nil
	}

	depth, maxBytes := r.Renderer.MaxDepth, r.Renderer.MaxBytes
	if depth <= 0 {
		depth = 64
	}
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	applyDeferredHeaders(w, r.Header, hasFragment)
	h := w.Header()
	h.Del("Content-Length")
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "text/html; charset=utf-8")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(status)

	sw := &streamingWriter{
		w:   w,
		rc:  http.NewResponseController(w),
		ctx: ctx,
		max: maxBytes,
	}
	state := getRenderState(depth)
	defer putRenderState(state)
	renderCtx := context.WithValue(ctx, renderKey{}, state)
	buffer := getTemplBuffer(sw)
	defer putTemplBuffer(buffer)
	if err := target.Render(renderCtx, buffer); err != nil {
		return &CommitError{err}
	}
	if err := buffer.Flush(); err != nil {
		return &CommitError{err}
	}
	if err := ctx.Err(); err != nil {
		return &CommitError{err}
	}
	return nil
}

type streamingWriter struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	ctx     context.Context
	max     int
	written int
}

func (s *streamingWriter) Write(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(p) > s.max-s.written {
		return 0, failure("UI_LIMIT", "streamed render output exceeds byte limit")
	}
	n, err := s.w.Write(p)
	s.written += n
	if err != nil {
		return n, err
	}
	if ferr := s.rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
		return n, ferr
	}
	return n, nil
}

func isHTMXPartial(r *http.Request) bool {
	if r == nil {
		return false
	}
	return r.Header.Get("HX-Request") == "true" &&
		r.Header.Get("HX-Request-Type") == "partial" &&
		r.Header.Get("HX-History-Restore-Request") != "true"
}

func applyDeferredHeaders(w http.ResponseWriter, src http.Header, addHTMXVary bool) {
	dst := w.Header()
	for k, vals := range src {
		if strings.EqualFold(k, "Vary") {
			for _, v := range vals {
				response.AddVary(w, v)
			}
			continue
		}
		dst[k] = append([]string(nil), vals...)
	}
	if addHTMXVary {
		response.AddVary(w, "HX-Request", "HX-Request-Type", "HX-History-Restore-Request")
	}
}

// ResponseHandler returns a deferred *Response instead of writing directly to
// an http.ResponseWriter.
type ResponseHandler func(*http.Request) (*Response, error)

// ResponseMiddleware intercepts and modifies deferred component responses
// before they render.
type ResponseMiddleware func(ResponseHandler) ResponseHandler

// Handle adapts a ResponseHandler and optional ResponseMiddleware chain into a
// standard http.Handler. Middleware wraps h in declaration order (first listed
// runs outermost). If h or rendering fails before headers are committed, Handle
// writes a plain 500 error (which errorpages.Middleware renders as an HTML page).
func Handle(h ResponseHandler, mw ...ResponseMiddleware) http.Handler {
	wrapped := h
	for i := len(mw) - 1; i >= 0; i-- {
		if mw[i] != nil {
			wrapped = mw[i](wrapped)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := wrapped(r)
		if err != nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		if resp == nil {
			response.Error(w, http.StatusInternalServerError)
			return
		}
		if err := resp.WriteTo(w, r); err != nil && !Committed(err) {
			response.Error(w, http.StatusInternalServerError)
		}
	})
}
