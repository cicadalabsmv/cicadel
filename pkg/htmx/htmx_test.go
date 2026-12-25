package htmx

import (
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRepresentations(t *testing.T) {
	for _, kind := range []string{"", "partial", "full"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("HX-Request", "true")
		r.Header.Set("HX-Request-Type", kind)
		w := httptest.NewRecorder()
		if err := HTML(w, r, 422, ui.Text("page"), ui.Text("fragment")); err != nil {
			t.Fatal(err)
		}
		want := "page"
		if kind == "partial" {
			want = "fragment"
		}
		if w.Code != 422 || w.Body.String() != want || len(w.Header().Values("Vary")) != 3 {
			t.Fatal(w)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Request-Type", "partial")
	r.Header.Set("HX-History-Restore-Request", "true")
	if IsPartial(r) {
		t.Fatal("history needs full page")
	}
}
func TestAsset(t *testing.T) {
	for _, path := range []string{ScriptPath, "/_cicadel/htmx/", "/assets/LICENSE"} {
		w := httptest.NewRecorder()
		Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if path == ScriptPath {
			if w.Code != 200 || !strings.Contains(w.Body.String(), "4.0.0") || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
				t.Fatal(w.Code, w.Header())
			}
		} else if w.Code != 404 {
			t.Fatal(w.Code)
		}
	}
}
