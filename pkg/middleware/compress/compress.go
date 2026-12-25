// Package compress provides HTTP response compression middleware with
// RFC 9110 content-coding negotiation, Vary management, ETag weakening, and
// BREACH-aware defaults.
package compress

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

const (
	defaultMinBytes  = 1024
	maxPooledGzipBuf = 64 << 10
)

var gzipResponseWriterPool = sync.Pool{
	New: func() any {
		return &gzipResponseWriter{}
	},
}

var defaultContentTypes = []string{
	"text/*",
	"application/json",
	"application/xml",
	"application/javascript",
	"text/javascript",
	"image/svg+xml",
	"application/xhtml+xml",
	"application/rss+xml",
	"application/atom+xml",
}

// Config configures Gzip middleware.
type Config struct {
	// Level sets the gzip compression level. Zero defaults to
	// gzip.BestSpeed (1) as of v0.7. To retain the previous default, set
	// gzip.DefaultCompression (-1). Valid non-zero values are gzip.HuffmanOnly
	// (-2), gzip.DefaultCompression (-1), and 1 (gzip.BestSpeed) through
	// 9 (gzip.BestCompression).
	Level int
	// MinBytes is the minimum buffered body size in bytes before compression
	// is enabled. Zero defaults to 1024. Negative values are rejected.
	MinBytes int
	// ContentTypes lists media types eligible for compression (exact "type/sub"
	// or wildcard "type/*"). Empty uses the built-in text/JSON/XML/JS/SVG list.
	ContentTypes []string
	// CompressWithCookies enables compression even when the request sends
	// Cookie or the response sets Set-Cookie. Defaults to false as a BREACH
	// mitigation.
	CompressWithCookies bool
	// CompressAuthenticated enables compression even when the request carries
	// an Authorization header. Defaults to false as a BREACH mitigation.
	CompressAuthenticated bool
}

type typeMatcher struct {
	exact    map[string]struct{}
	prefixes []string // e.g. "text/" for "text/*"
}

func newTypeMatcher(types []string) (*typeMatcher, error) {
	if len(types) == 0 {
		types = defaultContentTypes
	}
	m := &typeMatcher{exact: make(map[string]struct{}, len(types))}
	for _, raw := range types {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" || strings.ContainsAny(t, " \t\r\n;") {
			return nil, fmt.Errorf("compress: invalid content type %q", raw)
		}
		slash := strings.IndexByte(t, '/')
		if slash <= 0 || slash == len(t)-1 || strings.IndexByte(t[slash+1:], '/') >= 0 {
			return nil, fmt.Errorf("compress: invalid content type %q", raw)
		}
		major, sub := t[:slash], t[slash+1:]
		if !isMediaToken(major) || (sub != "*" && !isMediaToken(sub)) {
			return nil, fmt.Errorf("compress: invalid content type %q", raw)
		}
		if sub == "*" {
			m.prefixes = append(m.prefixes, major+"/")
		} else {
			m.exact[t] = struct{}{}
		}
	}
	return m, nil
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

func (m *typeMatcher) match(contentType string) bool {
	if contentType == "" {
		return false
	}
	media, _, _ := strings.Cut(contentType, ";")
	media = strings.Trim(media, " \t")
	if media == "" {
		return false
	}
	slash := strings.IndexByte(media, '/')
	if slash <= 0 || slash == len(media)-1 || strings.IndexByte(media[slash+1:], '/') >= 0 {
		return false
	}
	media = asciiLower(media)
	if _, ok := m.exact[media]; ok {
		return true
	}
	for _, prefix := range m.prefixes {
		if strings.HasPrefix(media, prefix) {
			return true
		}
	}
	return false
}

func isMediaToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || '0' <= c && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '&', '-', '^', '_', '.', '+':
			continue
		default:
			return false
		}
	}
	return true
}

// Keep the destination indirect so Close can finish into the response buffer.
// An idle writer must never retain a ResponseWriter or a request buffer.
type pooledGzipWriter struct {
	*gzip.Writer
	dst struct{ io.Writer }
}

type writerPool struct {
	level int
	idle  chan *pooledGzipWriter
}

func newWriterPool(level int) *writerPool {
	// Allow some overlap with I/O, but cap retention on large hosts too.
	return &writerPool{level: level, idle: make(chan *pooledGzipWriter, min(2*runtime.GOMAXPROCS(0), 32))}
}

