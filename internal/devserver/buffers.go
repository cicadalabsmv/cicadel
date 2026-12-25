package devserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

type ring[T any] struct {
	items []T
	next  int
}

func (r *ring[T]) push(v T, capacity int) {
	if len(r.items) < capacity {
		r.items = append(r.items, v)
		return
	}
	r.items[r.next] = v
	r.next = (r.next + 1) % capacity
}

type stamp struct {
	Seq       uint64    `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
}

type logEntry struct {
	stamp
	Stream  string `json:"stream"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type requestEntry struct {
	stamp
	RequestID  string  `json:"request_id"`
	Method     string  `json:"method"`
	Path       string  `json:"path"`
	Status     int     `json:"status"`
	DurationMS float64 `json:"duration_ms"`
	Bytes      int64   `json:"bytes"`
}

type finding struct {
	stamp
	Kind      string            `json:"kind"`
	Type      string            `json:"type,omitempty"`
	Message   string            `json:"message"`
	RequestID string            `json:"request_id,omitempty"`
	Path      string            `json:"path,omitempty"`
	Status    int               `json:"status,omitempty"`
	Stack     string            `json:"stack,omitempty"`
	Build     *problem          `json:"build,omitempty"`
	Frames    diagnostics.Stack `json:"frames,omitzero"`
}

// All rings share one sequence so callers can merge snapshots and keep their
// cursor across clear, rebuilds and child restarts.
type buffers struct {
	mu                      sync.Mutex
	seq                     uint64
	root                    string
	scrub                   verify.SecretScrubber
	logs                    ring[logEntry]
	requests                ring[requestEntry]
	build, runtime, browser ring[finding]
	panics                  ring[finding]
}

func (b *buffers) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = ring[logEntry]{}
	b.requests = ring[requestEntry]{}
	b.build, b.runtime, b.browser, b.panics = ring[finding]{}, ring[finding]{}, ring[finding]{}, ring[finding]{}
}

func (b *buffers) stamp() stamp {
	b.seq++
	return stamp{b.seq, time.Now().UTC()}
}

func (b *buffers) cleaner() func(string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.scrub.Scrub
}

func (b *buffers) failure(err *problem) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.build.push(finding{stamp: b.stamp(), Kind: "build", Type: string(err.State), Message: err.Message, Build: err}, 64)
}

type responseCount struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (c *responseCount) Unwrap() http.ResponseWriter { return c.ResponseWriter }
func (c *responseCount) WriteHeader(n int) {
	if n >= 200 && c.status == 0 {
		c.status = n
	}
	c.ResponseWriter.WriteHeader(n)
}
func (c *responseCount) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = 200
	}
	n, err := c.ResponseWriter.Write(p)
	c.bytes += int64(n)
	return n, err
}

func (b *buffers) proxyRequest(h http.Handler, w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	c := &responseCount{ResponseWriter: w}
	h.ServeHTTP(c, r)
	duration := time.Since(start)
	if c.status == 0 {
		c.status = 200
	}
	clean := b.cleaner()
	id := clean(w.Header().Get("X-Request-ID"))
	path := clean(r.URL.Path) // no URL credentials, query string, headers or bodies
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests.push(requestEntry{b.stamp(), id, clean(r.Method), path, c.status, float64(duration) / float64(time.Millisecond), c.bytes}, 512)
	if c.status >= 500 {
		f := finding{stamp: b.stamp(), Kind: "runtime", Message: http.StatusText(c.status), Status: c.status, Path: path, RequestID: id}
		if id != "" {
			for i := range b.panics.items {
				pending := &b.panics.items[i]
				if pending.RequestID == id {
					f.Type, f.Message, f.Frames = pending.Type, pending.Message, pending.Frames
					*pending = finding{}
					break
				}
			}
		}
		b.runtime.push(f, 128)
	}
}

