package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Discard the body so recorder growth and copying don't dominate large lists.
type representationWriter struct{ header http.Header }

func (w representationWriter) Header() http.Header       { return w.header }
func (representationWriter) WriteHeader(int)             {}
func (representationWriter) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkWriteRepresentation(b *testing.B) {
	type item[T any] struct {
		ID      int    `json:"id"`
		Body    string `json:"body"`
		Created T      `json:"created"`
		Updated T      `json:"updated"`
	}
	now := UTC(time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("east", 3600)))
	items := make([]item[time.Time], 100)
	fast := make([]item[UTCTime], len(items))
	for i := range items {
		items[i] = item[time.Time]{i + 1, strings.Repeat("abcdefghij", 20), now, now.Add(time.Hour)}
		fast[i] = item[UTCTime]{items[i].ID, items[i].Body, UTCTime(items[i].Created), UTCTime(items[i].Updated)}
	}
	for _, tc := range []struct {
		name  string
		value any
		opts  WriteOptions
	}{
		{"Detail", items[0], WriteOptions{}},
		{"List20", items[:20], WriteOptions{}},
		{"List100", items, WriteOptions{}},
		{"Detail/OmitETag", items[0], WriteOptions{OmitETag: true}},
		{"List20/OmitETag", items[:20], WriteOptions{OmitETag: true}},
		{"List100/OmitETag", items, WriteOptions{OmitETag: true}},
		{"List100/UTCTime", fast, WriteOptions{}},
		{"List100/UTCTime/OmitETag", fast, WriteOptions{OmitETag: true}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			w := &representationWriter{make(http.Header)}
			for b.Loop() {
				clear(w.header)
				if err := writeRepresentation(w, r, http.StatusOK, tc.value, tc.opts, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
