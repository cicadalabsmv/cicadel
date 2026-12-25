package response

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func BenchmarkETag(b *testing.B) {
	for _, size := range []int{300, 6000, 30000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			data := make([]byte, size)
			b.SetBytes(int64(size))
			for b.Loop() {
				ETag(data)
			}
		})
	}
}

func BenchmarkCheckPreconditions(b *testing.B) {
	p := Preconditions{ETag: ETag([]byte("current"))}
	for _, tc := range []struct {
		name string
		tags []string
	}{
		{"Absent", nil},
		{"Match", []string{p.ETag}},
		{"Repeated", []string{`"other"`, " ", p.ETag}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Accept", "application/json")
			for _, tag := range tc.tags {
				r.Header.Add("If-None-Match", tag)
			}
			w := httptest.NewRecorder()
			for b.Loop() {
				clear(w.Header())
				CheckPreconditions(w, r, p)
			}
		})
	}
}
