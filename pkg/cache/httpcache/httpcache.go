// Package httpcache provides safe HTTP response caching middleware and
// server-rendered UI fragment caching backed by cache.Client.
//
// By default it refuses to cache authenticated, cookied, private, no-store,
// Set-Cookie, Vary: *, non-200, or oversized responses so private content
// cannot leak across callers.
package httpcache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
)

// DefaultMaxBodyBytes is the default maximum response body size buffered for
// caching (1 MiB). Larger responses stream through to the client without being
// cached.
const DefaultMaxBodyBytes = 1 << 20

// Config controls HTTP response caching behavior in Middleware.
type Config struct {
	// TTL is how long cached responses remain valid. Must be positive.
	TTL time.Duration

	// MaxBodyBytes limits the largest response body cached. Zero defaults to
	// DefaultMaxBodyBytes (1 MiB). Negative values are rejected.
	MaxBodyBytes int

	// Vary lists request header names whose values vary the cache key
	// (for example, "Accept-Language" or "Accept-Encoding").
	// Each entry must be a valid HTTP header token and may not be "*".
	Vary []string

	// IncludeHost incorporates the request host (case-insensitively) into the
	// default cache key. Enable this when one cache namespace serves multiple
	// hosts.
	IncludeHost bool

	// StatusCodes lists HTTP response status codes eligible for caching.
	// Empty defaults to []int{http.StatusOK}.
	StatusCodes []int

	// CopyHeaders lists additional response header names to store and replay
	// alongside Content-Type, Content-Encoding, Content-Language, ETag,
	// Last-Modified, Vary, and Cache-Control. Sensitive headers (Set-Cookie,
	// Cookie, Authorization) are rejected.
	CopyHeaders []string

	// AllowCookies permits caching requests that carry a Cookie header, but
	// ONLY when Key is also configured to scope the cache key safely.
	AllowCookies bool

	// Key optionally computes the logical cache key for r. Returning ok=false
	// (or an empty key) bypasses the cache for that request. When nil, the
	// default length-framed CacheKey is used.
	Key func(*http.Request) (string, bool)

	// OnError is called on non-fatal cache backend or decode errors while the
	// middleware fails open and serves the underlying handler.
	OnError func(*http.Request, error)

	// Coalesce enables in-process miss coalescing (singleflight) for concurrent
	// cache misses on the same cache key. When the leader produces a cacheable
	// response, waiting requests receive the cached entry without re-running the
	// handler; if the leader's response is uncacheable or streams, waiters fall
	// back to executing the handler directly.
	Coalesce bool
}

var defaultPreservedHeaders = []string{
	"Cache-Control",
	"Content-Encoding",
	"Content-Language",
	"Content-Type",
	"ETag",
	"Last-Modified",
	"Vary",
}