// Child pipes and HTTP responses can arrive in either order.
func (b *buffers) correlate(panicLog finding) {
	for i := range b.runtime.items {
		f := &b.runtime.items[i]
		if f.RequestID == panicLog.RequestID {
			f.Type, f.Message, f.Frames = panicLog.Type, panicLog.Message, panicLog.Frames
			return
		}
	}
	b.panics.push(panicLog, 128)
}

type slogRecord struct {
	Level, ID, Panic, Stack string
}

var slogField = regexp.MustCompile(`(?:^|\s)(level|request_id|panic|stack)=("(?:[^"\\]|\\.)*"|\S+)`)

// Decode JSON before scrubbing so escaped quotes and ampersands in a
// credential cannot bypass literal matching.
func parseRecord(line string, clean func(string) string) (slogRecord, string) {
	var record slogRecord
	if strings.HasPrefix(line, "{") {
		var fields map[string]any
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		if decoder.Decode(&fields) == nil {
			record.Level, _ = fields["level"].(string)
			record.ID, _ = fields["request_id"].(string)
			record.Panic, _ = fields["panic"].(string)
			record.Stack, _ = fields["stack"].(string)
			if data, err := json.Marshal(diagnostics.ScrubJSON(fields, clean)); err == nil {
				return record, string(data)
			}
		}
	}
	for _, match := range slogField.FindAllStringSubmatch(line, -1) {
		value := match[2]
		if decoded, err := strconv.Unquote(value); err == nil {
			value = decoded
		}
		switch match[1] {
		case "level":
			record.Level = value
		case "request_id":
			record.ID = value
		case "panic":
			record.Panic = value
		case "stack":
			record.Stack = value
		}
	}
	return record, clean(line)
}

func (b *buffers) log(stream, line string, clean func(string) string) string {
	rec, line := parseRecord(line, clean)
	level := strings.ToLower(rec.Level)
	switch level {
	case "info", "warn", "error", "debug":
	default:
		level = "info"
		if strings.Contains(line, "failed:") || (stream == "build" && strings.Contains(line, ".go:")) {
			level = "error"
		}
	}
	var panicLog finding
	if stream == "app" && rec.Stack != "" && rec.ID != "" {
		panicLog = finding{Kind: "runtime", Type: "panic", RequestID: clean(rec.ID), Message: clean(rec.Panic)}
		if panicLog.Message == "" {
			panicLog.Message = "request panic"
		}
		panicLog.Frames = diagnostics.ParseStack(b.root, rec.Stack, clean, func(f *diagnostics.Frame) {
			if !strings.HasSuffix(f.File, "_templ.go") {
				return
			}
			path := filepath.Join(b.root, f.File)
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || resolved != path {
				return
			}
			ds := uic.GoDiagnosticsIn(b.root, fmt.Sprintf("%s:%d:1: panic", f.File, f.Line))
			if len(ds) > 0 {
				f.File, f.Line = ds[0].File, ds[0].Line
			}
		})
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if panicLog.RequestID != "" {
		b.correlate(panicLog)
	}
	b.logs.push(logEntry{b.stamp(), stream, level, line}, 512)
	return line
}

// Pipe writes can split a secret or escaped stack anywhere. Discard oversized
// lines whole instead of publishing a potentially unredacted fragment.
type logWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	b        *buffers
	stream   string
	line     []byte
	overflow bool
	clean    func(string) string
}

func (l *logWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		part, rest, end := bytes.Cut(p, []byte{'\n'})
		if len(l.line)+len(part) > 64<<10 {
			l.overflow = true
		}
		if !l.overflow {
			l.line = append(l.line, part...)
		}
		if end {
			l.flushLine()
		}
		p = rest
	}
	return n, nil
}

func (l *logWriter) flushLine() {
	text := string(l.line)
	if l.overflow {
		text = "[oversized log line omitted]"
	}
	clean := l.clean
	if clean == nil {
		clean = l.b.cleaner()
	}
	fmt.Fprintln(l.dst, l.b.log(l.stream, text, clean))
	l.line = nil
	l.overflow = false
}

func (l *logWriter) finish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.line) > 0 || l.overflow {
		l.flushLine()
	}
}
