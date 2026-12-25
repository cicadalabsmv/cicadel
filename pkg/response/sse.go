package response

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// SSEEvent describes a single Server-Sent Event frame.
// ID and Event must not contain carriage returns, line feeds, or NUL bytes.
// Data may span multiple lines; each line is emitted as its own "data:" field.
type SSEEvent struct {
	ID    string
	Event string
	Data  string
	Retry time.Duration
}

// SSEWriter writes framed Server-Sent Events and flushes each event immediately.
type SSEWriter struct {
	ctx     context.Context
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	err     error
	buf     bytes.Buffer
}

// LastEventID returns the client's Last-Event-ID header value, or "" when
// absent or containing line breaks or NUL bytes.
func LastEventID(r *http.Request) string {
	if r == nil {
		return ""
	}
	id := r.Header.Get("Last-Event-ID")
	if strings.ContainsAny(id, "\r\n\x00") {
		return ""
	}
	return id
}

// SSE serves a Server-Sent Events stream (text/event-stream; charset=utf-8).
//
// Headers are sent on the first event, comment, or explicit Flush (or with an
// empty 200 stream when fn returns nil). If fn returns an error before the
// response has started, SSE writes 500 Internal Server Error and returns the
// error. Once bytes have been flushed, SSE returns fn's error without modifying
// the status code.
//
// SSE sets Cache-Control: no-cache, X-Content-Type-Options: nosniff, and
// X-Accel-Buffering: no. Long-lived streams should pair SSE with
// timeouts.Write(0) or extend the write deadline via timeouts.SetWrite, and
// select on r.Context().Done() to exit promptly on client disconnect.
func SSE(w http.ResponseWriter, r *http.Request, fn func(*SSEWriter) error) error {
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	sw := &SSEWriter{
		ctx: ctx,
		w:   w,
		rc:  http.NewResponseController(w),
	}
	err := fn(sw)
	if err == nil {
		err = sw.err
	}
	if err != nil {
		if !sw.started {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
		return err
	}
	if !sw.started {
		sw.start()
	}
	return nil
}

func (s *SSEWriter) start() {
	if s.started {
		return
	}
	s.started = true
	h := s.w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
}

// Send validates, writes, and flushes a single SSE event frame.
func (s *SSEWriter) Send(ev SSEEvent) error {
	if s.err != nil {
		return s.err
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return err
	}
	if strings.ContainsAny(ev.ID, "\r\n\x00") {
		return fmt.Errorf("response: SSE event ID must not contain line breaks or NUL")
	}
	if strings.ContainsAny(ev.Event, "\r\n\x00") {
		return fmt.Errorf("response: SSE event type must not contain line breaks or NUL")
	}
	if ev.Retry < 0 {
		return fmt.Errorf("response: SSE retry duration must not be negative")
	}

	s.buf.Reset()
	if ev.ID != "" {
		s.buf.WriteString("id: ")
		s.buf.WriteString(ev.ID)
		s.buf.WriteByte('\n')
	}
	if ev.Event != "" {
		s.buf.WriteString("event: ")
		s.buf.WriteString(ev.Event)
		s.buf.WriteByte('\n')
	}
	if ev.Retry > 0 {
		s.buf.WriteString("retry: ")
		var numBuf [24]byte
		s.buf.Write(strconv.AppendInt(numBuf[:0], ev.Retry.Milliseconds(), 10))
		s.buf.WriteByte('\n')
	}
	if ev.Data != "" || (ev.ID == "" && ev.Event == "" && ev.Retry == 0) {
		writeSSEPrefixedLines(&s.buf, "data: ", ev.Data)
	}
	s.buf.WriteByte('\n')

	s.start()
	if _, err := s.w.Write(s.buf.Bytes()); err != nil {
		s.err = err
		return err
	}
	return s.flush()
}

// Comment writes an SSE comment frame (": <text>\n\n"), typically used as a
// periodic keepalive heartbeat so proxies do not close idle connections.
func (s *SSEWriter) Comment(text string) error {
	if s.err != nil {
		return s.err
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return err
	}
	s.buf.Reset()
	writeSSEPrefixedLines(&s.buf, ": ", text)
	s.buf.WriteByte('\n')

	s.start()
	if _, err := s.w.Write(s.buf.Bytes()); err != nil {
		s.err = err
		return err
	}
	return s.flush()
}

// Flush commits the SSE response headers (if not yet sent) and flushes the
// underlying response writer.
func (s *SSEWriter) Flush() error {
	if s.err != nil {
		return s.err
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return err
	}
	s.start()
	return s.flush()
}

func (s *SSEWriter) flush() error {
	if err := s.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.err = err
		return err
	}
	return nil
}

// writeSSEPrefixedLines writes each line of s prefixed with prefix and ending
// with '\n', treating "\r\n", "\r", and "\n" as line terminators without
// intermediate string allocations.
func writeSSEPrefixedLines(buf *bytes.Buffer, prefix, s string) {
	if s == "" {
		buf.WriteString(prefix)
		buf.WriteByte('\n')
		return
	}
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\n' && c != '\r' {
			continue
		}
		buf.WriteString(prefix)
		buf.WriteString(s[start:i])
		buf.WriteByte('\n')
		if c == '\r' && i+1 < len(s) && s[i+1] == '\n' {
			i++
		}
		start = i + 1
	}
	buf.WriteString(prefix)
	buf.WriteString(s[start:])
	buf.WriteByte('\n')
}