// Middleware returns an HTTP middleware that caches eligible GET and HEAD
// responses in client according to cfg.
func Middleware(client *cache.Client, cfg Config) (func(http.Handler) http.Handler, error) {
	if client == nil {
		return nil, errors.New("httpcache: nil cache client")
	}
	if cfg.TTL <= 0 {
		return nil, fmt.Errorf("httpcache: %w", cache.ErrInvalidTTL)
	}
	if cfg.MaxBodyBytes < 0 {
		return nil, errors.New("httpcache: MaxBodyBytes must not be negative")
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody == 0 {
		maxBody = DefaultMaxBodyBytes
	}
	if cfg.AllowCookies && cfg.Key == nil {
		return nil, errors.New("httpcache: AllowCookies requires a custom Key function")
	}
	vary, err := normalizeVaryHeaders(cfg.Vary)
	if err != nil {
		return nil, err
	}
	preserved, err := buildPreservedHeaderSet(cfg.CopyHeaders)
	if err != nil {
		return nil, err
	}
	statuses, err := buildAllowedStatuses(cfg.StatusCodes)
	if err != nil {
		return nil, err
	}

	ttl := cfg.TTL
	includeHost := cfg.IncludeHost
	allowCookies := cfg.AllowCookies
	keyFn := cfg.Key
	onError := cfg.OnError
	coalesce := cfg.Coalesce
	defaultCC := defaultCacheControl(ttl)
	varyAcceptEncoding := hasVaryHeader(vary, "Accept-Encoding")
	var flights flightGroup

	return func(next http.Handler) http.Handler {
		serveMiss := func(w http.ResponseWriter, r *http.Request, key string) (cachedEntry, bool) {
			buf := getCaptureBuf()
			defer putCaptureBuf(buf)
			cw := &captureWriter{
				w:                  w,
				header:             make(http.Header, 8),
				buf:                buf,
				maxBodyBytes:       maxBody,
				allowedStatuses:    statuses,
				varyAcceptEncoding: varyAcceptEncoding,
				cacheable:          true,
			}
			next.ServeHTTP(cw, r)
			if cw.streaming {
				return cachedEntry{}, false
			}
			if !cw.wroteHeader {
				cw.status = http.StatusOK
			}

			var cached cachedEntry
			var storedOK bool
			_, statusAllowed := statuses[cw.status]
			if cw.cacheable && statusAllowed && responseHeadersCacheable(cw.header, varyAcceptEncoding) && cw.buf.Len() <= maxBody {
				body := cw.buf.Bytes()
				if len(cw.header.Values("Content-Type")) == 0 && len(body) > 0 && r.Method != http.MethodHead {
					cw.header.Set("Content-Type", http.DetectContentType(body))
				}
				if len(cw.header.Values("Cache-Control")) == 0 {
					cw.header.Set("Cache-Control", defaultCC)
				}
				mergeVary(cw.header, vary)

				stored := filterPreservedHeaders(cw.header, preserved)
				entry := cachedEntry{
					Status:  cw.status,
					Headers: stored,
					Body:    body,
				}
				encoded := encodeEntry(entry)
				if err := client.Set(r.Context(), key, encoded, ttl); err != nil && onError != nil {
					onError(r, err)
				}
				if coalesce {
					cached = cachedEntry{
						Status:  entry.Status,
						Headers: entry.Headers,
						Body:    append([]byte(nil), body...),
					}
					storedOK = true
				}
			}

			copyResponseHeaders(w.Header(), cw.header)
			w.WriteHeader(cw.status)
			if r.Method != http.MethodHead && cw.buf.Len() > 0 {
				_, _ = w.Write(cw.buf.Bytes())
			}
			return cached, storedOK
		}

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !requestEligible(r, allowCookies, keyFn != nil) {
				next.ServeHTTP(w, r)
				return
			}
			var key string
			if keyFn != nil {
				var ok bool
				key, ok = keyFn(r)
				if !ok || key == "" {
					next.ServeHTTP(w, r)
					return
				}
			} else {
				key = buildCacheKey(r, includeHost, vary)
			}

			raw, hit, err := client.Get(r.Context(), key)
			if err != nil {
				if onError != nil {
					onError(r, err)
				}
				next.ServeHTTP(w, r)
				return
			}
			if hit {
				entry, err := decodeEntry(raw)
				if err != nil {
					if onError != nil {
						onError(r, err)
					}
					next.ServeHTTP(w, r)
					return
				}
				writeCachedResponse(w, r, entry)
				return
			}

			if !coalesce {
				serveMiss(w, r, key)
				return
			}

			call, leader := flights.join(key)
			if leader {
				defer flights.finish(key, call)
				entry, ok := serveMiss(w, r, key)
				call.entry = entry
				call.ok = ok
				return
			}
			select {
			case <-call.done:
				if call.ok {
					writeCachedResponse(w, r, call.entry)
					return
				}
			case <-r.Context().Done():
				return
			}
			// Leader response was uncacheable or streamed; fall back to next.
			next.ServeHTTP(w, r)
		})
	}, nil
}

type flightCall struct {
	done  chan struct{}
	entry cachedEntry
	ok    bool
}

type flightGroup struct {
	mu    sync.Mutex
	calls map[string]*flightCall
}

func (g *flightGroup) join(key string) (*flightCall, bool) {
	g.mu.Lock()
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		return c, false
	}
	if g.calls == nil {
		g.calls = map[string]*flightCall{}
	}
	c := &flightCall{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()
	return c, true
}

func (g *flightGroup) finish(key string, c *flightCall) {
	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
	close(c.done)
}

// Invalidate explicitly deletes key from client. Use it with the logical key
// returned by CacheKey (or a custom Key function) or a fragment key.
func Invalidate(ctx context.Context, client *cache.Client, key string) error {
	if client == nil {
		return errors.New("httpcache: nil cache client")
	}
	return client.Delete(ctx, key)
}

