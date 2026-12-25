package response

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultConditionalMaxBytes int64 = 1 << 20
	maxPooledBufCap                  = 64 << 10
)

// ETag returns a strong quoted SHA-256 entity-tag (`"<hex>"`) for data.
func ETag(data []byte) string {
	sum := sha256.Sum256(data)
	var buf [66]byte
	buf[0] = '"'
	hex.Encode(buf[1:65], sum[:])
	buf[65] = '"'
	return string(buf[:])
}

// WeakETag returns a weak quoted SHA-256 entity-tag (`W/"<hex>"`) for data.
func WeakETag(data []byte) string {
	sum := sha256.Sum256(data)
	var buf [68]byte
	buf[0] = 'W'
	buf[1] = '/'
	buf[2] = '"'
	hex.Encode(buf[3:67], sum[:])
	buf[67] = '"'
	return string(buf[:])
}

// MatchETag reports whether etag matches the entity-tag list (or "*") in header
// according to RFC 9110 §8.8.3.2. When strong is true, strong comparison is used
// (both tags must be strong and have identical opaque-tags). When strong is
// false, weak comparison is used (opaque-tags must match regardless of W/).
// Wildcard "*" matches any valid entity-tag. Malformed inputs return false.
func MatchETag(header, etag string, strong bool) bool {
	targetWeak, targetOpaque, rest, ok := parseEntityTag(trimOWS(etag))
	if !ok || trimOWS(rest) != "" {
		return false
	}

	h := trimOWS(header)
	if h == "" {
		return false
	}
	if h == "*" {
		return true
	}

	matched := false
	for h != "" {
		h = trimOWS(h)
		if h == "" {
			break
		}
		if h[0] == ',' {
			h = h[1:]
			continue
		}
		weak, opaque, next, ok := parseEntityTag(h)
		if !ok {
			return false
		}
		if strong {
			if !weak && !targetWeak && opaque == targetOpaque {
				matched = true
			}
		} else {
			if opaque == targetOpaque {
				matched = true
			}
		}
		h = trimOWS(next)
		if h != "" {
			if h[0] != ',' {
				return false
			}
			h = h[1:]
		}
	}
	return matched
}

// parseEntityTag parses a single RFC 9110 §8.8.3 entity-tag from the start of s:
// entity-tag = [ %s"W/" ] DQUOTE *etagc DQUOTE
// etagc      = %x21 / %x23-7E / obs-text
func parseEntityTag(s string) (weak bool, opaque, rest string, ok bool) {
	if strings.HasPrefix(s, "W/") {
		weak = true
		s = s[2:]
	}
	if len(s) < 2 || s[0] != '"' {
		return false, "", "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			return weak, s[1:i], s[i+1:], true
		}
		if !isETagChar(c) {
			return false, "", "", false
		}
	}
	return false, "", "", false
}

func isETagChar(c byte) bool {
	return c == 0x21 || (c >= 0x23 && c <= 0x7e) || c >= 0x80
}

func trimOWS(s string) string {
	return strings.Trim(s, " \t")
}

// Preconditions holds the current representation's validators for
// CheckPreconditions.
type Preconditions struct {
	ETag         string
	LastModified time.Time
}

// CheckPreconditions evaluates HTTP conditional request headers per RFC 9110
// §13.2.2 in exact precedence order:
//  1. If-Match (strong comparison -> 412 Precondition Failed)
//  2. If-Unmodified-Since (only when If-Match is absent -> 412)
//  3. If-None-Match (weak comparison -> 304 for GET/HEAD, 412 otherwise)
//  4. If-Modified-Since (only when If-None-Match is absent and method is GET/HEAD -> 304)
//
// It sets ETag and Last-Modified headers on 200 (returning false) and 304
// (returning true). It returns true when a 304 or 412 response has been written.
func CheckPreconditions(w http.ResponseWriter, r *http.Request, p Preconditions) bool {
	hasValidator := p.ETag != "" || !p.LastModified.IsZero()
	isGetOrHead := r.Method == http.MethodGet || r.Method == http.MethodHead

	// Step 1: If-Match (strong comparison).
	if ifMatch, present := joinedHeader(r.Header, "If-Match"); present {
		var ok bool
		if trimOWS(ifMatch) == "*" {
			ok = hasValidator
		} else {
			ok = MatchETag(ifMatch, p.ETag, true)
		}
		if !ok {
			w.WriteHeader(http.StatusPreconditionFailed)
			return true
		}
	} else if !p.LastModified.IsZero() {
		// Step 2: If-Unmodified-Since (evaluated only when If-Match is absent).
		if ius, present := joinedHeader(r.Header, "If-Unmodified-Since"); present {
			if t, err := http.ParseTime(trimOWS(ius)); err == nil && truncateSeconds(p.LastModified).After(truncateSeconds(t)) {
				w.WriteHeader(http.StatusPreconditionFailed)
				return true
			}
		}
	}

	// Step 3: If-None-Match (weak comparison).
	if ifNoneMatch, present := joinedHeader(r.Header, "If-None-Match"); present {
		var matched bool
		if trimOWS(ifNoneMatch) == "*" {
			matched = hasValidator
		} else {
			matched = MatchETag(ifNoneMatch, p.ETag, false)
		}
		if matched {
			if isGetOrHead {
				writeNotModified(w, p)
			} else {
				w.WriteHeader(http.StatusPreconditionFailed)
			}
			return true
		}
	} else if isGetOrHead && !p.LastModified.IsZero() {
		// Step 4: If-Modified-Since (only when If-None-Match is absent and GET/HEAD).
		if ims, present := joinedHeader(r.Header, "If-Modified-Since"); present {
			if t, err := http.ParseTime(trimOWS(ims)); err == nil {
				if !truncateSeconds(p.LastModified).After(truncateSeconds(t)) {
					writeNotModified(w, p)
					return true
				}
			}
		}
	}

	// Step 5: Preconditions passed; emit validators for the 200 response.
	setValidators(w.Header(), p)
	return false
}

