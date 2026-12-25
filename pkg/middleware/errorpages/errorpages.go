// Package errorpages renders HTML error pages for browser requests and
// recovers handler panics as a 500 page, like Django's handler404/handler500
// and CSRF_FAILURE_VIEW.
//
// Handlers keep reporting errors the usual Go way, with http.Error or
// response.Error. Middleware replaces those plain-text error responses
// (status 400 or higher with a text/plain Content-Type) with a rendered page
// when the client explicitly accepts text/html, as browsers and htmx do. It also covers the router's own 404 and 405
// responses and CSRF failures. Responses a handler renders itself (HTML, JSON
// or any other content type) pass through unchanged, as do clients that ask
// only for non-HTML representations.
//
// Pages show fixed copy for the status, never the plain-text message, so
// error details written by a handler are not displayed. htmx partial requests
// receive no page: the response keeps its status, carries HX-Reswap: none and
// triggers the "cicadel:error" event with the status and title, so an error
// page never lands inside a fragment.
package errorpages

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"

	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/layout"
)

// Reason distinguishes error causes that share a status code.
type Reason string

// ReasonCSRF marks a 403 produced by failed CSRF validation.
const ReasonCSRF Reason = "csrf"

// Event is the htmx event triggered for errors on htmx partial requests.
// Its detail is {"status": <code>, "title": <title>}.
const Event = "cicadel:error"

// Error describes the error a page renders. Title and Description are fixed,
// safe copy for the status; they never contain the handler's message.
type Error struct {
	Status      int
	Title       string
	Description string
	Reason      Reason
	// RequestID is the observability request ID, when that middleware runs
	// outside this one. Show it so users can quote it in support requests.
	RequestID string
}

// Code returns the status as text, for templates.
func (e Error) Code() string { return strconv.Itoa(e.Status) }

// Options configure Middleware. Every field is optional.
type Options struct {
	// Debug replaces generic 5xx pages with local diagnostic information.
	// Enable only in a trusted development environment.
	Debug bool
	// Page renders the document for an error, normally with the project's
	// layout and stylesheet. Nil uses Default.
	Page func(r *http.Request, e Error) ui.Content
	// Logger records recovered panics and page rendering failures, with the
	// request ID when available. Nil uses slog.Default.
	Logger *slog.Logger
	// Report receives every recovered panic with its stack, for an error
	// tracker such as Sentry. It runs synchronously before the 500 page is
	// written and must not panic.
	Report func(r *http.Request, recovered any, stack []byte)
}

// New describes status with the built-in copy.
func New(status int, reason Reason) Error {
	e := Error{Status: status, Reason: reason}
	switch {
	case reason == ReasonCSRF:
		e.Title, e.Description = "Form expired", "This form has expired or was sent from another site. Go back, reload the page and try again."
	case status == http.StatusBadRequest:
		e.Title, e.Description = "Bad request", "The request could not be processed."
	case status == http.StatusUnauthorized:
		e.Title, e.Description = "Sign-in required", "Sign in to view this page."
	case status == http.StatusForbidden:
		e.Title, e.Description = "Access denied", "You do not have permission to view this page."
	case status == http.StatusNotFound:
		e.Title, e.Description = "Page not found", "The page you requested does not exist or has moved."
	case status == http.StatusMethodNotAllowed:
		e.Title, e.Description = "Method not allowed", "This page does not accept that kind of request."
	case status == http.StatusGone:
		e.Title, e.Description = "No longer available", "This page has been removed."
	case status == http.StatusRequestEntityTooLarge:
		e.Title, e.Description = "Request too large", "The submitted data is larger than this page accepts."
	case status == http.StatusUnprocessableEntity:
		e.Title, e.Description = "Invalid submission", "The submitted data could not be processed. Go back and check it."
	case status == http.StatusTooManyRequests:
		e.Title, e.Description = "Too many requests", "Please wait a moment and try again."
	case status == http.StatusServiceUnavailable || status == http.StatusBadGateway || status == http.StatusGatewayTimeout:
		e.Title, e.Description = "Service unavailable", "The service is temporarily unavailable. Please try again shortly."
	case status >= 500:
		e.Title, e.Description = "Server error", "Something went wrong on our side. The error has been recorded."
	default:
		e.Title, e.Description = http.StatusText(status), "The request could not be completed."
		if e.Title == "" {
			e.Title = "Error"
		}
	}
	return e
}