// CacheKey builds the deterministic, length-framed logical cache key for r
// under cfg (incorporating method, optional Host, path, raw query, and
// configured Vary request header values). The returned key always fits
// cache.Client's key length limit.
func CacheKey(r *http.Request, cfg Config) (string, error) {
	if r == nil || r.URL == nil {
		return "", errors.New("httpcache: request and URL are required")
	}
	vary, err := normalizeVaryHeaders(cfg.Vary)
	if err != nil {
		return "", err
	}
	return buildCacheKey(r, cfg.IncludeHost, vary), nil
}

var sha256Pool = sync.Pool{
	New: func() any { return sha256.New() },
}

func writeFramedToHash(h hash.Hash, numBuf []byte, s string) {
	numBuf = strconv.AppendInt(numBuf[:0], int64(len(s)), 10)
	numBuf = append(numBuf, ':')
	_, _ = h.Write(numBuf)
	_, _ = io.WriteString(h, s)
	_, _ = h.Write([]byte{';'})
}

func writeCountToHash(h hash.Hash, numBuf []byte, n int) {
	numBuf = strconv.AppendInt(numBuf[:0], int64(n), 10)
	numBuf = append(numBuf, ':')
	_, _ = h.Write(numBuf)
}

func writeLowerFramedToHash(h hash.Hash, numBuf []byte, s string) {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		writeFramedToHash(h, numBuf, s)
		return
	}
	writeFramedToHash(h, numBuf, strings.ToLower(s))
}

func buildCacheKey(r *http.Request, includeHost bool, vary []string) string {
	h := sha256Pool.Get().(hash.Hash)
	h.Reset()
	var numStack [24]byte
	numBuf := numStack[:0]
	writeFramedToHash(h, numBuf, r.Method)
	if includeHost {
		host := r.Host
		if host == "" && r.URL != nil {
			host = r.URL.Host
		}
		_, _ = h.Write([]byte("1:"))
		writeLowerFramedToHash(h, numBuf, host)
	} else {
		_, _ = h.Write([]byte("0:"))
	}
	writeFramedToHash(h, numBuf, r.URL.Path)
	writeFramedToHash(h, numBuf, r.URL.RawPath)
	writeFramedToHash(h, numBuf, r.URL.RawQuery)
	writeCountToHash(h, numBuf, len(vary))
	for _, hdr := range vary {
		writeFramedToHash(h, numBuf, hdr)
		vals := r.Header.Values(hdr)
		writeCountToHash(h, numBuf, len(vals))
		for _, v := range vals {
			writeFramedToHash(h, numBuf, v)
		}
	}
	var sum [32]byte
	h.Sum(sum[:0])
	sha256Pool.Put(h)
	var keyBuf [10 + 64]byte
	copy(keyBuf[:10], "httpcache:")
	hex.Encode(keyBuf[10:], sum[:])
	return string(keyBuf[:])
}

func requestEligible(r *http.Request, allowCookies, hasCustomKey bool) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if len(r.Header.Values("Authorization")) > 0 {
		return false
	}
	if len(r.Header.Values("Cookie")) > 0 && !(allowCookies && hasCustomKey) {
		return false
	}
	if hasCacheControlDirective(r.Header.Values("Cache-Control"), "no-store") {
		return false
	}
	return true
}

func hasVaryHeader(vary []string, target string) bool {
	canon := http.CanonicalHeaderKey(target)
	for _, h := range vary {
		if http.CanonicalHeaderKey(h) == canon {
			return true
		}
	}
	return false
}

func hasContentEncoding(h http.Header) bool {
	for k, vals := range h {
		if strings.EqualFold(k, "Content-Encoding") {
			for _, v := range vals {
				if strings.TrimSpace(v) != "" {
					return true
				}
			}
		}
	}
	return false
}

func responseHeadersCacheable(h http.Header, varyAcceptEncoding bool) bool {
	if len(h.Values("Set-Cookie")) > 0 {
		return false
	}
	if !varyAcceptEncoding && hasContentEncoding(h) {
		return false
	}
	if hasCacheControlDirective(h.Values("Cache-Control"), "private", "no-store", "no-cache") {
		return false
	}
	for _, raw := range h.Values("Vary") {
		for _, part := range strings.Split(raw, ",") {
			if strings.TrimSpace(part) == "*" {
				return false
			}
		}
	}
	return true
}