func (p *writerPool) get(dst io.Writer) *pooledGzipWriter {
	var w *pooledGzipWriter
	select {
	case w = <-p.idle:
	default:
		w = new(pooledGzipWriter)
		var err error
		w.Writer, err = gzip.NewWriterLevel(&w.dst, p.level)
		if err != nil {
			panic(err) // Gzip validates the level before constructing the pool.
		}
	}
	w.dst.Writer = dst
	return w
}

func (p *writerPool) put(w *pooledGzipWriter) {
	w.dst.Writer = nil
	// Also drop any error (and its references) from the previous stream.
	w.Reset(&w.dst)
	select {
	case p.idle <- w:
	default:
		// Excess writers from a burst are left for GC.
	}
}

// Gzip returns middleware that compresses eligible responses using gzip.
// Configuration errors fail closed and are returned immediately.
func Gzip(cfg Config) (func(http.Handler) http.Handler, error) {
	level := cfg.Level
	if level == 0 {
		level = gzip.BestSpeed
	}
	if level < gzip.HuffmanOnly || level > gzip.BestCompression {
		return nil, fmt.Errorf("compress: invalid gzip level %d", cfg.Level)
	}
	if cfg.MinBytes < 0 {
		return nil, fmt.Errorf("compress: MinBytes must be non-negative, got %d", cfg.MinBytes)
	}
	minBytes := cfg.MinBytes
	if minBytes == 0 {
		minBytes = defaultMinBytes
	}
	matcher, err := newTypeMatcher(cfg.ContentTypes)
	if err != nil {
		return nil, err
	}

	pool := newWriterPool(level)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			response.AddVary(w, "Accept-Encoding")

			if r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			if !cfg.CompressAuthenticated && r.Header.Get("Authorization") != "" {
				next.ServeHTTP(w, r)
				return
			}
			if !cfg.CompressWithCookies && r.Header.Get("Cookie") != "" {
				next.ServeHTTP(w, r)
				return
			}
			if !acceptsGzip(r.Header.Values("Accept-Encoding")) {
				next.ServeHTTP(w, r)
				return
			}

			gw := gzipResponseWriterPool.Get().(*gzipResponseWriter)
			gw.w = w
			gw.pool = pool
			gw.minBytes = minBytes
			gw.matcher = matcher
			gw.compressWithCookies = cfg.CompressWithCookies
			defer gw.release()
			next.ServeHTTP(gw, r)
			gw.finish()
		})
	}, nil
}

// acceptsGzip reports whether the client's Accept-Encoding header values allow
// gzip with q > 0 per RFC 9110 §12.5.3. An explicit gzip;q=0 rejects gzip even
// when "*" is also present.
func acceptsGzip(values []string) bool {
	gzipSeen := false
	gzipAllowed := false
	gzipRejected := false
	starSeen := false
	starAllowed := false
	starRejected := false

	for _, line := range values {
		rest := line
		for {
			part, after, hasComma := strings.Cut(rest, ",")
			item := strings.Trim(part, " \t")
			if item != "" {
				coding := item
				q := 1.0
				valid := true
				if semi := strings.IndexByte(item, ';'); semi >= 0 {
					coding = strings.Trim(item[:semi], " \t")
					parsed, ok := parseQParam(item[semi+1:])
					if !ok {
						valid = false
					} else {
						q = parsed
					}
				}
				if valid {
					switch {
					case strings.EqualFold(coding, "gzip"), strings.EqualFold(coding, "x-gzip"):
						gzipSeen = true
						if q == 0 {
							gzipRejected = true
						} else {
							gzipAllowed = true
						}
					case coding == "*":
						starSeen = true
						if q == 0 {
							starRejected = true
						} else {
							starAllowed = true
						}
					}
				}
			}
			if !hasComma {
				break
			}
			rest = after
		}
	}

	if gzipSeen {
		return gzipAllowed && !gzipRejected
	}
	if starSeen {
		return starAllowed && !starRejected
	}
	return false
}

