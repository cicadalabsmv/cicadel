package tailwind

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}
func TestIntegrity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binary")
	put(t, path, "pinned bytes")
	sum := sha256.Sum256([]byte("pinned bytes"))
	if err := verify(path, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	put(t, path, "changed bytes")
	if err := verify(path, hex.EncodeToString(sum[:])); err == nil {
		t.Fatal("accepted tampering")
	}
}
func TestConfig(t *testing.T) {
	for _, s := range []string{`{}`, `{"version":"v4.3.3","input":"../x.css","output":"out.css"}`, `{"version":"v4.3.3","input":"in.css","output":"in.css"}`, `{"version":"v4.3.3","input":"in.css","output":"out.css","unknown":true}`, `{"version":"v4.3.3","input":"in.css","output":"out.css"} {}`} {
		root := t.TempDir()
		put(t, filepath.Join(root, ConfigFile), s)
		if _, err := load(root); err == nil {
			t.Fatalf("accepted %s", s)
		}
	}
}
func TestRealCompiler(t *testing.T) {
	if _, err := executable(); err != nil {
		t.Fatalf("integration prerequisite: go run ./cmd/cicadel ui css install: %v", err)
	}
	root := t.TempDir()
	put(t, filepath.Join(root, ConfigFile), `{"version":"v4.3.3","input":"styles/input.css","output":"static/app.css"}`)
	put(t, filepath.Join(root, "styles/input.css"), "@import \"tailwindcss\" source(none);\n@source \"../view.templ\";\n")
	put(t, filepath.Join(root, "views", "Card.tsx"), `<div className="p-11" />`)
	put(t, filepath.Join(root, "view.templ"), `<div class="bg-indigo-600 hover:bg-indigo-700 md:grid-cols-2"></div>`)
	if err := Build(t.Context(), root, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "static/app.css")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{".p-11", ".bg-indigo-600", `.hover\:bg-indigo-700`, `.md\:grid-cols-2`} {
		if !bytes.Contains(first, []byte(s)) {
			t.Errorf("missing %s", s)
		}
	}
	if err = Build(t.Context(), root, true); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "view.templ"), `<div class="text-fuchsia-600"></div>`)
	if err = Build(t.Context(), root, true); err == nil {
		t.Fatal("stale CSS accepted")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(first, after) {
		t.Fatal("check changed output")
	}
	if err = Build(t.Context(), root, false); err != nil {
		t.Fatal(err)
	}
	after, _ = os.ReadFile(path)
	if !strings.Contains(string(after), ".text-fuchsia-600") {
		t.Fatal("source change ignored")
	}
	put(t, filepath.Join(root, "styles/input.css"), `@import "does-not-exist";`)
	if err = Build(t.Context(), root, false); err == nil {
		t.Fatal("invalid import accepted")
	}
	unchanged, _ := os.ReadFile(path)
	if !bytes.Equal(after, unchanged) {
		t.Fatal("failed compiler changed output")
	}
}

func TestPackageSources(t *testing.T) {
	root := t.TempDir()
	put(t, filepath.Join(root, "go.mod"), "module example.com/csshost\n\ngo 1.26.12\n")
	put(t, filepath.Join(root, "library/classes.go"), "package library\nconst CardClasses = \"text-rose-700\"\n")
	put(t, filepath.Join(root, "styles/input.css"), "@import \"tailwindcss\" source(none);\n")
	put(t, filepath.Join(root, ConfigFile), `{"version":"v4.3.3","input":"styles/input.css","output":"static/app.css","packages":["example.com/csshost/library"]}`)
	if err := Build(t.Context(), root, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "static/app.css"))
	if !strings.Contains(string(b), ".text-rose-700") {
		t.Fatal("package classes missing")
	}
	put(t, filepath.Join(root, ConfigFile), `{"version":"v4.3.3","input":"styles/input.css","output":"static/app.css","packages":["example.com/csshost/missing"]}`)
	if err := Build(t.Context(), root, false); err == nil || !strings.Contains(err.Error(), "UI_CSS_PACKAGE") {
		t.Fatal(err)
	}
}

func TestDownloadClientEnforcesTLS13(t *testing.T) {
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport default, got %T", http.DefaultTransport)
	}
	var beforeMinVersion uint16
	if defaultTransport.TLSClientConfig != nil {
		beforeMinVersion = defaultTransport.TLSClientConfig.MinVersion
	}

	client := downloadClient()
	if client.Timeout != 3*time.Minute {
		t.Fatalf("timeout = %v, want 3m", client.Timeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport", client.Transport)
	}
	if transport == defaultTransport {
		t.Fatal("downloadClient must clone http.DefaultTransport")
	}
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.MinVersion != tls.VersionTLS13 {
		t.Fatalf("TLSClientConfig = %+v, want MinVersion TLS 1.3 (%#x)", transport.TLSClientConfig, tls.VersionTLS13)
	}
	if transport.TLSClientConfig == defaultTransport.TLSClientConfig {
		t.Fatal("downloadClient shared http.DefaultTransport.TLSClientConfig")
	}
	if defaultTransport.TLSClientConfig != nil && defaultTransport.TLSClientConfig.MinVersion != beforeMinVersion {
		t.Fatalf("downloadClient mutated http.DefaultTransport.TLSClientConfig.MinVersion to %#x", defaultTransport.TLSClientConfig.MinVersion)
	}

	tls12Server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	tls12Server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	tls12Server.StartTLS()
	defer tls12Server.Close()

	tls12Client := downloadClient()
	tls12Client.Transport.(*http.Transport).TLSClientConfig.RootCAs = tls12Server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	if resp, err := tls12Client.Get(tls12Server.URL); err == nil {
		resp.Body.Close()
		t.Fatal("downloadClient connected to TLS 1.2-only server")
	}

	tls13Server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	tls13Server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	tls13Server.StartTLS()
	defer tls13Server.Close()

	tls13Client := downloadClient()
	tls13Client.Transport.(*http.Transport).TLSClientConfig.RootCAs = tls13Server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	resp, err := tls13Client.Get(tls13Server.URL)
	if err != nil {
		t.Fatalf("downloadClient failed against TLS 1.3 server: %v", err)
	}
	defer resp.Body.Close()
	if resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 {
		t.Fatalf("negotiated TLS = %+v, want TLS 1.3", resp.TLS)
	}
}