func hasCacheControlDirective(values []string, targets ...string) bool {
	for _, raw := range values {
		var inQuote, escaped bool
		start := 0
		for i := 0; i <= len(raw); i++ {
			if i < len(raw) {
				ch := raw[i]
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' && inQuote {
					escaped = true
					continue
				}
				if ch == '"' {
					inQuote = !inQuote
					continue
				}
				if ch != ',' || inQuote {
					continue
				}
			}
			part := strings.TrimSpace(raw[start:i])
			start = i + 1
			if part == "" {
				continue
			}
			if eq := strings.IndexByte(part, '='); eq >= 0 {
				part = strings.TrimSpace(part[:eq])
			}
			for _, t := range targets {
				if strings.EqualFold(part, t) {
					return true
				}
			}
		}
	}
	return false
}

func defaultCacheControl(ttl time.Duration) string {
	secs := int64(ttl / time.Second)
	if secs < 0 {
		secs = 0
	}
	return "public, max-age=" + strconv.FormatInt(secs, 10)
}

func normalizeVaryHeaders(vary []string) ([]string, error) {
	if len(vary) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(vary))
	out := make([]string, 0, len(vary))
	for _, raw := range vary {
		if !isValidHeaderName(raw) {
			return nil, fmt.Errorf("httpcache: invalid Vary header name %q", raw)
		}
		canon := http.CanonicalHeaderKey(raw)
		if _, dup := seen[canon]; !dup {
			seen[canon] = struct{}{}
			out = append(out, canon)
		}
	}
	sort.Strings(out)
	return out, nil
}

func buildPreservedHeaderSet(copyHeaders []string) (map[string]struct{}, error) {
	set := make(map[string]struct{}, len(defaultPreservedHeaders)+len(copyHeaders))
	for _, h := range defaultPreservedHeaders {
		set[http.CanonicalHeaderKey(h)] = struct{}{}
	}
	for _, raw := range copyHeaders {
		if !isValidHeaderName(raw) {
			return nil, fmt.Errorf("httpcache: invalid CopyHeaders name %q", raw)
		}
		canon := http.CanonicalHeaderKey(raw)
		if canon == "Set-Cookie" || canon == "Authorization" || canon == "Cookie" {
			return nil, fmt.Errorf("httpcache: sensitive header %q cannot be cached in CopyHeaders", raw)
		}
		set[canon] = struct{}{}
	}
	return set, nil
}

func buildAllowedStatuses(codes []int) (map[int]struct{}, error) {
	if len(codes) == 0 {
		return map[int]struct{}{http.StatusOK: {}}, nil
	}
	out := make(map[int]struct{}, len(codes))
	for _, code := range codes {
		if code < 200 || code > 599 {
			return nil, fmt.Errorf("httpcache: invalid cacheable status code %d", code)
		}
		out[code] = struct{}{}
	}
	return out, nil
}

// isValidHeaderName validates RFC 9110 token characters and explicitly rejects "*".
func isValidHeaderName(name string) bool {
	if len(name) == 0 || name == "*" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func mergeVary(h http.Header, add []string) {
	if len(add) == 0 {
		return
	}
	seen := make(map[string]struct{})
	var tokens []string
	for _, raw := range h.Values("Vary") {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.TrimSpace(part)
			if tok == "" {
				continue
			}
			canon := http.CanonicalHeaderKey(tok)
			if _, ok := seen[canon]; !ok {
				seen[canon] = struct{}{}
				tokens = append(tokens, canon)
			}
		}
	}
	for _, name := range add {
		canon := http.CanonicalHeaderKey(name)
		if _, ok := seen[canon]; !ok {
			seen[canon] = struct{}{}
			tokens = append(tokens, canon)
		}
	}
	if len(tokens) > 0 {
		h.Set("Vary", strings.Join(tokens, ", "))
	}
}

