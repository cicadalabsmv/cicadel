// Package bodylimit bounds request bodies per request, so one upload route can
// accept a large body while every other route keeps the small default.
//
// The application installs the default from settings.MaxBodyBytes on every
// request with Apply. A route (or an app, through App.Middleware) raises or
// lowers its own limit with Limit, and forms/upload raises it to the upload's
// Config.MaxBytes automatically. A limit can change only before the body is
// first read; afterwards Set returns ErrBodyRead.
//
// Bodies over the limit fail like http.MaxBytesReader: reads return
// *http.MaxBytesError and the server closes the connection after the response.
package bodylimit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

// ErrBodyRead is returned by Set once the body limit is fixed and by Peek
// or Read when another Read is in progress on an applied body.
var ErrBodyRead = errors.New("bodylimit: request body already read")

type limiterKey struct{}

// limiter defers creating the http.MaxBytesReader until the first read, so
// the limit stays adjustable until then while keeping the standard library's
// connection handling for oversized bodies.
type limiter struct {
	mu            sync.Mutex
	w             http.ResponseWriter
	body          io.ReadCloser
	limit         int64
	contentLength int64
	limited       io.Reader
	ready         atomic.Pointer[io.Reader] // points to limited after initialization
	// peeked holds bytes Peek read from body; they are replayed first and
	// count against the limit like any other bytes.
	peeked []byte
	eof    bool
	busy   atomic.Bool // exclusive access to the stateful reader
}

func (l *limiter) Read(p []byte) (int, error) {
	reader := l.ready.Load()
	if reader == nil || !l.busy.CompareAndSwap(false, true) {
		reader = l.startRead()
		if reader == nil {
			return 0, ErrBodyRead
		}
	}
	defer l.busy.Store(false)
	return (*reader).Read(p)
}

func (l *limiter) startRead() *io.Reader {
	l.mu.Lock()
	defer l.mu.Unlock()
	// An overlapping peek finishes before releasing mu. If the reader
	// is still busy, a second Read is attempting to consume the stream.
	if !l.busy.CompareAndSwap(false, true) {
		return nil
	}
	if reader := l.ready.Load(); reader != nil {
		return reader
	}
	body := l.body
	if len(l.peeked) > 0 {
		body = readCloser{io.MultiReader(bytes.NewReader(l.peeked), body), body}
		l.peeked = nil
	}
	l.limited = http.MaxBytesReader(l.w, body, l.limit)
	l.ready.Store(&l.limited)
	return &l.limited
}

func (l *limiter) peek(n int) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if reader := l.ready.Load(); reader != nil {
		// After the first read, replay above MaxBytesReader so the prefix
		// counts only once. Keep r.Body stable for concurrent Read and Close.
		if !l.busy.CompareAndSwap(false, true) {
			return nil, ErrBodyRead
		}
		defer l.busy.Store(false)
		buf, _, err := readPrefix(*reader, nil, n, l.contentLength)
		if len(buf) > 0 {
			*reader = io.MultiReader(bytes.NewReader(buf), *reader)
		}
		return buf, err
	}
	if int64(n) > l.limit {
		n = int(l.limit)
	}
	if len(l.peeked) < n && !l.eof {
		var err error
		l.peeked, l.eof, err = readPrefix(l.body, l.peeked, n, l.contentLength)
		if err != nil {
			return nil, err
		}
	}
	return l.peeked[:min(n, len(l.peeked))], nil
}

// readPrefix extends the buffered prefix without modifying previously returned
// views. ContentLength is only an allocation hint, never a read limit.
func readPrefix(body io.Reader, prefix []byte, n int, contentLength int64) ([]byte, bool, error) {
	target := n
	if contentLength >= int64(len(prefix)) && contentLength < int64(n) {
		target = int(contentLength) + 1
	}
	for {
		buf := make([]byte, target)
		copy(buf, prefix)
		got, err := io.ReadFull(body, buf[len(prefix):])
		prefix = buf[:len(prefix)+got]
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return prefix, true, nil
		}
		if err != nil || target == n {
			return prefix, false, err
		}
		target = n // Body exceeded the ContentLength hint.
	}
}

