package security

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"
)

func csrfMultipart(tb testing.TB, padding int) ([]byte, string, string) {
	tb.Helper()
	var data bytes.Buffer
	m := multipart.NewWriter(&data)
	if err := m.WriteField("note", strings.Repeat("n", padding)); err != nil {
		tb.Fatal(err)
	}
	token := strings.Repeat("a", 64)
	if err := m.WriteField("csrf_token", token); err != nil {
		tb.Fatal(err)
	}
	part, err := m.CreateFormFile("doc", "test.txt")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := part.Write(bytes.Repeat([]byte("x"), MultipartCSRFWindow)); err != nil {
		tb.Fatal(err)
	}
	if err := m.Close(); err != nil {
		tb.Fatal(err)
	}
	return data.Bytes(), m.FormDataContentType(), token
}

func BenchmarkMultipartCSRFPeek(b *testing.B) {
	for _, tc := range []struct {
		name    string
		padding int
	}{{"initial4KiB", 0}, {"expanded64KiB", 8 << 10}} {
		b.Run(tc.name, func(b *testing.B) {
			data, contentType, token := csrfMultipart(b, tc.padding)
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				w := httptest.NewRecorder()
				req := &http.Request{ContentLength: int64(len(data)), Header: http.Header{"Content-Type": {contentType}}}
				for pb.Next() {
					req.Body = io.NopCloser(bytes.NewReader(data))
					r := bodylimit.Apply(w, req, MultipartCSRFWindow)
					if got, err := formToken(r); err != nil || got != token {
						b.Errorf("token mismatch: %v", err)
						return
					}
					_ = r.Body.Close()
				}
			})
		})
	}
}

func TestMultipartCSRFPeekIsolation(t *testing.T) {
	for _, applied := range []bool{false, true} {
		data, contentType, token := csrfMultipart(t, 8<<10)
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", bytes.NewReader(data))
		r.Header.Set("Content-Type", contentType)
		if applied {
			r = bodylimit.Apply(w, r, MultipartCSRFWindow)
		}
		for range 2 {
			if got, err := formToken(r); err != nil || got != token {
				t.Fatalf("applied=%v: token mismatch: %v", applied, err)
			}
			head, err := bodylimit.Peek(r, MultipartCSRFWindow)
			if err != nil || !bytes.Equal(head, data[:MultipartCSRFWindow]) {
				t.Fatalf("applied=%v: prefix changed: %v", applied, err)
			}
			clear(head)
		}
		if err := bodylimit.Set(w, r, int64(len(data))); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("applied=%v: replay mismatch: %v", applied, err)
		}
	}
}