func filterPreservedHeaders(src http.Header, allowed map[string]struct{}) http.Header {
	out := make(http.Header, len(allowed))
	for k, vals := range src {
		canon := http.CanonicalHeaderKey(k)
		if canon == "Set-Cookie" {
			continue
		}
		if _, ok := allowed[canon]; ok && len(vals) > 0 {
			out[canon] = append([]string(nil), vals...)
		}
	}
	return out
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		if http.CanonicalHeaderKey(k) == "Vary" && len(dst.Values("Vary")) > 0 {
			for _, v := range vals {
				mergeVary(dst, strings.Split(v, ","))
			}
			continue
		}
		dst[k] = append([]string(nil), vals...)
	}
}

func writeCachedResponse(w http.ResponseWriter, r *http.Request, entry cachedEntry) {
	dst := w.Header()
	for k, vals := range entry.Headers {
		canon := http.CanonicalHeaderKey(k)
		if canon == "Set-Cookie" {
			continue
		}
		if canon == "Vary" && len(dst.Values("Vary")) > 0 {
			for _, v := range vals {
				mergeVary(dst, strings.Split(v, ","))
			}
			continue
		}
		dst[canon] = append([]string(nil), vals...)
	}
	w.WriteHeader(entry.Status)
	if r.Method != http.MethodHead && len(entry.Body) > 0 {
		_, _ = w.Write(entry.Body)
	}
}

const maxPooledCaptureCap = 128 << 10

var captureBufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

func getCaptureBuf() *bytes.Buffer {
	b := captureBufPool.Get().(*bytes.Buffer)
	b.Reset()
	return b
}

func putCaptureBuf(b *bytes.Buffer) {
	if b == nil || b.Cap() > maxPooledCaptureCap {
		return
	}
	b.Reset()
	captureBufPool.Put(b)
}

type captureWriter struct {
	w                  http.ResponseWriter
	header             http.Header
	buf                *bytes.Buffer
	maxBodyBytes       int
	allowedStatuses    map[int]struct{}
	varyAcceptEncoding bool
	status             int
	wroteHeader        bool
	streaming          bool
	cacheable          bool
}

func (cw *captureWriter) Header() http.Header {
	if cw.streaming {
		return cw.w.Header()
	}
	return cw.header
}

func (cw *captureWriter) WriteHeader(code int) {
	if cw.streaming {
		if !cw.wroteHeader {
			cw.wroteHeader = true
			cw.status = code
			cw.w.WriteHeader(code)
		}
		return
	}
	if cw.wroteHeader {
		return
	}
	if code >= 100 && code <= 199 {
		cw.cacheable = false
		cw.streaming = true
		copyResponseHeaders(cw.w.Header(), cw.header)
		cw.w.WriteHeader(code)
		return
	}
	cw.wroteHeader = true
	cw.status = code
	_, statusAllowed := cw.allowedStatuses[code]
	if !statusAllowed || !responseHeadersCacheable(cw.header, cw.varyAcceptEncoding) {
		cw.cacheable = false
		cw.streaming = true
		copyResponseHeaders(cw.w.Header(), cw.header)
		cw.w.WriteHeader(code)
	}
}

func (cw *captureWriter) Write(p []byte) (int, error) {
	if cw.streaming {
		return cw.w.Write(p)
	}
	if !cw.wroteHeader {
		cw.WriteHeader(http.StatusOK)
		if cw.streaming {
			return cw.w.Write(p)
		}
	}
	if cw.buf.Len()+len(p) > cw.maxBodyBytes {
		cw.cacheable = false
		cw.streaming = true
		copyResponseHeaders(cw.w.Header(), cw.header)
		cw.w.WriteHeader(cw.status)
		if cw.buf.Len() > 0 {
			buffered := cw.buf.Bytes()
			if _, err := cw.w.Write(buffered); err != nil {
				cw.buf.Reset()
				return 0, err
			}
			cw.buf.Reset()
		}
		return cw.w.Write(p)
	}
	return cw.buf.Write(p)
}

