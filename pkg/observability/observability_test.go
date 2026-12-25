package observability

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequestHook(t *testing.T) {
	var event Event
	h := Middleware(slog.New(slog.NewTextHandler(io.Discard, nil)), func(ctx context.Context, e Event) {
		event = e
		if RequestID(ctx) != e.RequestID {
			t.Error("missing context request ID")
		}
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if RequestID(r.Context()) == "" {
			t.Error("missing ID")
		}
		w.WriteHeader(201)
		w.Write([]byte("ok"))
	}))
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Request-ID", "untrusted")
	h.ServeHTTP(w, r)
	if event.Status != 201 || event.Bytes != 2 || len(event.RequestID) != 32 || event.RequestID != w.Header().Get("X-Request-ID") {
		t.Fatalf("%+v", event)
	}
}
