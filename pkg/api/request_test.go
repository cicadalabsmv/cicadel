package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type createInput struct {
	Name  string `json:"name" api:"required,min=2,max=8"`
	Email string `json:"email" api:"required,email"`
	Age   int    `json:"age" api:"min=18,max=120"`
}

func jsonRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	return r
}

func TestDecodeRequestBoundaries(t *testing.T) {
	valid := `{"name":"Ada","email":"ada@example.test","age":32}`
	v, err := DecodeRequest[createInput](jsonRequest(valid), int64(len(valid)))
	if err != nil || v.Age != 32 {
		t.Fatalf("valid input: %+v %v", v, err)
	}
	for _, tc := range []struct {
		body   string
		limit  int64
		status int
		code   string
	}{
		{valid, 10, 413, "payload_too_large"},
		{`{"name":"Ada","email":"ada@example.test","age":32,"secret":1}`, 1024, 400, "invalid_json"},
		{`{"name":"Ada"} {}`, 1024, 400, "invalid_json"},
		{`null`, 1024, 400, "invalid_json"},
		{`{"name":"A","email":"not-email","age":12}`, 1024, 422, "validation_error"},
	} {
		_, err := DecodeRequest[createInput](jsonRequest(tc.body), tc.limit)
		var re *RequestError
		if !errors.As(err, &re) || re.Status != tc.status || re.Code != tc.code {
			t.Errorf("%s: %v", tc.body, err)
		}
	}
	r := jsonRequest(valid)
	r.Header.Set("Content-Type", "text/plain")
	_, err = DecodeRequest[createInput](r, 1024)
	var re *RequestError
	if !errors.As(err, &re) || re.Status != 415 {
		t.Fatalf("content type: %v", err)
	}
}

func TestBindParametersAndErrorEnvelope(t *testing.T) {
	type params struct {
		ID    int64 `path:"id" api:"required,min=1"`
		Limit int   `query:"limit" api:"min=1,max=100"`
	}
	r := httptest.NewRequest("GET", "/items/7?limit=25", nil)
	r.SetPathValue("id", "7")
	p, err := BindPath[params](r)
	if err != nil || p.ID != 7 {
		t.Fatalf("path: %+v %v", p, err)
	}
	p, err = BindQuery[params](r)
	if err != nil || p.Limit != 25 {
		t.Fatalf("query: %+v %v", p, err)
	}
	for _, raw := range []string{"?limit=0", "?limit=101", "?limit=NaN", "?limit=1&limit=2"} {
		r := httptest.NewRequest("GET", "/items/7"+raw, nil)
		_, err := BindQuery[params](r)
		var re *RequestError
		if !errors.As(err, &re) || re.Status != 400 || re.Fields["limit"] == "" {
			t.Errorf("%s: %v", raw, err)
		}
	}
	w := httptest.NewRecorder()
	if err := WriteError(w, &RequestError{Status: 400, Code: "invalid_parameters", Message: "Invalid parameters", Fields: map[string]string{"limit": "bad"}}); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"invalid_parameters"`) || !strings.Contains(w.Body.String(), `"limit":"bad"`) {
		t.Fatal(w)
	}
}

func BenchmarkAPIRequestHotPaths(b *testing.B) {
	type payload struct {
		Email string `json:"email" api:"required,email"`
		Slug  string `json:"slug" api:"required,pattern=^[a-z0-9-]+$,min=3,max=40"`
		Role  string `json:"role" api:"oneof=member|admin"`
	}
	b.Run("ValidateCachedPattern", func(b *testing.B) {
		p := payload{Email: "user@example.com", Slug: "hello-world", Role: "member"}
		for range b.N {
			if err := Validate(p); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("BindQuery5Fields", func(b *testing.B) {
		type queryDTO struct {
			A string `query:"a" api:"min=1"`
			B int    `query:"b" api:"min=1,max=100"`
			C bool   `query:"c"`
			D string `query:"d"`
			E int64  `query:"e"`
		}
		req := httptest.NewRequest("GET", "/items?a=go&b=20&c=true&d=ok&e=99", nil)
		for range b.N {
			if _, err := BindQuery[queryDTO](req); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("DecodeLimited", func(b *testing.B) {
		body := `{"email":"user@example.com","slug":"hello-world","role":"member"}`
		for range b.N {
			var p payload
			req := httptest.NewRequest("POST", "/items", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if err := DecodeLimited(req, &p, MaxBodyBytes); err != nil {
				b.Fatal(err)
			}
		}
	})
}
