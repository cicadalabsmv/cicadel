package urls

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDB12CompositeIdentityRoute(t *testing.T) {
	router, err := New(Path("GET", "/tenants/{tenant}/records/{code}", "record", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.PathValue("tenant") + ":" + r.PathValue("code")))
	}))
	if err != nil {
		t.Fatal(err)
	}
	path, err := router.Reverse("record", map[string]string{"tenant": "7", "code": "A B"})
	if err != nil || path != "/tenants/7/records/A%20B" {
		t.Fatalf("reverse %q %v", path, err)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	if w.Code != 200 || w.Body.String() != "7:A B" {
		t.Fatalf("route %d %q", w.Code, w.Body.String())
	}
}
