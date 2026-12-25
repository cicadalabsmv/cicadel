package apptest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func (r *Response) Status(t testing.TB, want int) *Response {
	t.Helper()
	if r.HTTP.StatusCode != want {
		t.Errorf("%s %s: status = %d, want %d; body: %s", r.HTTP.Request.Method, r.HTTP.Request.URL.Path, r.HTTP.StatusCode, want, excerpt(r.Body))
	}
	return r
}
func (r *Response) Header(t testing.TB, key, want string) *Response {
	t.Helper()
	if got := r.HTTP.Header.Get(key); got != want {
		t.Errorf("response header %s = %q, want %q", key, got, want)
	}
	return r
}
func (r *Response) Contains(t testing.TB, want string) *Response {
	t.Helper()
	if !bytes.Contains(r.Body, []byte(want)) {
		t.Errorf("response body does not contain %q; body: %s", want, excerpt(r.Body))
	}
	return r
}
func (r *Response) NotContains(t testing.TB, unwanted string) *Response {
	t.Helper()
	if bytes.Contains(r.Body, []byte(unwanted)) {
		t.Errorf("response body unexpectedly contains %q; body: %s", unwanted, excerpt(r.Body))
	}
	return r
}
func (r *Response) HeaderContains(t testing.TB, key, substr string) *Response {
	t.Helper()
	got := strings.Join(r.HTTP.Header.Values(key), ", ")
	if !strings.Contains(got, substr) {
		t.Errorf("response header %s = %q, want substring %q", key, got, substr)
	}
	return r
}
func (r *Response) NoHeader(t testing.TB, key string) *Response {
	t.Helper()
	if values := r.HTTP.Header.Values(key); len(values) > 0 {
		t.Errorf("response header %s unexpectedly set to %q", key, strings.Join(values, ", "))
	}
	return r
}
func (r *Response) Cookie(name string) (*http.Cookie, bool) {
	for _, ck := range r.HTTP.Cookies() {
		if ck.Name == name {
			return ck, true
		}
	}
	return nil, false
}
func (r *Response) Redirect(t testing.TB, status int, location string) *Response {
	t.Helper()
	if status < 300 || status > 399 {
		t.Fatalf("redirect assertion requires a 3xx status, got %d", status)
	}
	return r.Status(t, status).Header(t, "Location", location)
}

// JSON compares JSON values independent of whitespace and object key order.
// Numbers are kept exact, including integers larger than float64's precision.
// Expected is a JSON document, not a Go string to marshal. Arrays remain ordered.
func (r *Response) JSON(t testing.TB, expected string) *Response {
	t.Helper()
	want, err := decodeJSON([]byte(expected))
	if err != nil {
		t.Fatalf("invalid expected JSON: %v", err)
	}
	got, err := decodeJSON(r.Body)
	if err != nil {
		t.Errorf("response is not one JSON value: %v; body: %s", err, excerpt(r.Body))
		return r
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("response JSON mismatch\n got: %s\nwant: %s", excerpt(r.Body), excerpt([]byte(expected)))
	}
	return r
}

// DecodeJSON decodes exactly one JSON value into dst, for typed assertions.
func (r *Response) DecodeJSON(t testing.TB, dst any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(r.Body))
	d.UseNumber()
	if err := d.Decode(dst); err != nil {
		t.Fatalf("decode response JSON: %v", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		t.Fatalf("response has trailing JSON content: %v", err)
	}
}
func decodeJSON(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("trailing content after JSON value")
	}
	return v, nil
}
func excerpt(body []byte) string {
	if len(body) > 2048 {
		return string(body[:2048]) + "… (truncated)"
	}
	return string(body)
}
