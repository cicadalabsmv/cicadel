package s3_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/storage"
	"github.com/cicadalabsmv/cicadel/contrib/s3"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

// fakeS3 serves an in-memory S3 that rejects requests without SigV4
// credentials, either an Authorization header or a presigned query.
func fakeS3(t *testing.T, cfg func(*s3.Config)) (*s3.Store, *httptest.Server, *atomic.Int64) {
	t.Helper()
	backend := s3mem.New()
	if err := backend.CreateBucket("media"); err != nil {
		t.Fatal(err)
	}
	fake := gofakes3.New(backend).Server()
	var unsigned atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/")
		query := r.URL.Query().Get("X-Amz-Algorithm") == "AWS4-HMAC-SHA256" && r.URL.Query().Get("X-Amz-Signature") != "" &&
			strings.HasPrefix(r.URL.Query().Get("X-Amz-Credential"), "AKIDTEST/")
		if !header && !query {
			unsigned.Add(1)
			http.Error(w, "unsigned", http.StatusForbidden)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	c := s3.Config{Endpoint: server.URL, Region: "us-east-1", Bucket: "media", AccessKeyID: "AKIDTEST", SecretAccessKey: "secret/key+1", PathStyle: true, MaxBytes: 32}
	if cfg != nil {
		cfg(&c)
	}
	store, err := s3.New(c)
	if err != nil {
		t.Fatal(err)
	}
	return store, server, &unsigned
}

func read(t *testing.T, store storage.Store, key string) string {
	t.Helper()
	f, err := store.Open(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStoreLifecycle(t *testing.T) {
	store, _, unsigned := fakeS3(t, nil)
	ctx := context.Background()
	key := "avatars/2026/11/a b.png"
	if err := store.Put(ctx, key, strings.NewReader("png bytes")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, store, key); got != "png bytes" {
		t.Fatal(got)
	}
	info, err := store.Stat(ctx, key)
	if err != nil || info.Size != 9 || info.ContentType != "image/png" {
		t.Fatal(info, err)
	}
	// A reader of unknown length is spooled, then streamed.
	if err := store.Put(ctx, "docs/x", iotest.OneByteReader(strings.NewReader("streamed"))); err != nil {
		t.Fatal(err)
	}
	if got := read(t, store, "docs/x"); got != "streamed" {
		t.Fatal(got)
	}
	if info, _ := store.Stat(ctx, "docs/x"); info.ContentType != "application/octet-stream" {
		t.Fatal(info.ContentType)
	}
	// Oversize uploads never reach the bucket, so the original survives.
	big := strings.Repeat("x", 33)
	if err := store.Put(ctx, key, strings.NewReader(big)); err == nil {
		t.Fatal("oversize known-length upload accepted")
	}
	if err := store.Put(ctx, key, iotest.OneByteReader(strings.NewReader(big))); err == nil {
		t.Fatal("oversize streamed upload accepted")
	}
	if got := read(t, store, key); got != "png bytes" {
		t.Fatal("failed replacement damaged object", got)
	}
	for _, bad := range []string{"../x", "/abs", "a//b", "a\\b", ".env"} {
		if err := store.Put(ctx, bad, bytes.NewReader(nil)); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if err := store.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("deleted object opened: %v", err)
	}
	if _, err := store.Stat(ctx, key); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if unsigned.Load() != 0 {
		t.Fatal("store sent unsigned requests")
	}
}

func TestPresignedURLs(t *testing.T) {
	store, server, unsigned := fakeS3(t, nil)
	ctx := context.Background()
	key := "reports/2026/q3"
	if err := store.Put(ctx, key, strings.NewReader("private")); err != nil {
		t.Fatal(err)
	}
	if res, _ := http.Get(server.URL + "/media/" + key); res.StatusCode != http.StatusForbidden || unsigned.Load() != 1 {
		t.Fatal("unsigned read allowed", res.StatusCode)
	}
	raw, err := storage.URL(ctx, store, key, storage.URLOptions{Expires: time.Minute, Filename: "Q3 report.pdf", ContentType: "application/pdf"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if !strings.HasPrefix(raw, server.URL+"/media/reports/2026/q3?") || u.Query().Get("X-Amz-Expires") != "60" {
		t.Fatal(raw)
	}
	res, err := http.Get(raw)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(body) != "private" || res.Header.Get("Content-Type") != "application/pdf" ||
		res.Header.Get("Content-Disposition") != `attachment; filename="Q3 report.pdf"` {
		t.Fatal(res.StatusCode, string(body), res.Header)
	}
	// Default lifetime and bounds.
	raw, _ = store.URL(ctx, key, storage.URLOptions{})
	if u, _ := url.Parse(raw); u.Query().Get("X-Amz-Expires") != "900" {
		t.Fatal(raw)
	}
	if _, err := store.URL(ctx, key, storage.URLOptions{Expires: 8 * 24 * time.Hour}); err == nil {
		t.Fatal("over-long expiry accepted")
	}
	// Direct browser upload through a presigned PUT.
	put, err := store.PresignPut(ctx, "incoming/u1.txt", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPut, put, strings.NewReader("from browser"))
	res, err = http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatal(res, err)
	}
	res.Body.Close()
	if info, err := store.Stat(ctx, "incoming/u1.txt"); err != nil || info.Size != 12 {
		t.Fatal(info, err)
	}
}

func TestPublicAndVirtualHostURLs(t *testing.T) {
	store, _, _ := fakeS3(t, func(c *s3.Config) { c.PublicBaseURL = "https://cdn.example.com/media/" })
	ctx := context.Background()
	u, err := store.URL(ctx, "avatars/2026/a b.png", storage.URLOptions{})
	if err != nil || u != "https://cdn.example.com/media/avatars/2026/a%20b.png" {
		t.Fatal(u, err)
	}
	if u, _ := store.URL(ctx, "avatars/x.png", storage.URLOptions{Signed: true}); !strings.Contains(u, "X-Amz-Signature=") {
		t.Fatal("signed URL not presigned", u)
	}
	// AWS endpoints use virtual-hosted style; presigning needs no network.
	aws, err := s3.New(s3.Config{Region: "eu-west-1", Bucket: "acme-media", AccessKeyID: "AKIDTEST", SecretAccessKey: "s", MaxBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := aws.URL(ctx, "a/b.png", storage.URLOptions{})
	if err != nil || !strings.HasPrefix(raw, "https://acme-media.s3.dualstack.eu-west-1.amazonaws.com/a/b.png?") && !strings.HasPrefix(raw, "https://acme-media.s3.eu-west-1.amazonaws.com/a/b.png?") {
		t.Fatal(raw, err)
	}
	railway, err := s3.New(s3.Config{Endpoint: "https://storage.example.net", Region: "auto", Bucket: "bucket-1", AccessKeyID: "AKIDTEST", SecretAccessKey: "s", VirtualHosted: true, MaxBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	if u, err := railway.URL(ctx, "x", storage.URLOptions{}); err != nil || !strings.HasPrefix(u, "https://bucket-1.storage.example.net/x?") {
		t.Fatal(u, err)
	}
	if !strings.Contains(raw, "X-Amz-Credential=AKIDTEST%2F") || !strings.Contains(raw, "%2Feu-west-1%2Fs3%2Faws4_request") {
		t.Fatal(raw)
	}
}

func TestParseURLAndConfig(t *testing.T) {
	c, err := s3.ParseURL("s3://AKID:se%2Fcret@media?endpoint=https://acct.r2.cloudflarestorage.com&region=auto&path_style=true&public_url=https://pub.r2.dev&max_bytes=1048576&url_expiry=5m")
	if err != nil {
		t.Fatal(err)
	}
	want := s3.Config{Endpoint: "https://acct.r2.cloudflarestorage.com", Region: "auto", Bucket: "media", AccessKeyID: "AKID", SecretAccessKey: "se/cret", PathStyle: true, PublicBaseURL: "https://pub.r2.dev", MaxBytes: 1048576, URLExpiry: 5 * time.Minute}
	if c != want {
		t.Fatalf("%#v", c)
	}
	if strings.Contains(c.String(), "se/cret") || strings.Contains(c.String(), "AKID") {
		t.Fatal("config string leaks credentials")
	}
	if _, err := s3.New(c); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"https://media", "s3://media/path", "s3://k:s@media?bogus=1", "s3://k:s@media?path_style=maybe"} {
		if _, err := s3.ParseURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, bad := range []s3.Config{
		{Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s"},
		{Bucket: "b", AccessKeyID: "k", MaxBytes: 1},
		{Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s", MaxBytes: 1, Endpoint: "ftp://x"},
		{Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s", MaxBytes: 1, Endpoint: "https://x/path"},
		{Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s", MaxBytes: 1, URLExpiry: 8 * 24 * time.Hour},
		{Bucket: "b", AccessKeyID: "k", SecretAccessKey: "s", MaxBytes: 1, PathStyle: true, VirtualHosted: true},
	} {
		if _, err := s3.New(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// TestApplicationRedirectsToSignedURL serves private media through a cicadel
// route that authorizes the request and redirects to a short-lived URL.
func TestApplicationRedirectsToSignedURL(t *testing.T) {
	store, _, _ := fakeS3(t, nil)
	ctx := context.Background()
	if err := store.Put(ctx, "invoices/2026/7.pdf", strings.NewReader("%PDF")); err != nil {
		t.Fatal(err)
	}
	route := urls.Path("GET", "/invoices/{name}", "file", func(w http.ResponseWriter, r *http.Request) {
		target, err := storage.URL(r.Context(), store, "invoices/2026/"+r.PathValue("name"), storage.URLOptions{Expires: time.Minute})
		if err != nil {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})
	s := settings.Defaults()
	s.Debug = true
	app, err := cicadel.New(s, []cicadel.App{{Name: "files", Routes: []urls.Route{route}}})
	if err != nil {
		t.Fatal(err)
	}
	site := httptest.NewServer(app)
	defer site.Close()
	res, err := http.Get(site.URL + "/invoices/7.pdf")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(body) != "%PDF" || res.Header.Get("Content-Type") != "application/pdf" {
		t.Fatal(res.StatusCode, string(body))
	}
	if res, _ := http.Get(site.URL + "/invoices/.env"); res.StatusCode != http.StatusNotFound {
		t.Fatal("invalid key served", res.StatusCode)
	}
}

func newFakeS3Handler(t *testing.T, inspect func(*http.Request)) http.Handler {
	t.Helper()
	backend := s3mem.New()
	if err := backend.CreateBucket("media"); err != nil {
		t.Fatal(err)
	}
	fake := gofakes3.New(backend).Server()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inspect != nil {
			inspect(r)
		}
		fake.ServeHTTP(w, r)
	})
}

func TestDefaultHTTPSTransportEnforcesTLS13AndNoContentMD5(t *testing.T) {
	var (
		mu            sync.Mutex
		tls12Versions []uint16
		tls13Version  uint16
		putContentMD5 string
		sawPut        bool
	)

	tls12Srv := httptest.NewUnstartedServer(newFakeS3Handler(t, nil))
	tls12Srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
		GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
			mu.Lock()
			tls12Versions = append([]uint16(nil), chi.SupportedVersions...)
			mu.Unlock()
			return nil, nil
		},
	}
	tls12Srv.StartTLS()
	defer tls12Srv.Close()

	tls13Srv := httptest.NewUnstartedServer(newFakeS3Handler(t, func(r *http.Request) {
		if r.Method == http.MethodPut {
			mu.Lock()
			sawPut = true
			if r.TLS != nil {
				tls13Version = r.TLS.Version
			}
			putContentMD5 = r.Header.Get("Content-Md5")
			mu.Unlock()
		}
	}))
	tls13Srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,
	}
	tls13Srv.StartTLS()
	defer tls13Srv.Close()

	// Trust the ephemeral test server certificates via SSL_CERT_FILE so
	// minio.DefaultTransport(true) (used by s3.New when Transport == nil)
	// validates them while keeping default TLS 1.3 settings untouched.
	var pemBuf bytes.Buffer
	for _, srv := range []*httptest.Server{tls12Srv, tls13Srv} {
		pem.Encode(&pemBuf, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	}
	certFile := filepath.Join(t.TempDir(), "test-ca.pem")
	if err := os.WriteFile(certFile, pemBuf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", certFile)

	baseCfg := func(endpoint string) s3.Config {
		return s3.Config{
			Endpoint:        endpoint,
			Region:          "us-east-1",
			Bucket:          "media",
			AccessKeyID:     "AKIDTEST",
			SecretAccessKey: "secret/key+1",
			PathStyle:       true,
			MaxBytes:        1024,
		}
	}

	// Default HTTPS transport must reject a TLS 1.2-only server.
	store12, err := s3.New(baseCfg(tls12Srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if err := store12.Put(context.Background(), "docs/reject.txt", strings.NewReader("nope")); err == nil {
		t.Fatal("default HTTPS transport accepted a TLS 1.2-only server")
	}
	mu.Lock()
	gotVersions := append([]uint16(nil), tls12Versions...)
	mu.Unlock()
	if !slices.Contains(gotVersions, tls.VersionTLS13) || slices.Contains(gotVersions, tls.VersionTLS12) {
		t.Fatalf("default HTTPS transport offered TLS versions %#x, want TLS 1.3 only", gotVersions)
	}

	// A caller-supplied Transport still allows opting into a legacy TLS 1.2 endpoint.
	legacyCfg := baseCfg(tls12Srv.URL)
	legacyCfg.Transport = tls12Srv.Client().Transport
	legacyStore, err := s3.New(legacyCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacyStore.Put(context.Background(), "docs/legacy.txt", strings.NewReader("legacy ok")); err != nil {
		t.Fatalf("custom TLS 1.2 transport failed: %v", err)
	}

	// Default HTTPS transport succeeds against a TLS 1.3 server and omits
	// legacy Content-MD5.
	store13, err := s3.New(baseCfg(tls13Srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	payload := "post-quantum s3 upload"
	if err := store13.Put(context.Background(), "docs/pq.txt", strings.NewReader(payload)); err != nil {
		t.Fatalf("TLS 1.3 Put failed: %v", err)
	}
	if got := read(t, store13, "docs/pq.txt"); got != payload {
		t.Fatalf("read back %q, want %q", got, payload)
	}

	mu.Lock()
	defer mu.Unlock()
	if !sawPut {
		t.Fatal("TLS 1.3 server did not receive PUT")
	}
	if tls13Version != tls.VersionTLS13 {
		t.Fatalf("negotiated TLS version = %#x, want TLS 1.3 (%#x)", tls13Version, tls.VersionTLS13)
	}
	if putContentMD5 != "" {
		t.Fatalf("unexpected Content-Md5 header %q on HTTPS upload", putContentMD5)
	}
}

func TestMultipartPutSendsSHA256Checksum(t *testing.T) {
	var (
		mu          sync.Mutex
		partAlgos   []string
		partSums    []string
		partMD5Seen bool
	)
	srv := httptest.NewUnstartedServer(newFakeS3Handler(t, func(r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Query().Get("uploadId") != "" {
			mu.Lock()
			partAlgos = append(partAlgos, r.Header.Get("X-Amz-Checksum-Algorithm"))
			partSums = append(partSums, r.Header.Get("X-Amz-Checksum-Sha256"))
			if r.Header.Get("Content-Md5") != "" {
				partMD5Seen = true
			}
			mu.Unlock()
		}
	}))
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,
	}
	srv.StartTLS()
	defer srv.Close()

	const size = 16<<20 + 1
	store, err := s3.New(s3.Config{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		Bucket:          "media",
		AccessKeyID:     "AKIDTEST",
		SecretAccessKey: "secret/key+1",
		PathStyle:       true,
		MaxBytes:        size,
		Transport:       srv.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(context.Background(), "blobs/multi.bin", bytes.NewReader(make([]byte, size))); err != nil {
		t.Fatalf("multipart Put failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(partSums) < 2 {
		t.Fatalf("expected >=2 multipart upload parts, got %d", len(partSums))
	}
	for i := range partSums {
		if partAlgos[i] != "SHA256" || partSums[i] == "" {
			t.Fatalf("part %d checksum headers: algo=%q sha256=%q", i+1, partAlgos[i], partSums[i])
		}
	}
	if partMD5Seen {
		t.Fatal("multipart upload sent Content-Md5")
	}
}
