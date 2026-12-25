// Package observability provides structured logging, request correlation and exporter hooks.
//
// [OpenRotatingFile] writes each log record directly to the OS.
// [OpenBufferedRotatingFile] batches records for higher throughput at the
// cost of delayed visibility and possible loss of pending records on crash.
package observability

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"time"
)

type requestIDKey struct{}

func RequestID(ctx context.Context) string { id, _ := ctx.Value(requestIDKey{}).(string); return id }

type Event struct {
	RequestID, Method string
	Status            int
	Bytes             int64
	Duration          time.Duration
	Panicked          bool
}

// Middleware records response status, bytes and timing without logging paths,
// headers, query strings, bodies or panic values. Panic stacks contain Go call
// sites only. Hooks are synchronous and must be fast and concurrency-safe.
//
// Its response wrapper implements Unwrap() http.ResponseWriter, Flush and
// Hijack so http.ResponseController (including timeouts.Write and streaming
// responses) works transparently inside it.
func Middleware(logger *slog.Logger, observe func(context.Context, Event)) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var random [16]byte
			if _, err := rand.Read(random[:]); err != nil {
				http.Error(w, "Internal Server Error", 500)
				return
			}
			var hexID [32]byte
			hex.Encode(hexID[:], random[:])
			id := string(hexID[:])
			ctx := context.WithValue(r.Context(), requestIDKey{}, id)
			w.Header().Set("X-Request-ID", id)

			start := time.Now()
			tracker := &responseTracker{w: w, status: http.StatusOK}
			panicked := false
			func() {
				defer func() {
					if value := recover(); value != nil {
						if value == http.ErrAbortHandler {
							panic(value)
						}
						panicked = true
						Logger(ctx, logger).ErrorContext(ctx, "request panic", "method", r.Method, "stack", string(debug.Stack()))
						if !tracker.committed {
							http.Error(tracker, "Internal Server Error", http.StatusInternalServerError)
						}
					}
				}()
				next.ServeHTTP(tracker, r.WithContext(ctx))
			}()

			duration := time.Since(start)
			event := Event{
				RequestID: id,
				Method:    r.Method,
				Status:    tracker.status,
				Bytes:     tracker.written,
				Duration:  duration,
				Panicked:  panicked,
			}
			level := slog.LevelInfo
			if tracker.status >= 500 || panicked {
				level = slog.LevelError
			} else if tracker.status >= 400 {
				level = slog.LevelWarn
			}
			logger.LogAttrs(ctx, level, "request",
				slog.String("request_id", id),
				slog.String("method", r.Method),
				slog.Int("status", tracker.status),
				slog.Int64("bytes", tracker.written),
				slog.Duration("duration", duration),
			)
			if observe != nil {
				observe(ctx, event)
			}
		})
	}
}

type responseTracker struct {
	w         http.ResponseWriter
	status    int
	written   int64
	committed bool
}

func (t *responseTracker) Header() http.Header { return t.w.Header() }

func (t *responseTracker) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		t.w.WriteHeader(code)
		return
	}
	if t.committed {
		return
	}
	t.status = code
	t.committed = true
	t.w.WriteHeader(code)
}

func (t *responseTracker) Write(data []byte) (int, error) {
	if !t.committed {
		t.WriteHeader(http.StatusOK)
	}
	n, err := t.w.Write(data)
	t.written += int64(n)
	return n, err
}

func (t *responseTracker) Flush() {
	if !t.committed {
		t.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(t.w).Flush()
}

func (t *responseTracker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(t.w).Hijack()
	if err == nil {
		t.committed = true
	}
	return conn, rw, err
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (t *responseTracker) Unwrap() http.ResponseWriter { return t.w }
