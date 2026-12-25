package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeAndPagination(t *testing.T) {
	for body, want := range map[string]bool{`{"name":"ok"}`: true, `{"extra":1}`: false, `{} {}`: false} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		var data struct{ Name string }
		if e := Decode(r, &data); (e == nil) != want {
			t.Fatalf("%s %v", body, e)
		}
	}
	if _, e := Pagination(httptest.NewRequest("GET", "/?limit=100000", nil)); e == nil {
		t.Fatal("unbounded page")
	}
}