func setValidators(h http.Header, p Preconditions) {
	if p.ETag != "" {
		h.Set("Etag", p.ETag)
	}
	if !p.LastModified.IsZero() {
		h.Set("Last-Modified", p.LastModified.UTC().Format(http.TimeFormat))
	}
}

func writeNotModified(w http.ResponseWriter, p Preconditions) {
	h := w.Header()
	setValidators(h, p)
	h.Del("Content-Type")
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	w.WriteHeader(http.StatusNotModified)
}

func truncateSeconds(t time.Time) time.Time {
	return time.Unix(t.Unix(), 0).UTC()
}

// joinedHeader takes a canonical header key. Keep the common zero/one-value
// cases allocation-free, including repeated fields with only one nonempty line.
func joinedHeader(h http.Header, key string) (string, bool) {
	vals := h[key]
	var first string
	size := 0
	for _, v := range vals {
		if trimOWS(v) == "" {
			continue
		}
		if first == "" {
			first = v
		} else {
			size += 2 // ", "
		}
		size += len(v)
	}
	if size == len(first) {
		return first, first != ""
	}
	var joined strings.Builder
	joined.Grow(size)
	for _, v := range vals {
		if trimOWS(v) != "" {
			if joined.Len() > 0 {
				joined.WriteString(", ")
			}
			joined.WriteString(v)
		}
	}
	return joined.String(), true
}

// CacheOptions configures Cache-Control response directives.
type CacheOptions struct {
	Public               bool
	Private              bool
	NoCache              bool
	NoStore              bool
	MustRevalidate       bool
	Immutable            bool
	MaxAge               time.Duration
	SharedMaxAge         time.Duration
	StaleWhileRevalidate time.Duration
}

// CacheControl formats opts into an RFC 9111 Cache-Control header value.
// If both Private and Public are set, Private takes precedence. Negative
// durations are ignored.
func CacheControl(opts CacheOptions) string {
	var parts []string
	if opts.Private {
		parts = append(parts, "private")
	} else if opts.Public {
		parts = append(parts, "public")
	}
	if opts.NoCache {
		parts = append(parts, "no-cache")
	}
	if opts.NoStore {
		parts = append(parts, "no-store")
	}
	if opts.MaxAge > 0 {
		parts = append(parts, fmt.Sprintf("max-age=%d", int64(opts.MaxAge/time.Second)))
	}
	if opts.SharedMaxAge > 0 {
		parts = append(parts, fmt.Sprintf("s-maxage=%d", int64(opts.SharedMaxAge/time.Second)))
	}
	if opts.MustRevalidate {
		parts = append(parts, "must-revalidate")
	}
	if opts.Immutable {
		parts = append(parts, "immutable")
	}
	if opts.StaleWhileRevalidate > 0 {
		parts = append(parts, fmt.Sprintf("stale-while-revalidate=%d", int64(opts.StaleWhileRevalidate/time.Second)))
	}
	return strings.Join(parts, ", ")
}

// SetCacheControl sets the Cache-Control header on w from opts when non-empty.
func SetCacheControl(w http.ResponseWriter, opts CacheOptions) {
	if v := CacheControl(opts); v != "" {
		w.Header().Set("Cache-Control", v)
	}
}

