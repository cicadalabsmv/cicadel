package bodylimit_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"
)

func BenchmarkApplyRead(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{{"64KiB", 64 << 10}, {"1MiB", 1 << 20}, {"10MiB", 10 << 20}} {
		b.Run(tc.name, func(b *testing.B) {
			data := bytes.Repeat([]byte("x"), tc.size)
			buf := make([]byte, 4<<10)
			w := httptest.NewRecorder()
			req := &http.Request{ContentLength: int64(len(data))}
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				req.Body = io.NopCloser(bytes.NewReader(data))
				r := bodylimit.Apply(w, req, req.ContentLength)
				total := 0
				for {
					n, err := r.Body.Read(buf)
					total += n
					if err != nil {
						if err != io.EOF || total != len(data) {
							b.Fatalf("read %d bytes: %v", total, err)
						}
						break
					}
				}
				if err := r.Body.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkPeekMultipart64KiB(b *testing.B) {
	const size = 64 << 10
	const start = "--test\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n"
	const end = "\r\n--test--\r\n"
	data := []byte(start + strings.Repeat("x", size-len(start)-len(end)) + end)
	for _, mode := range []string{"Peek", "PeekReader"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				w := httptest.NewRecorder()
				req := &http.Request{ContentLength: size}
				for pb.Next() {
					req.Body = io.NopCloser(bytes.NewReader(data))
					r := bodylimit.Apply(w, req, size)
					if mode == "Peek" {
						if head, err := bodylimit.Peek(r, size); err != nil || len(head) != size {
							b.Errorf("peeked %d bytes: %v", len(head), err)
							return
						}
					} else if head, err := bodylimit.PeekReader(r, size); err != nil || head.Len() != size {
						b.Errorf("invalid prefix reader: %v", err)
						return
					}
					_ = r.Body.Close()
				}
			})
		})
	}
}