// parseQParam parses an Accept-Encoding parameter list looking for q=qvalue
// per RFC 9110 §12.4.2:
// qvalue = ( "0" [ "." 0*3DIGIT ] ) / ( "1" [ "." 0*3("0") ] )
func parseQParam(params string) (float64, bool) {
	found := false
	var q float64 = 1.0
	rest := params
	for {
		param, after, hasSemi := strings.Cut(rest, ";")
		p := strings.Trim(param, " \t")
		if p != "" {
			eq := strings.IndexByte(p, '=')
			if eq <= 0 {
				return 0, false
			}
			k := strings.Trim(p[:eq], " \t")
			v := strings.Trim(p[eq+1:], " \t")
			if len(k) == 1 && (k[0] == 'q' || k[0] == 'Q') {
				if found {
					return 0, false
				}
				parsed, ok := parseQValue(v)
				if !ok {
					return 0, false
				}
				q = parsed
				found = true
			}
		}
		if !hasSemi {
			break
		}
		rest = after
	}
	return q, true
}

func parseQValue(s string) (float64, bool) {
	if s == "" || len(s) > 5 {
		return 0, false
	}
	switch s[0] {
	case '0':
		if len(s) == 1 {
			return 0, true
		}
		if s[1] != '.' || len(s) > 5 {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
		v, err := strconv.ParseFloat(s, 64)
		return v, err == nil
	case '1':
		if len(s) == 1 {
			return 1, true
		}
		if s[1] != '.' || len(s) > 5 {
			return 0, false
		}
		for i := 2; i < len(s); i++ {
			if s[i] != '0' {
				return 0, false
			}
		}
		return 1, true
	default:
		return 0, false
	}
}

type gzipResponseWriter struct {
	w                   http.ResponseWriter
	pool                *writerPool
	minBytes            int
	matcher             *typeMatcher
	compressWithCookies bool

	status      int
	wroteHeader bool
	decided     bool
	compressing bool
	matchedCT   string
	gz          *pooledGzipWriter
	buf         bytes.Buffer
}

func (g *gzipResponseWriter) Header() http.Header {
	return g.w.Header()
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		g.w.WriteHeader(code)
		return
	}
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.status = code

	if code == http.StatusNoContent || code == http.StatusNotModified {
		g.commitUncompressed()
		return
	}
	if g.headersDisallowCompression() {
		g.commitUncompressed()
		return
	}
	// If Content-Length is known and strictly below minBytes, skip buffering.
	if cl := strings.TrimSpace(g.w.Header().Get("Content-Length")); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n >= 0 && n < int64(g.minBytes) {
			g.commitUncompressed()
			return
		}
	}
	// If Content-Type is already explicitly set and not compressible, pass through.
	if ct := g.w.Header().Get("Content-Type"); ct != "" {
		if !g.matcher.match(ct) {
			g.commitUncompressed()
			return
		}
		g.matchedCT = ct
	}
}

type pendingSetCookieChecker interface {
	PendingSetCookie() bool
}

type responseWriterUnwrapper interface {
	Unwrap() http.ResponseWriter
}

func hasPendingSetCookie(w http.ResponseWriter) bool {
	for w != nil {
		if checker, ok := w.(pendingSetCookieChecker); ok && checker.PendingSetCookie() {
			return true
		}
		u, ok := w.(responseWriterUnwrapper)
		if !ok {
			return false
		}
		next := u.Unwrap()
		if next == w {
			return false
		}
		w = next
	}
	return false
}

func (g *gzipResponseWriter) headersDisallowCompression() bool {
	h := g.w.Header()
	if h.Get("Content-Encoding") != "" {
		return true
	}
	if hasNoTransform(h) {
		return true
	}
	if !g.compressWithCookies && (len(h.Values("Set-Cookie")) > 0 || hasPendingSetCookie(g.w)) {
		return true
	}
	return false
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.decided {
		if g.compressing {
			return g.gz.Write(p)
		}
		return g.w.Write(p)
	}
	if len(p) == 0 {
		return 0, nil
	}

	if g.buf.Len()+len(p) < g.minBytes {
		return g.buf.Write(p)
	}

	// Reached threshold: decide once whether to compress.
	if err := g.decideAndFlush(p); err != nil {
		return 0, err
	}
	if g.compressing {
		return g.gz.Write(p)
	}
	return g.w.Write(p)
}

