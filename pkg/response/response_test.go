package response

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRedirect(t *testing.T) {
	for _, target := range []string{"https://evil.test", "//evil.test", "/\\evil.test", "/\r\nX-Evil: yes"} {
		w := httptest.NewRecorder()
		if e := Redirect(w, httptest.NewRequest("GET", "/", nil), target); e == nil {
			t.Fatalf("accepted %q", target)
		}
	}
	w := httptest.NewRecorder()
	if e := Redirect(w, httptest.NewRequest("GET", "/", nil), "/articles/1?q=x"); e != nil || w.Code != 303 {
		t.Fatal(e, w.Code)
	}
}
func TestEncodingBeforeHeaders(t *testing.T) {
	w := httptest.NewRecorder()
	if e := JSON(w, 200, make(chan int)); e == nil {
		t.Fatal("invalid JSON succeeded")
	}
	if w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
		t.Fatal("partial response escaped")
	}
}

func TestLocalPath(t *testing.T) {
	for _, bad := range []string{"", "notes", "https://evil.test", "//evil.test", "/\\evil.test", "/\t/evil.test", "/\n/evil.test", "/ /x", "/\x7f", "/ /evil", "javascript:alert(1)", "/a b"} {
		if LocalPath(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, good := range []string{"/", "/notes/1?tab=history&x=%2F", "/a#frag", "/dv/%DE%86"} {
		if !LocalPath(good) {
			t.Fatalf("rejected %q", good)
		}
	}
	w := httptest.NewRecorder()
	if Redirect(w, httptest.NewRequest("GET", "/", nil), "/\t/evil.test") == nil {
		t.Fatal("redirect accepted a tab-prefixed target")
	}
}

func TestContentDisposition(t *testing.T) {
	for _, c := range []struct{ kind, name, want string }{
		{"attachment", "report.csv", `attachment; filename="report.csv"`},
		{"inline", "scan.pdf", `inline; filename="scan.pdf"`},
		{"form-data", "a.txt", `attachment; filename="a.txt"`},
		{"attachment", "../../etc/passwd", `attachment; filename="passwd"`},
		{"attachment", `C:\Users\x\notes.txt`, `attachment; filename="notes.txt"`},
		{"attachment", "a\r\nSet-Cookie: x=1.txt", `attachment; filename="aSet-Cookie: x=1.txt"`},
		{"attachment", `say "hi"\`, `attachment; filename="download"`},
		{"attachment", `say "hi".txt`, `attachment; filename="say _hi_.txt"; filename*=UTF-8''say%20%22hi%22.txt`},
		{"attachment", "100%.txt", `attachment; filename="100_.txt"; filename*=UTF-8''100%25.txt`},
		{"attachment", "ދިވެހި.pdf", `attachment; filename="______.pdf"; filename*=UTF-8''%DE%8B%DE%A8%DE%88%DE%AC%DE%80%DE%A8.pdf`},
		{"attachment", "  ", `attachment; filename="download"`},
		{"attachment", "..", `attachment; filename="download"`},
		{"attachment", "a\xffb", `attachment; filename="a_b"`},
		{"attachment", "x\u2028y;z=1", `attachment; filename="xy;z=1"`},
	} {
		got := ContentDisposition(c.kind, c.name)
		if got != c.want {
			t.Errorf("%q: got %s want %s", c.name, got, c.want)
		}
		if strings.ContainsAny(got, "\r\n") {
			t.Errorf("%q: header contains a line break", c.name)
		}
		if _, params, err := mime.ParseMediaType(got); err != nil || params["filename"] == "" {
			t.Errorf("%q: %v %v", c.name, params, err)
		}
	}
	// Go's parser, like browsers, prefers filename* and recovers the exact name.
	_, params, _ := mime.ParseMediaType(ContentDisposition("attachment", "dir/ދިވެހި \"q\".pdf"))
	if params["filename"] != "ދިވެހި \"q\".pdf" {
		t.Fatal(params)
	}
}

func TestFileRangeAndConditional(t *testing.T) {
	mod := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	serve := func(name string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		File(w, r, name, mod, strings.NewReader("<html>0123456789"))
		return w
	}
	w := serve("data.bin", nil)
	h := w.Header()
	if w.Code != 200 || w.Body.String() != "<html>0123456789" || h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Disposition") != `attachment; filename="data.bin"` || h.Get("Accept-Ranges") != "bytes" || h.Get("Last-Modified") != "Fri, 02 Jan 2026 03:04:05 GMT" {
		t.Fatal(w.Code, h, w.Body.String())
	}
	if w = serve("x.csv", nil); !strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv") {
		t.Fatal(w.Header())
	}
	if w = serve("x", map[string]string{"Range": "bytes=6-8"}); w.Code != 206 || w.Body.String() != "012" || w.Header().Get("Content-Range") != "bytes 6-8/16" {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if w = serve("x", map[string]string{"Range": "bytes=99-"}); w.Code != 416 {
		t.Fatal(w.Code)
	}
	if w = serve("x", map[string]string{"If-Modified-Since": "Fri, 02 Jan 2026 03:04:05 GMT"}); w.Code != 304 || w.Body.Len() != 0 {
		t.Fatal(w.Code)
	}
	// ServeContent alone sniffs an extensionless name but still stops the
	// browser from sniffing again.
	rec := httptest.NewRecorder()
	ServeContent(rec, httptest.NewRequest("HEAD", "/", nil), "../x", time.Time{}, strings.NewReader("plain"))
	h = rec.Header()
	if rec.Code != 200 || rec.Body.Len() != 0 || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Last-Modified") != "" || h.Get("Content-Length") != "5" {
		t.Fatal(rec.Code, h)
	}
}

func TestInline(t *testing.T) {
	w := httptest.NewRecorder()
	Inline(w, "scan.pdf")
	if w.Header().Get("Content-Disposition") != `inline; filename="scan.pdf"` {
		t.Fatal(w.Header())
	}
}

type flushRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushRecorder) Flush() { f.flushes++; f.ResponseRecorder.Flush() }

type failingWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (f *failingWriter) Write([]byte) (int, error) { f.writes++; return 0, io.ErrClosedPipe }

func TestStream(t *testing.T) {
	f := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	f.Header().Set("Content-Length", "99")
	err := Stream(f, "text/plain; charset=utf-8", func(out io.Writer) error {
		for i := range 3 {
			if _, err := fmt.Fprintf(out, "line %d\n", i); err != nil {
				return err
			}
		}
		_, err := out.Write(nil)
		return err
	})
	h := f.Header()
	if err != nil || f.Code != 200 || f.Body.String() != "line 0\nline 1\nline 2\n" || f.flushes != 3 || h.Get("Content-Length") != "" || h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-cache" || h.Get("X-Accel-Buffering") != "no" {
		t.Fatal(err, f.Code, f.flushes, h, f.Body.String())
	}

	boom := errors.New("boom")
	w := httptest.NewRecorder()
	if err := Stream(w, "text/csv", func(io.Writer) error { return boom }); err != boom || w.Code != 500 || strings.Contains(w.Header().Get("Content-Type"), "csv") {
		t.Fatal(err, w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	if err := Stream(w, "text/csv", func(out io.Writer) error { _, _ = out.Write([]byte("a,b\n")); return boom }); err != boom || w.Code != 200 || w.Body.String() != "a,b\n" {
		t.Fatal(err, w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	if err := Stream(w, "text/plain", func(io.Writer) error { return nil }); err != nil || w.Code != 200 || w.Header().Get("Content-Type") != "text/plain" {
		t.Fatal(err, w.Code)
	}
	// A write error is reported, and later writes stop, even when the
	// callback ignores the error.
	bad := &failingWriter{ResponseRecorder: httptest.NewRecorder()}
	err = Stream(bad, "text/plain", func(out io.Writer) error {
		_, _ = out.Write([]byte("x"))
		_, _ = out.Write([]byte("y"))
		return nil
	})
	if err != io.ErrClosedPipe || bad.writes != 1 {
		t.Fatal(err, bad.writes)
	}
}
