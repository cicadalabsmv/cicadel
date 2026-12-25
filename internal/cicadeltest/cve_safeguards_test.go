package cicadeltest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/cache/httpcache"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/upload"
	"github.com/cicadalabsmv/cicadel/pkg/mail"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/storage"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// The IDs identify the reference CVE classes covered by these regression tests.
func TestCVESafeguards(t *testing.T) {
	t.Run("CVE-2021-32052", func(t *testing.T) {
		for _, target := range []string{"//evil.com", "///evil.com", "/\\evil.com", "/\t/evil.com", "/\u00a0/evil.com", "/\u009f", "/\xff", "/\r\nX-Test: value", "https://good.test/\u3000"} {
			w := httptest.NewRecorder()
			if response.LocalPath(target) || response.SafeRedirect(w, httptest.NewRequest("GET", "/", nil), target, []string{"good.test"}, 0) == nil || w.Header().Get("Location") != "" {
				t.Errorf("accepted %q", target)
			}
		}
		if !response.LocalPath("/ދިވެހި?q=a%20b") {
			t.Fatal("local path rejected")
		}
		w := httptest.NewRecorder()
		if response.Stream(w, "text/plain\r\nX-Test: value", func(io.Writer) error { t.Fatal("started stream"); return nil }) == nil || len(w.Header()) != 0 {
			t.Fatal("invalid stream type accepted")
		}
		for _, opts := range []response.CookieOptions{{Path: "/\x01"}, {Domain: "example.test:80"}, {Domain: "example.test\r\nX-Test: value"}} {
			if response.SetCookie(w, "test", "value", opts) == nil || response.ClearCookie(w, "test", opts) == nil || w.Header().Get("Set-Cookie") != "" {
				t.Fatal("invalid cookie scope")
			}
		}
	})
	t.Run("CVE-2026-142635", func(t *testing.T) {
		s := settings.Defaults()
		s.AllowedHosts = []string{"good.test"}
		s.TrustedProxies = []string{"10.0.0.0/8"}
		h := func(w http.ResponseWriter, r *http.Request) {
			if security.IsHTTPS(r) || r.Host != "good.test" || r.RemoteAddr != "192.0.2.1:1234" {
				t.Error("accepted untrusted forwarding data")
			}
			w.WriteHeader(204)
		}
		app, err := cicadel.New(s, []cicadel.App{{Name: "test", Routes: []urls.Route{urls.Path("GET", "/", "home", h)}}})
		if err != nil {
			t.Fatal(err)
		}
		for host, want := range map[string]int{"good.test": 204, "other.test": 400} {
			r := httptest.NewRequest("GET", "http://"+host+"/", nil)
			r.RemoteAddr = "192.0.2.1:1234"
			r.Header.Set("X-Forwarded-Host", "good.test")
			r.Header.Set("X_Forwarded_Proto", "https")
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("X-Forwarded-For", "203.0.113.1")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("host %q status %d", host, w.Code)
			}
		}
	})
	t.Run("CVE-2026-3902", func(t *testing.T) {
		s := settings.Defaults()
		s.AllowedHosts = []string{"good.test"}
		s.TrustedProxies = []string{"10.0.0.1"}
		h := func(w http.ResponseWriter, r *http.Request) {
			if security.IsHTTPS(r) || r.Host != "good.test" || r.RemoteAddr != "10.0.0.1:1234" {
				t.Error("conflated proxy header names")
			}
			w.WriteHeader(204)
		}
		app, err := cicadel.New(s, []cicadel.App{{Name: "test", Routes: []urls.Route{urls.Path("GET", "/", "home", h)}}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "http://good.test/", nil)
		r.RemoteAddr = "10.0.0.1:1234"
		r.Header.Set("X_Forwarded_Proto", "https")
		r.Header.Set("X_Forwarded_For", "203.0.113.1")
		r.Header.Set("X-Forwarded-Host", "other.test")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 204 {
			t.Fatal(w.Code)
		}
	})
	t.Run("CVE-2021-23336", func(t *testing.T) {
		keys := map[string]bool{}
		for _, path := range []string{"/a?x=1;y=2", "/a?x=1&y=2", "/b/../a?x=1&y=2", "/a?y=2"} {
			k, err := httpcache.CacheKey(httptest.NewRequest("GET", path, nil), httpcache.Config{})
			if err != nil || keys[k] {
				t.Fatalf("cache key for %q: %v", path, err)
			}
			keys[k] = true
		}
	})
	t.Run("CVE-2018-3760", func(t *testing.T) {
		for _, name := range []string{`x\y`, "C:/x", "a\x00b", "a\nb"} {
			files := fstest.MapFS{name: {Data: []byte("asset")}}
			r := httptest.NewRequest("GET", "/", nil)
			r.URL.Path = "/" + name
			w := httptest.NewRecorder()
			static.Handler(files).ServeHTTP(w, r)
			if w.Code != 404 {
				t.Errorf("served %q", name)
			}
			if _, err := static.NewManifest("/static/", []static.Source{{App: "site", Files: files}}); err == nil {
				t.Errorf("published %q", name)
			}
		}
	})
	t.Run("CVE-2021-45452", func(t *testing.T) {
		root, out := t.TempDir(), t.TempDir()
		target := filepath.Join(out, "file")
		if err := os.WriteFile(target, []byte("outside"), 0600); err != nil {
			t.Fatal(err)
		}
		for name, link := range map[string]string{"dir": out, "leaf": target} {
			if err := os.Symlink(link, filepath.Join(root, name)); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}
		store, err := storage.NewLocal(root, 64)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		for _, name := range []string{"leaf", "dir/file"} {
			w := httptest.NewRecorder()
			static.Handler(os.DirFS(root)).ServeHTTP(w, httptest.NewRequest("GET", "/"+name, nil))
			if w.Code != 404 {
				t.Errorf("served link %q", name)
			}
			if f, err := store.Open(t.Context(), name); err == nil {
				f.Close()
				t.Errorf("opened %q", name)
			}
		}
		if store.Put(t.Context(), "dir/file", strings.NewReader("value")) == nil || store.Delete(t.Context(), "dir/file") == nil {
			t.Fatal("followed directory link")
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "outside" {
			t.Fatal("outside file changed")
		}
	})
	t.Run("CVE-2026-33202", func(t *testing.T) {
		for _, key := range []string{"../x", "a/../b", "x/*", "x/?", "a\x00b", `C:\x`, `a\b`} {
			if storage.ValidateKey(key) == nil {
				t.Errorf("accepted %q", key)
			}
		}
		header := response.ContentDisposition("attachment", "dir\\name\r\n.txt")
		_, params, err := mime.ParseMediaType(header)
		if err != nil || params["filename"] != "name.txt" {
			t.Fatal(header, err)
		}
	})
	t.Run("CVE-2026-108147", func(t *testing.T) {
		for _, tc := range []struct {
			total, file int64
			valid       bool
		}{{4096, 64, true}, {4096, 63, false}, {128, 64, false}} {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, err := writer.CreatePart(textproto.MIMEHeader{
				"Content-Disposition":       {`form-data; name="file"; filename="sample.txt"`},
				"Content-Transfer-Encoding": {"base64"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(part, strings.Repeat("YWFh", 16)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/", &body)
			r.ContentLength = -1
			r.Header.Set("Content-Type", writer.FormDataContentType())
			batch, err := upload.Parse(httptest.NewRecorder(), r, upload.Config{MaxBytes: tc.total, Fields: []upload.Field{{Name: "file", MaxBytes: tc.file, Required: true}}})
			if batch != nil {
				batch.Close()
			}
			if (err == nil) != tc.valid {
				t.Errorf("total %d file %d: %v", tc.total, tc.file, err)
			}
		}
	})
	t.Run("CVE-2024-26142", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Add("Accept", strings.Repeat("text/*,", 8192)+"*/*")
		r.Header.Add("Accept", "text/plain;q=0,application/json;q=0.5")
		if v, ok := response.Negotiate(r, "text/plain", "application/json"); !ok || v != "application/json" {
			t.Fatal(v, ok)
		}
		if n := testing.AllocsPerRun(3, func() { response.Negotiate(r, "text/plain", "application/json") }); n > 8 {
			t.Fatalf("allocations grew with ranges: %g", n)
		}
	})
	t.Run("CVE-2026-1287", func(t *testing.T) {
		for _, name := range []string{"a\x00", "a\r\n", "a.b", "a DESC", `a"b`, strings.Repeat("a", 64)} {
			if _, err := database.QuoteQualified("public", name); err == nil {
				t.Errorf("accepted %q", name)
			}
		}
	})
	t.Run("CVE-2026-142612", func(t *testing.T) {
		for _, body := range []string{`{"name":true}`, `{"name":{"id":1}}`, `{"name":"a","admin":true}`, `{"name":"a"}{}`, strings.Repeat(" ", 64) + `{}`} {
			r := httptest.NewRequest("POST", "/", strings.NewReader(body))
			r.ContentLength = -1
			r.Header.Set("Content-Type", "application/json")
			var input struct{ Name string }
			if api.DecodeLimited(r, &input, 64) == nil {
				t.Errorf("accepted %q", body)
			}
		}
	})
	t.Run("CVE-2020-24941", func(t *testing.T) {
		for _, key := range []string{"profile->admin", "profile.admin", "profile[admin]", ""} {
			r := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"guest","`+key+`":true}`))
			r.Header.Set("Content-Type", "application/json")
			var input struct{ Name string }
			if api.Decode(r, &input) == nil {
				t.Errorf("accepted undeclared field %q", key)
			}
		}
	})
	t.Run("CVE-2026-142610", func(t *testing.T) {
		for _, number := range []string{"1e99999999", "1e-99999999", strings.Repeat("0.", 4096)} {
			if _, err := fields.ParseDecimal(number); err == nil {
				t.Errorf("accepted malformed decimal of length %d", len(number))
			}
		}
	})
	t.Run("CVE-2026-142625", func(t *testing.T) {
		for _, address := range []string{"a@" + strings.Repeat("é", 128) + ".test", "a@b.test\r\nBcc: b@c.test", "a@\xff.test"} {
			if forms.Email(address) == "" {
				t.Error("invalid mailbox accepted")
			}
		}
	})
	t.Run("CVE-2026-48019", func(t *testing.T) {
		msg := mail.Message{From: "a@example.test", To: []string{"b@example.test"}, Text: "body"}
		if err := msg.Validate(); err != nil {
			t.Fatal(err)
		}
		msg.Headers = map[string]string{"X-Test": "a\r\nBcc: x@example.test"}
		if msg.Validate() == nil {
			t.Fatal("accepted multiline header")
		}
	})
	t.Run("CVE-2026-15920", func(t *testing.T) {
		for _, value := range []string{"javascript:alert(1)", "VBScript:x", "data:text/html,x", "\tjavascript:x", "\u2003javascript:x", "java\nscript:x"} {
			if _, err := ui.Merge(ui.Attributes{{Name: "href", Value: value}}); err == nil {
				t.Errorf("accepted %q", value)
			}
		}
	})
	t.Run("CVE-2021-43808", func(t *testing.T) {
		b, err := (ui.Renderer{}).Render(t.Context(), ui.JSONData("data", "</script><b>"))
		if err != nil || strings.Count(string(b), "</script>") != 1 || strings.Contains(string(b), "<b>") {
			t.Fatal(string(b), err)
		}
	})
	t.Run("CVE-2026-142648", func(t *testing.T) {
		old := signing.GenerateKey()
		signer := func(purpose string, keys signing.Keys) *signing.Signer {
			t.Helper()
			ring, err := signing.NewKeyring(keys)
			if err != nil {
				t.Fatal(err)
			}
			s, err := ring.Signer(purpose)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		token, err := signer("read", signing.Keys{Current: old}).Sign([]byte("file"))
		if err != nil {
			t.Fatal(err)
		}
		rotated := signing.Keys{Current: signing.GenerateKey(), Fallbacks: []string{old}}
		if _, err := signer("read", rotated).Verify(token, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := signer("write", rotated).Verify(token, time.Hour); !errors.Is(err, signing.ErrInvalid) {
			t.Fatal("wrong purpose accepted")
		}
		rotated.Fallbacks = nil
		if _, err := signer("read", rotated).Verify(token, time.Hour); !errors.Is(err, signing.ErrInvalid) {
			t.Fatal("retired key accepted")
		}
	})
	t.Run("CVE-2026-142645", func(t *testing.T) {
		k, err := signing.NewKeyring(signing.Keys{Current: signing.GenerateKey()})
		if err != nil {
			t.Fatal(err)
		}
		s, err := k.Signer("download")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Unix(1700000000, 0)
		token, err := s.WithClock(func() time.Time { return now }).Sign([]byte("42"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.WithClock(func() time.Time { return now.Add(time.Hour) }).Verify(token, time.Minute); !errors.Is(err, signing.ErrExpired) {
			t.Fatal(err)
		}
	})
	t.Run("CVE-2020-8166", func(t *testing.T) {
		s := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
		h := s.LoadAndSave(s.CSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, s.CSRFToken(r.Context()))
		})))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() == 0 || len(w.Result().Cookies()) == 0 {
			t.Fatal("session response missing safeguards")
		}
		r := httptest.NewRequest("POST", "/", nil)
		r.AddCookie(w.Result().Cookies()[0])
		r.Header.Set("X-CSRF-Token", w.Body.String())
		r.Header.Set("Origin", "https://other.test")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	})
}

type cveTransport func(*http.Request) (*http.Response, error)

func (f cveTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cveResponseBody struct {
	io.Reader
	closed bool
}

func (b *cveResponseBody) Close() error { b.closed = true; return nil }

func TestCVEStorageHTTP(t *testing.T) {
	t.Run("CVE-2022-23633", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusInternalServerError} {
			body := &cveResponseBody{Reader: strings.NewReader("test")}
			client := &http.Client{Transport: cveTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "storage.test" {
					t.Fatal("followed redirect")
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://other.test"}}, Body: body}, nil
			})}
			store := storage.HTTP{Client: client, MaxBytes: 64, URL: func(context.Context, string, string) (string, error) { return "https://storage.test/file", nil }}
			err := store.Delete(t.Context(), "file")
			if !body.closed || (err == nil) != (status == http.StatusOK) {
				t.Errorf("status=%d closed=%v err=%v", status, body.closed, err)
			}
		}
	})
}
