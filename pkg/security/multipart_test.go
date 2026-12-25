package security_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/forms/upload"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type field struct{ name, file, value string }

func multipartBody(fields ...field) (*bytes.Buffer, string) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, f := range fields {
		if f.file == "" {
			_ = mw.WriteField(f.name, f.value)
			continue
		}
		part, _ := mw.CreateFormFile(f.name, f.file)
		_, _ = io.WriteString(part, f.value)
	}
	_ = mw.Close()
	return &body, mw.FormDataContentType()
}

// TestCSRFPlainMultipartForm is DX-03: a plain (non-htmx) multipart form
// carrying csrf_token passes session CSRF installed outside routing, and the
// handler still reads the whole form and its file, including an upload route
// that raises its own body limit above settings.MaxBodyBytes.
func TestCSRFPlainMultipartForm(t *testing.T) {
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	s := apptest.Settings()
	s.MaxBodyBytes = 16 << 10
	plain := func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, "invalid form", 400)
			return
		}
		f, _, err := r.FormFile("doc")
		if err != nil {
			http.Error(w, "no file", 400)
			return
		}
		defer f.Close()
		data, _ := io.ReadAll(f)
		_, _ = io.WriteString(w, r.FormValue("title")+":"+string(data))
	}
	uploadRoute := upload.Middleware(func(*http.Request) (upload.Config, error) {
		return upload.Config{MaxBytes: 1 << 20, Fields: []upload.Field{{Name: "doc", MaxBytes: 512 << 10}}}, nil
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batch, _ := upload.FromRequest(r)
		var size int64
		err := batch.ValidateContent("doc", func(r io.Reader, _ upload.Stored) error {
			var e error
			size, e = io.Copy(io.Discard, r)
			return e
		})
		if err != nil {
			http.Error(w, "unreadable file", 400)
			return
		}
		_, _ = io.WriteString(w, batch.Values.Get("title")+":"+strconv.FormatInt(size, 10))
	}))
	app := apptest.New(t, s, []cicadel.App{{Name: "docs", Routes: []urls.Route{
		urls.Path("GET", "/token", "token", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, sessions.CSRFToken(r.Context()))
		}),
		urls.Path("POST", "/plain", "plain", plain),
		{Method: "POST", Path: "/upload", Name: "upload", Handler: uploadRoute},
	}}}, sessions.LoadAndSave, sessions.CSRF)
	client := apptest.NewClient(app)
	token := string(client.Get(t, "/token").Status(t, 200).Body)
	post := func(c *apptest.Client, path string, header http.Header, fields ...field) *apptest.Response {
		body, contentType := multipartBody(fields...)
		if header == nil {
			header = http.Header{}
		}
		header.Set("Content-Type", contentType)
		return c.Request(t, "POST", path, body, header)
	}
	doc := field{name: "doc", file: "notes.txt", value: "file content"}
	title := field{name: "title", value: "Notes"}
	csrf := field{name: "csrf_token", value: token}

	post(client, "/plain", nil, csrf, title, doc).Status(t, 200).Contains(t, "Notes:file content")
	post(client, "/plain", nil, title, csrf, doc).Status(t, 200).Contains(t, "Notes:file content")
	post(client, "/plain", nil, title, doc).Status(t, 403)
	post(client, "/plain", nil, field{name: "csrf_token", value: strings.Repeat("0", 64)}, doc).Status(t, 403)
	// The token must precede file parts and sit within the peeked window.
	post(client, "/plain", nil, title, doc, csrf).Status(t, 403)
	post(client, "/plain", nil, field{name: "note", value: strings.Repeat("n", 20<<10)}, csrf, doc).Status(t, 403)
	// The header still works.
	header := http.Header{}
	header.Set("X-CSRF-Token", token)
	post(client, "/plain", header, title, doc).Status(t, 200)
	// Another session cannot reuse the token.
	post(apptest.NewClient(app), "/plain", nil, csrf, doc).Status(t, 403)

	// A 300 KiB file is far above MaxBodyBytes: the upload route still raises
	// its own limit because CSRF only peeked at the body.
	big := field{name: "doc", file: "big.txt", value: strings.Repeat("x", 300<<10)}
	post(client, "/upload", nil, csrf, title, big).Status(t, 200).Contains(t, "Notes:"+strconv.Itoa(300<<10))
	post(client, "/upload", nil, title, big).Status(t, 403)
	// Routes that do not raise the limit keep the default.
	if res := post(client, "/plain", nil, csrf, title, big); res.HTTP.StatusCode == 200 {
		t.Fatal("plain route accepted a body above MaxBodyBytes")
	}
}

// TestCSRFMultipartAfterUploadMiddleware keeps the older order working:
// upload.Middleware outside CSRF publishes the parsed token as PostForm.
func TestCSRFMultipartAfterUploadMiddleware(t *testing.T) {
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	uploads := upload.Middleware(func(*http.Request) (upload.Config, error) {
		return upload.Config{MaxBytes: 1 << 20, Fields: []upload.Field{{Name: "doc", MaxBytes: 1 << 10}}}, nil
	})
	write := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "docs", Routes: []urls.Route{
		urls.Path("GET", "/token", "token", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, sessions.CSRFToken(r.Context()))
		}),
		{Method: "POST", Path: "/upload", Name: "upload", Handler: uploads(sessions.CSRF(write))},
	}}}, sessions.LoadAndSave)
	client := apptest.NewClient(app)
	token := string(client.Get(t, "/token").Status(t, 200).Body)
	for want, fields := range map[int][]field{
		204: {{name: "doc", file: "a.txt", value: "a"}, {name: "csrf_token", value: token}},
		403: {{name: "doc", file: "a.txt", value: "a"}},
	} {
		body, contentType := multipartBody(fields...)
		client.Request(t, "POST", "/upload", body, http.Header{"Content-Type": {contentType}}).Status(t, want)
	}
}
