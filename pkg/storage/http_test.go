package storage

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPDefaultTransportUsesTLS13WithoutMutatingGlobal(t *testing.T) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport is %T, want *http.Transport", http.DefaultTransport)
	}
	origTLS := base.TLSClientConfig
	var origMin uint16
	if origTLS != nil {
		origMin = origTLS.MinVersion
	}

	tr := defaultHTTPTransport()
	if tr == base {
		t.Fatal("defaultHTTPTransport returned http.DefaultTransport directly")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS13 {
		t.Fatalf("defaultHTTPTransport MinVersion = %v, want TLS 1.3", tr.TLSClientConfig)
	}
	if base.TLSClientConfig == tr.TLSClientConfig {
		t.Fatal("defaultHTTPTransport shares TLSClientConfig with http.DefaultTransport")
	}
	if base.TLSClientConfig != nil && base.TLSClientConfig.MinVersion != origMin {
		t.Fatalf("http.DefaultTransport.TLSClientConfig.MinVersion mutated to %#x", base.TLSClientConfig.MinVersion)
	}

	// Verify an HTTP store with Client.Transport == nil offers only TLS 1.3
	// and rejects a TLS 1.2-only server.
	var (
		mu       sync.Mutex
		versions []uint16
	)
	tls12Server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	tls12Server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
		GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
			mu.Lock()
			versions = append([]uint16(nil), chi.SupportedVersions...)
			mu.Unlock()
			return nil, nil
		},
	}
	tls12Server.StartTLS()
	defer tls12Server.Close()

	store := HTTP{
		Client: &http.Client{Timeout: 5 * time.Second},
		URL: func(_ context.Context, _, key string) (string, error) {
			return tls12Server.URL + "/" + key, nil
		},
		MaxBytes: 64,
	}
	if err := store.Put(context.Background(), "a.txt", strings.NewReader("hello")); err == nil {
		t.Fatal("TLS 1.2-only server accepted by default HTTP transport")
	}
	mu.Lock()
	gotVersions := append([]uint16(nil), versions...)
	mu.Unlock()
	if !slices.Contains(gotVersions, tls.VersionTLS13) || slices.Contains(gotVersions, tls.VersionTLS12) {
		t.Fatalf("client offered TLS versions %#x, want TLS 1.3 only", gotVersions)
	}
}

func TestHTTPPreservesCallerTransport(t *testing.T) {
	var called bool
	custom := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     make(http.Header),
		}, nil
	})
	store := HTTP{
		Client: &http.Client{Timeout: 5 * time.Second, Transport: custom},
		URL: func(_ context.Context, _, key string) (string, error) {
			return "https://storage.example.test/" + key, nil
		},
		MaxBytes: 64,
	}
	if err := store.Put(context.Background(), "a.txt", strings.NewReader("hello")); err != nil {
		t.Fatalf("Put with custom transport failed: %v", err)
	}
	if !called {
		t.Fatal("caller-supplied Client.Transport was not used")
	}
}
