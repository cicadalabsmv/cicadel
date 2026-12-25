package redirects

import (
	"bufio"
	"bytes"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/response"
)

const (
	max404BufferBytes     = 1 << 20 // 1 MiB cap for replaying unmatched 404 bodies
	maxPooled404BufferCap = 64 << 10
)

var notFoundInterceptorPool = sync.Pool{
	New: func() any {
		return &notFoundInterceptor{hdr: make(http.Header, 8)}
	},
}

// Middleware intercepts 404 Not Found responses to GET and HEAD requests and
// applies any matching active redirect or 410 Gone rule. Non-404 responses and
// non-GET/HEAD requests stream directly through without buffering.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		iw := notFoundInterceptorPool.Get().(*notFoundInterceptor)
		iw.ResponseWriter = w
		iw.wrote = false
		iw.passThrough = false
		iw.intercepted = false
		iw.body.Reset()
		defer func() {
			iw.ResponseWriter = nil
			if len(iw.hdr) > 0 {
				clear(iw.hdr)
			}
			if iw.body.Cap() > maxPooled404BufferCap {
				iw.body = bytes.Buffer{}
			} else {
				iw.body.Reset()
			}
			notFoundInterceptorPool.Put(iw)
		}()
		next.ServeHTTP(iw, r)
		if !iw.wrote {
			moveHeaders(w, iw.hdr)
			return
		}
		if !iw.intercepted {
			return
		}
		redir, found, err := s.Resolve(r.Context(), r.URL.Path)
		if err != nil {
			slog.ErrorContext(r.Context(), "redirects: lookup failed on 404", "path", r.URL.Path, "error", err)
			iw.replay404()
			return
		}
		if !found {
			iw.replay404()
			return
		}
		if redir.StatusCode == http.StatusGone {
			writeGone(w, r)
			return
		}
		target := s.buildTarget(redir.NewPath, r.URL.RawQuery)
		http.Redirect(w, r, target, redir.StatusCode)
	})
}

func (s *Service) buildTarget(target, rawQuery string) string {
	if !s.preserveQuery || rawQuery == "" || strings.ContainsAny(rawQuery, "\r\n") {
		return target
	}
	base, frag, hasFrag := strings.Cut(target, "#")
	if strings.Contains(base, "?") {
		return target
	}
	out := base + "?" + rawQuery
	if hasFrag {
		out += "#" + frag
	}
	return out
}

func writeGone(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusGone)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(http.StatusText(http.StatusGone) + "\n"))
}

func copyHeaders(w http.ResponseWriter, src http.Header) {
	dst := w.Header()
	for k, vals := range src {
		switch http.CanonicalHeaderKey(k) {
		case "Vary":
			response.AddVary(w, vals...)
		case "Set-Cookie":
			for _, v := range vals {
				dst.Add("Set-Cookie", v)
			}
		default:
			dst[k] = append([]string(nil), vals...)
		}
	}
}

// moveHeaders merges src headers onto w without clobbering outer Vary or
// Set-Cookie values, then clears src.
func moveHeaders(w http.ResponseWriter, src http.Header) {
	copyHeaders(w, src)
	clear(src)
}

type notFoundInterceptor struct {
	http.ResponseWriter
	hdr         http.Header
	wrote       bool
	passThrough bool
	intercepted bool
	body        bytes.Buffer
}

func (i *notFoundInterceptor) Header() http.Header {
	if i.passThrough {
		return i.ResponseWriter.Header()
	}
	return i.hdr
}

func (i *notFoundInterceptor) WriteHeader(code int) {
	if i.wrote {
		return
	}
	if code < 200 {
		copyHeaders(i.ResponseWriter, i.hdr)
		i.ResponseWriter.WriteHeader(code)
		return
	}
	i.wrote = true
	if code == http.StatusNotFound {
		i.intercepted = true
		return
	}
	i.passThrough = true
	moveHeaders(i.ResponseWriter, i.hdr)
	i.ResponseWriter.WriteHeader(code)
}

func (i *notFoundInterceptor) Write(b []byte) (int, error) {
	if !i.wrote {
		if i.hdr.Get("Content-Type") == "" {
			i.hdr.Set("Content-Type", http.DetectContentType(b))
		}
		i.WriteHeader(http.StatusOK)
	}
	if i.intercepted {
		if i.body.Len()+len(b) > max404BufferBytes {
			// Exceeded 404 replay buffer cap: commit original 404 immediately.
			i.intercepted = false
			i.passThrough = true
			moveHeaders(i.ResponseWriter, i.hdr)
			i.ResponseWriter.WriteHeader(http.StatusNotFound)
			if i.body.Len() > 0 {
				if _, err := i.ResponseWriter.Write(i.body.Bytes()); err != nil {
					return 0, err
				}
				i.body.Reset()
			}
			return i.ResponseWriter.Write(b)
		}
		return i.body.Write(b)
	}
	return i.ResponseWriter.Write(b)
}

func (i *notFoundInterceptor) replay404() {
	moveHeaders(i.ResponseWriter, i.hdr)
	i.ResponseWriter.WriteHeader(http.StatusNotFound)
	if i.body.Len() > 0 {
		_, _ = i.ResponseWriter.Write(i.body.Bytes())
	}
}

// Flush forwards flushes directly for non-404 responses, preserving streaming.
func (i *notFoundInterceptor) Flush() {
	if !i.wrote {
		i.WriteHeader(http.StatusOK)
	}
	if i.intercepted {
		return
	}
	_ = http.NewResponseController(i.ResponseWriter).Flush()
}

// Hijack hands the underlying connection through when hijacked.
func (i *notFoundInterceptor) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(i.ResponseWriter).Hijack()
	if err == nil {
		i.wrote = true
		i.passThrough = true
		i.intercepted = false
	}
	return conn, rw, err
}

// Unwrap exposes the underlying ResponseWriter to http.ResponseController.
func (i *notFoundInterceptor) Unwrap() http.ResponseWriter {
	return i.ResponseWriter
}