func (cw *captureWriter) Flush() {
	if !cw.streaming {
		cw.cacheable = false
		cw.streaming = true
		copyResponseHeaders(cw.w.Header(), cw.header)
		if !cw.wroteHeader {
			cw.wroteHeader = true
			cw.status = http.StatusOK
		}
		cw.w.WriteHeader(cw.status)
		if cw.buf.Len() > 0 {
			_, _ = cw.w.Write(cw.buf.Bytes())
			cw.buf.Reset()
		}
	}
	_ = http.NewResponseController(cw.w).Flush()
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (cw *captureWriter) Unwrap() http.ResponseWriter {
	return cw.w
}

// Binary cache wire format:
//   magic[4] = "CH1\x00"
//   status   = uint16 big-endian
//   nHeaders = uint32 big-endian
//   for each header (sorted by name):
//     nameLen = uint32 + name bytes
//     nVals   = uint32
//     for each val:
//       valLen = uint32 + val bytes
//   bodyLen  = uint32 + body bytes

var entryMagic = [4]byte{'C', 'H', '1', 0}

type cachedEntry struct {
	Status  int
	Headers http.Header
	Body    []byte
}

func encodeEntry(e cachedEntry) []byte {
	keys := make([]string, 0, len(e.Headers))
	total := 4 + 2 + 4 + 4 + len(e.Body)
	for k, vals := range e.Headers {
		keys = append(keys, k)
		total += 4 + len(k) + 4
		for _, v := range vals {
			total += 4 + len(v)
		}
	}
	sort.Strings(keys)

	b := make([]byte, 0, total)
	b = append(b, entryMagic[:]...)
	b = binary.BigEndian.AppendUint16(b, uint16(e.Status))
	b = binary.BigEndian.AppendUint32(b, uint32(len(keys)))
	for _, k := range keys {
		vals := e.Headers[k]
		b = binary.BigEndian.AppendUint32(b, uint32(len(k)))
		b = append(b, k...)
		b = binary.BigEndian.AppendUint32(b, uint32(len(vals)))
		for _, v := range vals {
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		}
	}
	b = binary.BigEndian.AppendUint32(b, uint32(len(e.Body)))
	b = append(b, e.Body...)
	return b
}

func decodeEntry(raw []byte) (cachedEntry, error) {
	if len(raw) < 4+2+4+4 || !bytes.Equal(raw[:4], entryMagic[:]) {
		return cachedEntry{}, errors.New("httpcache: corrupt cached entry")
	}
	off := 4
	status := int(binary.BigEndian.Uint16(raw[off : off+2]))
	off += 2
	if status < 100 || status > 599 {
		return cachedEntry{}, errors.New("httpcache: invalid cached status")
	}
	nHeaders, off, ok := readU32(raw, off)
	if !ok {
		return cachedEntry{}, errors.New("httpcache: truncated cached entry")
	}
	if int(nHeaders) > len(raw)-off {
		return cachedEntry{}, errors.New("httpcache: invalid header count")
	}
	headers := make(http.Header, nHeaders)
	for range nHeaders {
		name, nextOff, ok := readString(raw, off)
		if !ok {
			return cachedEntry{}, errors.New("httpcache: truncated header name")
		}
		off = nextOff
		nVals, nextOff, ok := readU32(raw, off)
		if !ok || int(nVals) > len(raw)-nextOff {
			return cachedEntry{}, errors.New("httpcache: invalid header values")
		}
		off = nextOff
		vals := make([]string, nVals)
		for i := range nVals {
			val, nextOff, ok := readString(raw, off)
			if !ok {
				return cachedEntry{}, errors.New("httpcache: truncated header value")
			}
			off = nextOff
			vals[i] = val
		}
		headers[name] = vals
	}
	bodyLen, nextOff, ok := readU32(raw, off)
	if !ok {
		return cachedEntry{}, errors.New("httpcache: truncated body length")
	}
	off = nextOff
	if uint64(bodyLen) != uint64(len(raw)-off) {
		return cachedEntry{}, errors.New("httpcache: invalid body length")
	}
	// Slice raw directly without copying: raw is freshly returned from cache.Client.Get
	// and writeCachedResponse never mutates Body.
	return cachedEntry{Status: status, Headers: headers, Body: raw[off:]}, nil
}

func readU32(raw []byte, off int) (uint32, int, bool) {
	if off+4 > len(raw) {
		return 0, off, false
	}
	return binary.BigEndian.Uint32(raw[off : off+4]), off + 4, true
}

func readString(raw []byte, off int) (string, int, bool) {
	n, off, ok := readU32(raw, off)
	if !ok || uint64(n) > uint64(len(raw)-off) {
		return "", off, false
	}
	return string(raw[off : off+int(n)]), off + int(n), true
}
