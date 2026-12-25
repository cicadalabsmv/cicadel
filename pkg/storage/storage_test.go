package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocal(t *testing.T) {
	s, e := NewLocal(t.TempDir(), 5)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	ctx := context.Background()
	if e = s.Put(ctx, "a.txt", strings.NewReader("hello")); e != nil {
		t.Fatal(e)
	}
	if e = s.Put(ctx, "a.txt", strings.NewReader("too long")); e == nil {
		t.Fatal("oversize accepted")
	}
	f, e := s.Open(ctx, "a.txt")
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "hello" {
		t.Fatal("failed replacement damaged object")
	}
	if e = s.Put(ctx, "../secret", strings.NewReader("x")); e == nil {
		t.Fatal("path traversal accepted")
	}
}
func TestHTTP(t *testing.T) {
	var stored string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PUT":
			b, _ := io.ReadAll(r.Body)
			stored = string(b)
		case "GET":
			io.WriteString(w, stored)
		case "DELETE":
			stored = ""
		}
	}))
	defer server.Close()
	s := HTTP{server.Client(), func(_ context.Context, method, key string) (string, error) { return server.URL + "/" + key, nil }, 10}
	ctx := context.Background()
	if e := s.Put(ctx, "file", strings.NewReader("hello")); e != nil {
		t.Fatal(e)
	}
	f, e := s.Open(ctx, "file")
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "hello" {
		t.Fatal(string(b))
	}
	if e = s.Delete(ctx, "file"); e != nil {
		t.Fatal(e)
	}
}

func TestValidateKey(t *testing.T) {
	for _, key := range []string{"a", "a.txt", "avatars/2026/11/a1b2.png", "docs/report final.pdf", "média/ünï.png", strings.Repeat("a", 255)} {
		if e := ValidateKey(key); e != nil {
			t.Errorf("%q rejected: %v", key, e)
		}
	}
	for _, key := range []string{"", "/a", "a/", "a//b", "..", "a/../b", "./a", "a/.", ".hidden", "a/.upload-x", "a\\b", "C:x", "a\x00b", "a\nb", "a\x7fb", " a", "a /b", "a?b", "a#b", "a%2Fb", "\xff", strings.Repeat("a", 256), strings.Repeat("a/", 512) + "a"} {
		if ValidateKey(key) == nil {
			t.Errorf("%q accepted", key)
		}
	}
}
func TestLocalNestedKeysAndURL(t *testing.T) {
	dir := t.TempDir()
	s, e := NewLocal(dir, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	ctx := context.Background()
	if e = s.Put(ctx, "avatars/2026/a b.png", strings.NewReader("img")); e != nil {
		t.Fatal(e)
	}
	f, e := s.Open(ctx, "avatars/2026/a b.png")
	if e != nil {
		t.Fatal(e)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "img" {
		t.Fatal(string(b))
	}
	if _, e = s.Open(ctx, "avatars/2026"); !errors.Is(e, fs.ErrNotExist) {
		t.Fatalf("directory opened as object: %v", e)
	}
	if e = s.Delete(ctx, "avatars"); !errors.Is(e, fs.ErrNotExist) {
		t.Fatalf("directory deleted as object: %v", e)
	}
	if _, e = URL(ctx, s, "avatars/2026/a b.png", URLOptions{}); !errors.Is(e, ErrNoURL) {
		t.Fatal(e)
	}
	s.BaseURL = "/media/"
	if u, e := URL(ctx, s, "avatars/2026/a b.png", URLOptions{}); e != nil || u != "/media/avatars/2026/a%20b.png" {
		t.Fatal(u, e)
	}
	if _, e = s.URL(ctx, "../x", URLOptions{}); e == nil {
		t.Fatal("invalid key addressed")
	}
	if _, e = URL(ctx, HTTP{}, "a", URLOptions{}); !errors.Is(e, ErrNoURL) {
		t.Fatal(e)
	}
	if e = s.Delete(ctx, "avatars/2026/a b.png"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Open(ctx, "avatars/2026/a b.png"); !errors.Is(e, fs.ErrNotExist) {
		t.Fatal(e)
	}
}