// AddVary appends header names to the Vary response header without duplicates,
// comparing names case-insensitively. Empty entries and values containing
// whitespace or control characters are ignored.
func AddVary(w http.ResponseWriter, headers ...string) {
	if len(headers) == 0 {
		return
	}
	h := w.Header()
	// Fast path: single valid header name (e.g. "Accept", "Accept-Encoding", "Origin").
	if len(headers) == 1 {
		raw := headers[0]
		if strings.IndexByte(raw, ',') < 0 {
			tok := trimOWS(raw)
			if tok == "" || !isValidVaryToken(tok) {
				return
			}
			existing := h["Vary"]
			if len(existing) == 0 {
				if tok != "*" {
					tok = http.CanonicalHeaderKey(tok)
				}
				h.Set("Vary", tok)
				return
			}
			// Check whether tok is already present in existing Vary header values.
			allValid := len(existing) == 1
			for _, line := range existing {
				rest := line
				for {
					part, after, hasComma := strings.Cut(rest, ",")
					p := trimOWS(part)
					if p == "" || !isValidVaryToken(p) {
						allValid = false
					} else if strings.EqualFold(p, tok) {
						return
					}
					if !hasComma {
						break
					}
					rest = after
				}
			}
			if allValid && strings.IndexByte(existing[0], ',') < 0 {
				if tok != "*" {
					tok = http.CanonicalHeaderKey(tok)
				}
				h.Set("Vary", trimOWS(existing[0])+", "+tok)
				return
			}
		}
	}

	var tokens []string
	seen := make(map[string]struct{}, len(headers)+2)

	addToken := func(raw string, canonicalize bool) {
		rest := raw
		for {
			part, after, hasComma := strings.Cut(rest, ",")
			tok := trimOWS(part)
			if tok != "" && isValidVaryToken(tok) {
				lower := asciiLower(tok)
				if _, ok := seen[lower]; !ok {
					seen[lower] = struct{}{}
					if canonicalize && tok != "*" {
						tok = http.CanonicalHeaderKey(tok)
					}
					tokens = append(tokens, tok)
				}
			}
			if !hasComma {
				break
			}
			rest = after
		}
	}

	for _, existing := range h.Values("Vary") {
		addToken(existing, false)
	}
	for _, name := range headers {
		addToken(name, true)
	}
	if len(tokens) > 0 {
		h.Set("Vary", strings.Join(tokens, ", "))
	}
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

func isValidVaryToken(s string) bool {
	if s == "*" {
		return true
	}
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

func isTokenChar(c byte) bool {
	if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

var conditionalWriterPool = sync.Pool{
	New: func() any {
		return &conditionalWriter{}
	},
}

// Conditional returns middleware that buffers GET and HEAD 200 OK responses up
// to maxBytes (defaulting to 1 MiB when maxBytes <= 0) when no ETag header is
// already set and Cache-Control does not contain no-store. It computes a strong
// SHA-256 ETag, answers 304 Not Modified when If-None-Match matches, and
// streams through unchanged for non-200 responses, flushes, or bodies exceeding
// maxBytes.
func Conditional(maxBytes int64) func(http.Handler) http.Handler {
	if maxBytes <= 0 {
		maxBytes = defaultConditionalMaxBytes
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			cw := conditionalWriterPool.Get().(*conditionalWriter)
			cw.w = w
			cw.r = r
			cw.maxBytes = maxBytes
			cw.status = 0
			cw.wroteHeader = false
			cw.passthrough = false
			cw.buf.Reset()
			defer func() {
				cw.w = nil
				cw.r = nil
				if cw.buf.Cap() > maxPooledBufCap {
					cw.buf = bytes.Buffer{}
				} else {
					cw.buf.Reset()
				}
				conditionalWriterPool.Put(cw)
			}()
			next.ServeHTTP(cw, r)
			cw.finish()
		})
	}
}

type conditionalWriter struct {
	w           http.ResponseWriter
	r           *http.Request
	maxBytes    int64
	status      int
	wroteHeader bool
	passthrough bool
	buf         bytes.Buffer
}

func (c *conditionalWriter) Header() http.Header {
	return c.w.Header()
}

func (c *conditionalWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		c.w.WriteHeader(code)
		return
	}
	if c.wroteHeader {
		return
	}
	c.wroteHeader = true
	c.status = code

	if c.shouldPassthrough(code) {
		c.passthrough = true
		c.w.WriteHeader(code)
	}
}

