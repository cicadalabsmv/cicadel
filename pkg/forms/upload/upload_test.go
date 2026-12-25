package upload

import (
	"bytes"
	"context"
	"errors"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/storage"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func request(t *testing.T, data, filename string, fields map[string]string) *Batch {
	t.Helper()
	b, err := parseRequest(t, data, filename, fields, Config{MaxBytes: 4096, Fields: []Field{{Name: "attachment", MaxBytes: 100, MediaTypes: []string{"text/plain"}, Extensions: []string{".txt"}, AllowClear: true, ExistingKey: fields["existing"]}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}
func parseRequest(t *testing.T, data, filename string, fields map[string]string, c Config) (*Batch, error) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range fields {
		writer.WriteField(k, v)
	}
	if filename != "" {
		part, err := writer.CreateFormFile("attachment", filename)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(part, data)
	}
	writer.Close()
	r := httptest.NewRequest("POST", "/", &body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	return Parse(httptest.NewRecorder(), r, c)
}
func TestUploadLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewLocal(t.TempDir(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Put(ctx, "old.txt", strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	b := request(t, "new content", "../new.txt", map[string]string{"existing": "old.txt"})
	path := b.files["attachment"].path
	stop := errors.New("database rollback")
	var staged string
	if result, err := b.Save(ctx, store, func(files map[string]Stored) error { staged = files["attachment"].Key; return stop }); result != nil || !errors.Is(err, stop) {
		t.Fatal(result, err)
	}
	if _, err := store.Open(ctx, staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged object survived %v", err)
	}
	old, err := store.Open(ctx, "old.txt")
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	b.Close()
	if path != "" {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("temp retained")
		}
	}
	b = request(t, "new content", "new.txt", map[string]string{"existing": "old.txt"})
	result, err := b.Save(ctx, store, func(files map[string]Stored) error {
		if files["attachment"].Name != "new.txt" || files["attachment"].Key == "new.txt" {
			t.Fatal(files)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, "old.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old object retained")
	}
	key := result["attachment"].Key
	clear := request(t, "", "", map[string]string{"existing": key, "attachment_clear": "on"})
	result, err = clear.Save(ctx, store, func(files map[string]Stored) error {
		if files["attachment"].Key != "" {
			t.Fatal("clear failed")
		}
		return nil
	})
	if err != nil || result["attachment"].Key != "" {
		t.Fatal(result, err)
	}
	if _, err := store.Open(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cleared file retained")
	}
}
func TestUploadValidation(t *testing.T) {
	c := Config{MaxBytes: 4096, Fields: []Field{{Name: "attachment", MaxBytes: 5, Required: true, MediaTypes: []string{"text/plain"}, Extensions: []string{".txt"}}}}
	for _, test := range []struct{ data, name string }{{"too large", "a.txt"}, {"ok", "a.exe"}, {"", ""}} {
		b, err := parseRequest(t, test.data, test.name, nil, c)
		if b != nil || err == nil {
			t.Fatal("invalid accepted", test)
		}
	}
	c.Fields[0].MaxBytes = 1000
	c.MaxBytes = 100
	if _, err := parseRequest(t, "hello", "a.txt", nil, c); err == nil {
		t.Fatal("invalid config accepted")
	}
	c.MaxBytes = 4096
	c.Fields[0].MediaTypes = []string{"image/png"}
	if _, err := parseRequest(t, "not image", "a.txt", nil, c); err == nil {
		t.Fatal("sniffing bypass")
	}
}

type brokenDelete struct{ storage.Store }

func (s brokenDelete) Delete(context.Context, string) error { return errors.New("storage unavailable") }
func TestCleanupFailureIsExplicit(t *testing.T) {
	store, _ := storage.NewLocal(t.TempDir(), 1000)
	defer store.Close()
	store.Put(context.Background(), "old.txt", strings.NewReader("old"))
	b := request(t, "new", "new.txt", map[string]string{"existing": "old.txt"})
	saved, err := b.Save(context.Background(), brokenDelete{store}, func(map[string]Stored) error { return nil })
	var cleanup *CleanupError
	if !errors.As(err, &cleanup) || !cleanup.Committed || len(cleanup.Keys) != 1 || saved == nil {
		t.Fatalf("%v %+v", err, cleanup)
	}
}
func TestKeyPrefixStoresNestedKeys(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewLocal(t.TempDir(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	field := Field{Name: "attachment", MaxBytes: 100, MediaTypes: []string{"text/plain"}, Extensions: []string{".txt"}, KeyPrefix: "notes/2026"}
	b, err := parseRequest(t, "nested", "a.txt", nil, Config{MaxBytes: 4096, Fields: []Field{field}})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	saved, err := b.Save(ctx, store, func(map[string]Stored) error { return nil })
	if err != nil || !strings.HasPrefix(saved["attachment"].Key, "notes/2026/") {
		t.Fatal(saved, err)
	}
	f, err := store.Open(ctx, saved["attachment"].Key)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	field.KeyPrefix = "../escape"
	if _, err := parseRequest(t, "x", "a.txt", nil, Config{MaxBytes: 4096, Fields: []Field{field}}); err == nil {
		t.Fatal("invalid key prefix accepted")
	}
}

func TestMultipartCSRF(t *testing.T) {
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), false)
	var parsed *Batch
	called := false
	uploadHandler := Middleware(func(*http.Request) (Config, error) {
		return Config{MaxBytes: 4096, Fields: []Field{{Name: "attachment", MaxBytes: 100}}}, nil
	})(sessions.CSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ok bool
		parsed, ok = FromRequest(r)
		if !ok {
			t.Error("missing batch")
		}
		called = true
		w.WriteHeader(204)
	})))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /token", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, sessions.CSRFToken(r.Context())) })
	mux.Handle("POST /upload", uploadHandler)
	server := httptest.NewServer(sessions.LoadAndSave(mux))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := server.Client()
	client.Jar = jar
	response, err := client.Get(server.URL + "/token")
	if err != nil {
		t.Fatal(err)
	}
	token, _ := io.ReadAll(response.Body)
	response.Body.Close()
	for _, valid := range []bool{false, true} {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		csrf := string(token)
		if !valid {
			csrf = "invalid"
		}
		mw.WriteField("csrf_token", csrf)
		part, _ := mw.CreateFormFile("attachment", "test.txt")
		io.WriteString(part, "content")
		mw.Close()
		res, err := client.Post(server.URL+"/upload", mw.FormDataContentType(), &body)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		want := 403
		if valid {
			want = 204
		}
		if res.StatusCode != want {
			t.Fatalf("CSRF status %d", res.StatusCode)
		}
	}
	if !called || parsed == nil || !parsed.closed {
		t.Fatal("middleware lifecycle failed")
	}
	for _, f := range parsed.files {
		if f.path == "" {
			continue
		}
		if _, err := os.Stat(f.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("temporary upload retained")
		}
	}
}

func TestCVEUpload(t *testing.T) {
	c := Config{MaxBytes: 4096, Fields: []Field{{Name: "attachment", MaxBytes: 32}}}
	t.Run("CVE-2021-31542", func(t *testing.T) {
		for _, name := range []string{"..", "a\u009fb", "a\u2028b", "a\xffb", `C:\folder\..`} {
			if b, err := parseRequest(t, "ok", name, nil, c); err == nil {
				b.Close()
				t.Errorf("accepted filename %q", name)
			}
		}
	})
	t.Run("CVE-2026-142641", func(t *testing.T) {
		for _, fileFirst := range []bool{false, true} {
			var body bytes.Buffer
			m := multipart.NewWriter(&body)
			for _, file := range []bool{fileFirst, !fileFirst} {
				if file {
					p, err := m.CreateFormFile("attachment", "a.txt")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := io.WriteString(p, "ok"); err != nil {
						t.Fatal(err)
					}
				} else if err := m.WriteField("attachment", ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/", &body)
			r.Header.Set("Content-Type", m.FormDataContentType())
			if b, err := Parse(httptest.NewRecorder(), r, c); err == nil {
				b.Close()
				t.Errorf("accepted both parts, fileFirst=%v", fileFirst)
			}
		}
		b, err := parseRequest(t, "", "", map[string]string{"attachment": ""}, c)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		if b.Values.Has("attachment") {
			t.Fatal("empty file became a text field")
		}
	})
}
