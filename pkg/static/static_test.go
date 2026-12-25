package static

import (
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestAssets(t *testing.T) {
	h := Handler(fstest.MapFS{"app/site.css": {Data: []byte("body{}")}, ".env": {Data: []byte("secret")}})
	for path, want := range map[string]int{"/app/site.css": 200, "/app/": 404, "/.env": 404, "/../.env": 404} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s %d", path, w.Code)
		}
	}
}