func (g *gzipResponseWriter) decideAndFlush(incoming []byte) error {
	h := g.w.Header()

	ct := h.Get("Content-Type")
	if ct == "" {
		ct = sniffContentType(g.buf.Bytes(), incoming)
		if ct != "" {
			h.Set("Content-Type", ct)
		}
	}

	ctOK := ct != "" && (ct == g.matchedCT || g.matcher.match(ct))
	if g.headersDisallowCompression() || !ctOK {
		g.commitUncompressed()
		if g.buf.Len() > 0 {
			_, err := g.w.Write(g.buf.Bytes())
			g.buf.Reset()
			return err
		}
		return nil
	}

	g.decided = true
	g.compressing = true
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	weakenETag(h)
	g.w.WriteHeader(g.status)

	g.gz = g.pool.get(g.w)

	if g.buf.Len() > 0 {
		_, err := g.gz.Write(g.buf.Bytes())
		g.buf.Reset()
		return err
	}
	return nil
}

func (g *gzipResponseWriter) commitUncompressed() {
	if g.decided {
		return
	}
	g.decided = true
	g.compressing = false
	if g.status == 0 {
		g.status = http.StatusOK
	}
	g.w.WriteHeader(g.status)
}

// Flush flushes buffered or compressed data to the underlying ResponseWriter.
// If called before MinBytes have been written, the response commits
// uncompressed so streaming/SSE responses are not delayed.
func (g *gzipResponseWriter) Flush() {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if !g.decided {
		h := g.w.Header()
		if h.Get("Content-Type") == "" && g.buf.Len() > 0 {
			h.Set("Content-Type", http.DetectContentType(g.buf.Bytes()))
		}
		g.commitUncompressed()
		if g.buf.Len() > 0 {
			_, _ = g.w.Write(g.buf.Bytes())
			g.buf.Reset()
		}
	} else if g.compressing && g.gz != nil {
		_ = g.gz.Flush()
	}
	_ = http.NewResponseController(g.w).Flush()
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.w
}

func (g *gzipResponseWriter) finish() {
	if !g.decided {
		if !g.wroteHeader && g.buf.Len() == 0 {
			response.AddVary(g.w, "Accept-Encoding")
			return
		}
		h := g.w.Header()
		if h.Get("Content-Type") == "" && g.buf.Len() > 0 {
			h.Set("Content-Type", http.DetectContentType(g.buf.Bytes()))
		}
		g.commitUncompressed()
		if g.buf.Len() > 0 {
			_, _ = g.w.Write(g.buf.Bytes())
			g.buf.Reset()
		}
		return
	}
	if g.gz != nil {
		// Only stage the final deflate output and trailer. Earlier writes and
		// explicit flushes stream directly. Return the compressor before the
		// final network write can block on a slow client.
		g.gz.dst.Writer = &g.buf
		err := g.gz.Close()
		g.pool.put(g.gz)
		g.gz = nil
		if err == nil {
			_, _ = g.w.Write(g.buf.Bytes())
		}
	}
}

func (g *gzipResponseWriter) release() {
	if g.gz != nil {
		// A panic interrupted the handler or finish. Never close a partial
		// stream during unwinding. Reset it without writing more bytes.
		g.pool.put(g.gz)
	}
	g.buf.Reset()
	if g.buf.Cap() > maxPooledGzipBuf {
		g.buf = bytes.Buffer{}
	}
	*g = gzipResponseWriter{buf: g.buf}
	gzipResponseWriterPool.Put(g)
}

func weakenETag(h http.Header) {
	etag := strings.TrimSpace(h.Get("ETag"))
	if strings.HasPrefix(etag, `"`) {
		h.Set("ETag", "W/"+etag)
	}
}

func hasNoTransform(h http.Header) bool {
	for _, line := range h["Cache-Control"] {
		rest := line
		for {
			part, after, hasComma := strings.Cut(rest, ",")
			token := strings.Trim(part, " \t")
			if eq := strings.IndexByte(token, '='); eq >= 0 {
				token = strings.Trim(token[:eq], " \t")
			}
			if strings.EqualFold(token, "no-transform") {
				return true
			}
			if !hasComma {
				break
			}
			rest = after
		}
	}
	return false
}

func sniffContentType(buffered, incoming []byte) string {
	const limit = 512 // http.DetectContentType examines at most 512 bytes.
	if len(buffered) == 0 {
		return http.DetectContentType(incoming)
	}
	if len(buffered) >= limit {
		return http.DetectContentType(buffered)
	}
	var sample [limit]byte
	n := copy(sample[:], buffered)
	n += copy(sample[n:], incoming)
	return http.DetectContentType(sample[:n])
}