// Default is the built-in page: the minimal ui/layout document with the
// status, title, description, request ID and a link to the home page.
func Default(_ *http.Request, e Error) ui.Content {
	body := templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		var b strings.Builder
		b.WriteString(`<p>` + html.EscapeString(e.Code()) + `</p><h1>` + html.EscapeString(e.Title) + `</h1><p>` + html.EscapeString(e.Description) + `</p>`)
		if e.RequestID != "" {
			b.WriteString(`<p>Request ID: <code>` + html.EscapeString(e.RequestID) + `</code></p>`)
		}
		b.WriteString(`<p><a href="/">Go to the home page</a></p>`)
		_, err := io.WriteString(w, b.String())
		return err
	})
	return layout.Page.Call(layout.Props{Title: e.Title}, layout.Slots{Children: ui.Fragment(body)})
}

// Middleware renders error pages and recovers panics as described in the
// package documentation. Install it near the outside of the global
// middleware, after observability.Middleware so pages and logs carry the
// request ID:
//
//	cicadel.New(s, apps, observability.Middleware(logs, nil),
//		errorpages.Middleware(errorpages.Options{Page: ErrorPage, Logger: logs}))
var interceptorPool = sync.Pool{
	New: func() any {
		return &interceptor{}
	},
}

func Middleware(o Options) func(http.Handler) http.Handler {
	if o.Page == nil {
		o.Page = Default
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			iw := interceptorPool.Get().(*interceptor)
			iw.ResponseWriter = w
			iw.r = r
			iw.wrote = false
			iw.committed = false
			iw.swallowed = false
			iw.code = 0
			iw.body.Reset()
			defer func() {
				v := recover()
				swallowed := iw.swallowed
				committed := iw.committed
				code := iw.code
				var bodyStr string
				if swallowed && code == http.StatusForbidden {
					bodyStr = iw.body.String()
				}
				iw.ResponseWriter = nil
				iw.r = nil
				iw.body.Reset()
				interceptorPool.Put(iw)

				if v != nil {
					if v == http.ErrAbortHandler {
						panic(v)
					}
					stack := debug.Stack()
					message := fmt.Sprint(v)
					if o.Debug {
						// Redact request-local values before they reach the child log stream.
						message = requestScrubber(r).Scrub(message)
					}
					observability.Logger(r.Context(), o.Logger).ErrorContext(r.Context(), "request panic", "method", r.Method, "panic", message, "stack", string(stack))
					if o.Report != nil {
						o.Report(r, v, stack)
					}
					if committed {
						// Part of a response is out; abort the connection so
						// the client cannot mistake it for a complete one.
						panic(http.ErrAbortHandler)
					}
					clearHeaders(w.Header())
					o.write(w, r, New(http.StatusInternalServerError, ""), message, stack)
					return
				}
				if swallowed {
					reason := Reason("")
					if code == http.StatusForbidden && strings.TrimSpace(bodyStr) == security.CSRFFailureMessage {
						reason = ReasonCSRF
					}
					o.write(w, r, New(code, reason), http.StatusText(code), nil)
				}
			}()
			next.ServeHTTP(iw, r)
		})
	}
}

// write sends the page for e, or the htmx error signal for partial requests.
func (o Options) write(w http.ResponseWriter, r *http.Request, e Error, message string, stack []byte) {
	e.RequestID = observability.RequestID(r.Context())
	header := w.Header()
	header.Del("Content-Length")
	header.Del("Content-Disposition")
	header.Del("Content-Encoding")
	if htmx.IsPartial(r) {
		header.Set("HX-Reswap", "none")
		detail, _ := json.Marshal(map[string]map[string]any{Event: {"status": e.Status, "title": e.Title}})
		header.Set("HX-Trigger", string(detail))
		header.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(e.Status)
		_, _ = io.WriteString(w, e.Title+"\n")
		return
	}
	var page ui.Content
	if o.Debug && e.Status >= 500 {
		header.Set("Cache-Control", "no-store")
		page = debugPage(r, e, message, stack)
	} else {
		page = o.Page(r, e)
	}
	if err := (ui.Renderer{}).HTML(r.Context(), w, e.Status, page); err != nil {
		observability.Logger(r.Context(), o.Logger).ErrorContext(r.Context(), "error page render failed", "status", e.Status, "error", err)
		if !ui.Committed(err) {
			header.Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(e.Status)
			_, _ = io.WriteString(w, e.Title+"\n")
		}
	}
}

