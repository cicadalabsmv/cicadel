// Package timeouts overrides the server's read and write deadlines for one
// route, so a long-running handler (an LLM chat stream, a document export)
// can outlive settings.WriteTimeout while every other route keeps it.
//
// The server applies settings.ReadTimeout and settings.WriteTimeout to each
// request before the handler runs. Write and Read replace those deadlines for
// the current request only, through http.ResponseController; the server
// installs its defaults again for the next request on the connection.
//
// The deadline is set on the underlying connection, which ResponseController
// reaches through response-writer wrappers that implement
// Unwrap() http.ResponseWriter. Every Cicadel wrapper does. A writer without
// a connection, such as httptest.ResponseRecorder, has no deadline to change;
// the middleware then serves the request unchanged.
package timeouts

import (
	"net/http"
	"time"
)

// Write returns middleware that sets the response write deadline to d from
// the start of the handler. Zero removes the deadline. It panics when d is
// negative.
func Write(d time.Duration) func(http.Handler) http.Handler {
	return middleware(d, SetWrite)
}

// Read returns middleware that sets the request read deadline to d from the
// start of the handler, for routes that read a slow request body. Zero removes
// the deadline. It panics when d is negative.
func Read(d time.Duration) func(http.Handler) http.Handler {
	return middleware(d, SetRead)
}

// SetWrite sets the write deadline of the current response to d from now, or
// removes it when d is zero. It returns http.ErrNotSupported when w does not
// reach a connection. It panics when d is negative.
func SetWrite(w http.ResponseWriter, d time.Duration) error {
	return http.NewResponseController(w).SetWriteDeadline(deadline(d))
}

// SetRead sets the read deadline of the current request to d from now, or
// removes it when d is zero. It returns http.ErrNotSupported when w does not
// reach a connection. It panics when d is negative.
func SetRead(w http.ResponseWriter, d time.Duration) error {
	return http.NewResponseController(w).SetReadDeadline(deadline(d))
}

func deadline(d time.Duration) time.Time {
	if d < 0 {
		panic("timeouts: duration must not be negative")
	}
	if d == 0 {
		return time.Time{}
	}
	return time.Now().Add(d)
}

func middleware(d time.Duration, set func(http.ResponseWriter, time.Duration) error) func(http.Handler) http.Handler {
	deadline(d) // reject a negative duration when the route is built
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A writer without a connection has no server deadline to override.
			_ = set(w, d)
			next.ServeHTTP(w, r)
		})
	}
}