func (c *conditionalWriter) shouldPassthrough(code int) bool {
	if code != http.StatusOK {
		return true
	}
	h := c.w.Header()
	if h.Get("ETag") != "" {
		return true
	}
	if hasCacheDirective(h, "no-store") {
		return true
	}
	if cl := h.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(trimOWS(cl), 10, 64); err == nil && n > c.maxBytes {
			return true
		}
	}
	return false
}

func (c *conditionalWriter) Write(p []byte) (int, error) {
	if !c.wroteHeader {
		c.WriteHeader(http.StatusOK)
	}
	if c.passthrough {
		return c.w.Write(p)
	}
	if int64(c.buf.Len())+int64(len(p)) > c.maxBytes {
		if err := c.flushToUnderlying(p); err != nil {
			return 0, err
		}
		return c.w.Write(p)
	}
	return c.buf.Write(p)
}

func (c *conditionalWriter) flushToUnderlying(incoming []byte) error {
	c.passthrough = true
	h := c.w.Header()
	if h.Get("Content-Type") == "" {
		sample := sniffSample(c.buf.Bytes(), incoming)
		if len(sample) > 0 {
			h.Set("Content-Type", http.DetectContentType(sample))
		}
	}
	c.w.WriteHeader(c.status)
	if c.buf.Len() > 0 {
		_, err := c.w.Write(c.buf.Bytes())
		c.buf.Reset()
		return err
	}
	return nil
}

func sniffSample(buffered, incoming []byte) []byte {
	const limit = 512
	if len(buffered) >= limit {
		return buffered[:limit]
	}
	if len(buffered) == 0 {
		if len(incoming) > limit {
			return incoming[:limit]
		}
		return incoming
	}
	out := make([]byte, 0, min(limit, len(buffered)+len(incoming)))
	out = append(out, buffered...)
	rem := limit - len(out)
	if len(incoming) > rem {
		out = append(out, incoming[:rem]...)
	} else {
		out = append(out, incoming...)
	}
	return out
}

// Flush switches to passthrough mode so streaming responses are never stalled.
func (c *conditionalWriter) Flush() {
	if !c.wroteHeader {
		c.WriteHeader(http.StatusOK)
	}
	if !c.passthrough {
		_ = c.flushToUnderlying(nil)
	}
	_ = http.NewResponseController(c.w).Flush()
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (c *conditionalWriter) Unwrap() http.ResponseWriter {
	return c.w
}

func (c *conditionalWriter) finish() {
	if c.passthrough {
		return
	}
	if !c.wroteHeader {
		c.status = http.StatusOK
	}
	h := c.w.Header()

	// Skip ETag generation if the handler set ETag or Cache-Control: no-store
	// after WriteHeader, or if a HEAD handler elided the body while declaring a
	// non-zero Content-Length.
	if h.Get("ETag") != "" || hasCacheDirective(h, "no-store") || c.isBodylessHeadWithLength(h) {
		c.writeBufferedUnconditional(h)
		return
	}

	body := c.buf.Bytes()
	etag := ETag(body)
	h.Set("ETag", etag)

	if inm, present := joinedHeader(c.r.Header, "If-None-Match"); present {
		if trimOWS(inm) == "*" || MatchETag(inm, etag, false) {
			h.Del("Content-Type")
			h.Del("Content-Length")
			h.Del("Content-Encoding")
			c.w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	c.writeBufferedUnconditional(h)
}

func (c *conditionalWriter) isBodylessHeadWithLength(h http.Header) bool {
	if c.r.Method != http.MethodHead || c.buf.Len() > 0 {
		return false
	}
	cl := trimOWS(h.Get("Content-Length"))
	if cl == "" {
		return false
	}
	n, err := strconv.ParseInt(cl, 10, 64)
	return err == nil && n > 0
}

func (c *conditionalWriter) writeBufferedUnconditional(h http.Header) {
	body := c.buf.Bytes()
	if h.Get("Content-Type") == "" && len(body) > 0 {
		h.Set("Content-Type", http.DetectContentType(body))
	}
	if h.Get("Content-Encoding") == "" && !c.isBodylessHeadWithLength(h) {
		h.Set("Content-Length", strconv.Itoa(len(body)))
	}
	c.w.WriteHeader(c.status)
	if c.r.Method != http.MethodHead && len(body) > 0 {
		_, _ = c.w.Write(body)
	}
}

func hasCacheDirective(h http.Header, directive string) bool {
	for _, line := range h["Cache-Control"] {
		rest := line
		for {
			part, after, hasComma := strings.Cut(rest, ",")
			token := trimOWS(part)
			if eq := strings.IndexByte(token, '='); eq >= 0 {
				token = trimOWS(token[:eq])
			}
			if strings.EqualFold(token, directive) {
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