// clearHeaders drops representation headers a panicking handler may have set
// before the 500 page replaces its response.
func clearHeaders(h http.Header) {
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Disposition", "Content-Encoding", "ETag", "Last-Modified"} {
		h.Del(name)
	}
}

// acceptsHTML reports whether the client explicitly accepts an HTML page, as
// browser navigations and htmx do. Clients that send no Accept header or only
// */*, such as curl and fetch(), and clients asking for other types keep the
// plain-text response.
func acceptsHTML(r *http.Request) bool {
	if htmx.IsRequest(r) {
		return true
	}
	for _, line := range r.Header["Accept"] {
		rest := line
		for {
			part, after, hasComma := strings.Cut(rest, ",")
			item := strings.TrimSpace(part)
			if item != "" {
				media, params, hasParams := strings.Cut(item, ";")
				media = strings.TrimSpace(media)
				if strings.EqualFold(media, "text/html") || strings.EqualFold(media, "application/xhtml+xml") {
					if !hasParams || !acceptParamsZeroQ(params) {
						return true
					}
				}
			}
			if !hasComma {
				break
			}
			rest = after
		}
	}
	return false
}

func acceptParamsZeroQ(params string) bool {
	rest := params
	for {
		p, after, hasSemi := strings.Cut(rest, ";")
		p = strings.TrimSpace(p)
		if eq := strings.IndexByte(p, '='); eq > 0 {
			k := strings.TrimSpace(p[:eq])
			if len(k) == 1 && (k[0] == 'q' || k[0] == 'Q') {
				vStr := strings.TrimSpace(p[eq+1:])
				if v, err := strconv.ParseFloat(vStr, 64); err == nil && v == 0 {
					return true
				}
			}
		}
		if !hasSemi {
			break
		}
		rest = after
	}
	return false
}

// interceptor holds back plain-text error responses so Middleware can
// replace them with a page.
type interceptor struct {
	http.ResponseWriter
	r         *http.Request
	wrote     bool // a final status was chosen
	committed bool // bytes or a status reached the client
	swallowed bool
	code      int
	body      strings.Builder
}

func (i *interceptor) WriteHeader(code int) {
	if i.wrote {
		return
	}
	if code < 200 {
		i.ResponseWriter.WriteHeader(code) // informational, such as 103
		return
	}
	i.wrote = true
	if code >= 400 && acceptsHTML(i.r) {
		media, _, _ := strings.Cut(i.Header().Get("Content-Type"), ";")
		if strings.EqualFold(strings.TrimSpace(media), "text/plain") {
			i.swallowed, i.code = true, code
			return
		}
	}
	i.committed = true
	i.ResponseWriter.WriteHeader(code)
}

func (i *interceptor) Write(b []byte) (int, error) {
	if !i.wrote {
		if i.Header().Get("Content-Type") == "" {
			// net/http would sniff the type now; keep that behavior.
			i.Header().Set("Content-Type", http.DetectContentType(b))
		}
		i.WriteHeader(http.StatusOK)
	}
	if i.swallowed {
		if room := 256 - i.body.Len(); room > 0 {
			i.body.Write(b[:min(room, len(b))])
		}
		return len(b), nil
	}
	i.committed = true
	return i.ResponseWriter.Write(b)
}

// Flush commits the response unless it is being replaced.
func (i *interceptor) Flush() {
	if !i.wrote {
		i.WriteHeader(http.StatusOK)
	}
	if i.swallowed {
		return
	}
	i.committed = true
	_ = http.NewResponseController(i.ResponseWriter).Flush()
}

// Hijack hands the connection to the handler, as for a WebSocket upgrade.
// Code that type-asserts http.Hijacker instead of using
// http.ResponseController still works through the middleware.
func (i *interceptor) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(i.ResponseWriter).Hijack()
	if err == nil {
		i.wrote, i.committed = true, true
	}
	return conn, rw, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (i *interceptor) Unwrap() http.ResponseWriter { return i.ResponseWriter }