type readCloser struct {
	io.Reader
	io.Closer
}

// Close must unblock a pending Read, including one inside peek holding mu.
// MaxBytesReader and our replay wrappers all delegate Close to the raw body.
func (l *limiter) Close() error { return l.body.Close() }

func (l *limiter) set(n int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ready.Load() != nil {
		return ErrBodyRead
	}
	l.limit = n
	return nil
}

// Apply returns r with its body bounded to n bytes and the limit adjustable by
// later calls to Set. The application calls it with settings.MaxBodyBytes
// before routing; call it yourself only when serving handlers outside a
// cicadel.Application. It panics when n is not positive.
func Apply(w http.ResponseWriter, r *http.Request, n int64) *http.Request {
	if n <= 0 {
		panic("bodylimit: limit must be positive")
	}
	if r.Body == nil || r.Body == http.NoBody {
		return r
	}
	l := &limiter{w: w, body: r.Body, limit: n, contentLength: r.ContentLength}
	r = r.WithContext(context.WithValue(r.Context(), limiterKey{}, l))
	r.Body = l
	return r
}

// Set changes the body limit of r to n bytes. It works through any body
// wrappers installed after Apply. When r has no adjustable limit (it was not
// served by a cicadel.Application), Set wraps r.Body with
// http.MaxBytesReader, which can only lower an existing limit. Set returns
// ErrBodyRead after the body has been read and an error when n is not
// positive.
func Set(w http.ResponseWriter, r *http.Request, n int64) error {
	if n <= 0 {
		return fmt.Errorf("bodylimit: limit must be positive, got %d", n)
	}
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	if l, ok := r.Context().Value(limiterKey{}).(*limiter); ok {
		return l.set(n)
	}
	r.Body = http.MaxBytesReader(w, r.Body, n)
	return nil
}

// Peek returns up to the first n bytes of the request body without consuming
// them: later reads of r.Body return the same bytes again. Middleware that must
// inspect the start of a body before routing, such as CSRF reading a multipart
// token field, uses it so upload routes can still raise their limit and parse
// the whole body. Peek never reads more than the current limit, and peeked
// bytes count against the limit when the body is read. A short result means
// the body ended (or the limit was reached) before n bytes.
// The caller may modify the result without affecting replay. A peek on an
// applied body that overlaps an active Read returns ErrBodyRead.
func Peek(r *http.Request, n int) ([]byte, error) {
	head, err := peek(r, n)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(head), nil
}

// PeekReader is like Peek but returns an independent reader over the buffered
// prefix, avoiding a copy. Reading or seeking it does not advance r.Body.
func PeekReader(r *http.Request, n int) (*bytes.Reader, error) {
	head, err := peek(r, n)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(head), nil
}

func peek(r *http.Request, n int) ([]byte, error) {
	if n <= 0 || r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	if l, ok := r.Context().Value(limiterKey{}).(*limiter); ok && r.Body == io.ReadCloser(l) {
		return l.peek(n)
	}
	// No adjustable limit or a wrapped body: put the prefix back in
	// front of the remaining body.
	buf, _, err := readPrefix(r.Body, nil, n, r.ContentLength)
	if len(buf) > 0 {
		r.Body = readCloser{io.MultiReader(bytes.NewReader(buf), r.Body), r.Body}
	}
	return buf, err
}

// Limit returns middleware that sets the body limit of every request it
// handles to n bytes. Use it on a route or in App.Middleware:
//
//	urls.Route{Method: "POST", Path: "/import", Name: "import",
//		Handler: bodylimit.Limit(50<<20)(importHandler)}
//
// When the body was already read by outer middleware the request fails with
// 500, because the route's limit could not be applied. It panics when n is
// not positive.
func Limit(n int64) func(http.Handler) http.Handler {
	if n <= 0 {
		panic("bodylimit: limit must be positive")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := Set(w, r, n); err != nil {
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
