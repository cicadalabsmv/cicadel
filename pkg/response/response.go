// Package response writes buffered responses so encoding errors cannot leak
// partial output, and serves downloads and streamed bodies safely.
package response

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

var jsonBufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func JSON(w http.ResponseWriter, status int, v any) error {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() > maxPooledBufCap {
			return
		}
		buf.Reset()
		jsonBufPool.Put(buf)
	}()
	if e := json.NewEncoder(buf).Encode(v); e != nil {
		return e
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, e := w.Write(buf.Bytes())
	return e
}
func HTML(w http.ResponseWriter, status int, b []byte) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, e := w.Write(b)
	return e
}
func Error(w http.ResponseWriter, status int) { http.Error(w, http.StatusText(status), status) }

// LocalPath reports whether target is a local absolute path such as
// "/articles/1?page=2": it must start with a single "/", contain no
// backslash, whitespace or control character, and carry no scheme or host.
// Browsers strip tabs and newlines from URLs, so "/\t/evil.test" would
// otherwise become the protocol-relative "//evil.test". Use it to validate
// redirect targets that come from the request, such as ?next=.
func LocalPath(target string) bool {
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return false
	}
	if !validRedirectText(target) {
		return false
	}
	u, e := url.Parse(target)
	return e == nil && !u.IsAbs() && u.Host == "" && u.User == nil
}

func validRedirectText(target string) bool {
	if !utf8.ValidString(target) {
		return false
	}
	for _, c := range target {
		if c == '\\' || unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// Redirect permits only local absolute paths (see LocalPath), preventing open
// redirects.
func Redirect(w http.ResponseWriter, r *http.Request, target string) error {
	if !LocalPath(target) {
		return fmt.Errorf("redirect must be a local absolute path")
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
	return nil
}

// ContentDisposition returns a Content-Disposition header value for
// disposition ("attachment" or "inline"; anything else becomes "attachment")
// and filename, following RFC 6266. The name is reduced to its last path
// element, control characters and Unicode line separators are removed, and an
// empty result becomes "download". The quoted filename parameter is an ASCII
// fallback in which non-ASCII characters, quotes, backslashes and percent
// signs become "_". When that differs from the name, a filename* parameter
// (RFC 5987: UTF-8, percent-encoded) carries the exact name.
func ContentDisposition(disposition, filename string) string {
	if disposition != "inline" {
		disposition = "attachment"
	}
	name := cleanFilename(filename)
	fallback := strings.Map(func(c rune) rune {
		if c >= 0x80 || c == '"' || c == '\\' || c == '%' {
			return '_'
		}
		return c
	}, name)
	v := disposition + `; filename="` + fallback + `"`
	if fallback != name {
		v += "; filename*=UTF-8''" + encodeExtValue(name)
	}
	return v
}

func cleanFilename(filename string) string {
	filename = strings.ToValidUTF8(filename, "_")
	if i := strings.LastIndexAny(filename, `/\`); i >= 0 {
		filename = filename[i+1:]
	}
	filename = strings.TrimSpace(strings.Map(func(c rune) rune {
		if c < ' ' || c == 0x7f || (c >= 0x80 && c < 0xa0) || c == 0x2028 || c == 0x2029 {
			return -1
		}
		return c
	}, filename))
	if filename == "" || filename == "." || filename == ".." {
		return "download"
	}
	return filename
}

// encodeExtValue percent-encodes every byte outside RFC 5987 attr-char.
func encodeExtValue(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// Attachment tells the browser to save the response as filename. See
// ContentDisposition for how the name is made safe.
func Attachment(w http.ResponseWriter, filename string) {
	w.Header().Set("Content-Disposition", ContentDisposition("attachment", filename))
}

// Inline tells the browser to display the response and to use filename if
// the user saves it. Use it only for types the browser displays safely, such
// as PDF or raster images; never for user-uploaded HTML or SVG.
func Inline(w http.ResponseWriter, filename string) {
	w.Header().Set("Content-Disposition", ContentDisposition("inline", filename))
}

// ServeContent serves content through http.ServeContent, so Range,
// If-Modified-Since, If-None-Match, If-Range and HEAD requests work, and sets
// X-Content-Type-Options: nosniff. Set Content-Type (and ETag) before calling
// it; otherwise the type comes from name's extension or, failing that, from
// sniffing the first 512 bytes. A zero modtime sends no Last-Modified header.
func ServeContent(w http.ResponseWriter, r *http.Request, name string, modtime time.Time, content io.ReadSeeker) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, cleanFilename(name), modtime, content)
}

// File serves content as a download named filename: Attachment plus
// ServeContent. An unset Content-Type comes from filename's extension and
// otherwise is application/octet-stream; it is never sniffed.
func File(w http.ResponseWriter, r *http.Request, filename string, modtime time.Time, content io.ReadSeeker) {
	Attachment(w, filename)
	if w.Header().Get("Content-Type") == "" {
		t := mime.TypeByExtension(filepath.Ext(cleanFilename(filename)))
		if t == "" {
			t = "application/octet-stream"
		}
		w.Header().Set("Content-Type", t)
	}
	ServeContent(w, r, filename, modtime, content)
}

// Stream sends a 200 response of contentType whose body write produces
// incrementally. Every Write is flushed so each chunk reaches the client at
// once; wrap the writer in a bufio.Writer to batch small writes. Headers are
// sent on the first non-empty Write, so if write fails before producing any
// bytes, Stream answers 500 Internal Server Error and returns the error.
// After the first byte the status cannot change: Stream returns the error and
// the caller logs it or calls panic(http.ErrAbortHandler) so the client sees
// a truncated response rather than a complete one.
//
// Stream also sets X-Content-Type-Options: nosniff, Cache-Control: no-cache
// and X-Accel-Buffering: no (which stops nginx buffering the body). Streams
// that outlive the server's write timeout must extend it with
// http.NewResponseController(w).SetWriteDeadline, and write should stop when
// the request context is done.
func Stream(w http.ResponseWriter, contentType string, write func(io.Writer) error) error {
	if strings.ContainsAny(contentType, "\r\n\x00") {
		return fmt.Errorf("response: invalid stream content type")
	}
	s := &streamWriter{w: w, rc: http.NewResponseController(w), contentType: contentType}
	err := write(s)
	if err == nil {
		err = s.err
	}
	if err != nil {
		if !s.started {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
		return err
	}
	if !s.started {
		s.start()
	}
	return nil
}

type streamWriter struct {
	w           http.ResponseWriter
	rc          *http.ResponseController
	contentType string
	started     bool
	err         error
}

func (s *streamWriter) start() {
	s.started = true
	h := s.w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", s.contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
}

func (s *streamWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if !s.started {
		s.start()
	}
	n, err := s.w.Write(p)
	if err == nil {
		if err = s.rc.Flush(); errors.Is(err, http.ErrNotSupported) {
			err = nil
		}
	}
	s.err = err
	return n, err
}
