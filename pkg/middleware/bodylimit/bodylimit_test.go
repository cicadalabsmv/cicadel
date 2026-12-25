package bodylimit_test

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/forms/upload"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// readAll reports how many bytes the handler could read and whether the
// limit stopped it.
func readAll(w http.ResponseWriter, r *http.Request) {
	n, err := io.Copy(io.Discard, r.Body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	_, _ = io.WriteString(w, strconv.FormatInt(n, 10))
}

func post(h http.Handler, size int) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("x", size))))
	return w
}

func applied(n int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, bodylimit.Apply(w, r, n)) })
}

func TestDefaultAndRouteLimits(t *testing.T) {
	h := applied(10, http.HandlerFunc(readAll))
	if w := post(h, 10); w.Body.String() != "10" {
		t.Fatal(w.Body.String())
	}
	if w := post(h, 11); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(w.Code)
	}
	raised := applied(10, bodylimit.Limit(100)(http.HandlerFunc(readAll)))
	if w := post(raised, 100); w.Body.String() != "100" {
		t.Fatal("raise", w.Body.String())
	}
	if w := post(raised, 101); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(w.Code)
	}
	lowered := applied(100, bodylimit.Limit(5)(http.HandlerFunc(readAll)))
	if w := post(lowered, 6); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatal("lower", w.Code)
	}
	// Set reaches the limiter through body wrappers installed after Apply.
	wrapped := applied(10, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = io.NopCloser(r.Body)
		bodylimit.Limit(50)(http.HandlerFunc(readAll)).ServeHTTP(w, r)
	}))
	if w := post(wrapped, 50); w.Body.String() != "50" {
		t.Fatal("wrapped", w.Body.String())
	}
}

func TestSetAfterReadFails(t *testing.T) {
	h := applied(10, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = r.Body.Read(make([]byte, 1))
		if err := bodylimit.Set(w, r, 100); !errors.Is(err, bodylimit.ErrBodyRead) {
			t.Error(err)
		}
		bodylimit.Limit(100)(http.HandlerFunc(readAll)).ServeHTTP(w, r)
	}))
	if w := post(h, 5); w.Code != 500 {
		t.Fatal(w.Code)
	}
}

func TestSetWithoutApplyWrapsBody(t *testing.T) {
	if w := post(bodylimit.Limit(3)(http.HandlerFunc(readAll)), 4); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(w.Code)
	}
	if err := bodylimit.Set(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), 0); err == nil {
		t.Fatal("zero limit accepted")
	}
	r := httptest.NewRequest("GET", "/", nil)
	if bodylimit.Apply(httptest.NewRecorder(), r, 1) != r || bodylimit.Set(httptest.NewRecorder(), r, 1) != nil {
		t.Fatal("empty body changed")
	}
}

// TestApplicationUploadRouteRaisesLimit is DX-29 through a real application:
// settings.MaxBodyBytes stays small for every route while an upload route
// accepts its declared Config.MaxBytes and a Limit route its own limit.
func TestApplicationUploadRouteRaisesLimit(t *testing.T) {
	s := apptest.Settings()
	s.MaxBodyBytes = 1 << 10
	s.AllowedHosts = []string{"127.0.0.1"}
	var stored int64
	uploadRoute := upload.Middleware(func(*http.Request) (upload.Config, error) {
		return upload.Config{MaxBytes: 1 << 20, Fields: []upload.Field{{Name: "file", MaxBytes: 512 << 10}}}, nil
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		batch, _ := upload.FromRequest(r)
		stored = int64(len(batch.Values.Get("title")))
		w.WriteHeader(http.StatusNoContent)
	}))
	app := apptest.New(t, s, []cicadel.App{{Name: "files", Routes: []urls.Route{
		{Method: "POST", Path: "/upload", Name: "files:upload", Handler: uploadRoute},
		urls.Path("POST", "/form", "files:form", readAll),
		{Method: "POST", Path: "/import", Name: "files:import", Handler: bodylimit.Limit(64 << 10)(http.HandlerFunc(readAll))},
	}}})
	server := httptest.NewServer(app)
	defer server.Close()
	multipartBody := func(fileSize int) (*bytes.Buffer, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("title", "slip")
		part, _ := mw.CreateFormFile("file", "slip.pdf")
		_, _ = part.Write(bytes.Repeat([]byte("%"), fileSize))
		_ = mw.Close()
		return &body, mw.FormDataContentType()
	}
	body, contentType := multipartBody(300 << 10)
	res, err := server.Client().Post(server.URL+"/upload", contentType, body)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || stored != 4 {
		t.Fatal("upload above the default limit rejected", res.StatusCode)
	}
	body, contentType = multipartBody(2 << 20)
	if res, err = server.Client().Post(server.URL+"/upload", contentType, body); err == nil {
		res.Body.Close()
		if res.StatusCode != 422 {
			t.Fatal("upload above its own limit accepted", res.StatusCode)
		}
	}
	for path, cases := range map[string]map[int]int{"/form": {1 << 10: 200, 2 << 10: 413}, "/import": {64 << 10: 200, 65 << 10: 413}} {
		for size, want := range cases {
			res, err := server.Client().Post(server.URL+path, "text/plain", strings.NewReader(strings.Repeat("x", size)))
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != want {
				t.Fatalf("%s %d bytes: %d, want %d", path, size, res.StatusCode, want)
			}
		}
	}
}

// TestPeekKeepsBodyAndLimitAdjustable: peeked bytes are read again, count
// against the limit, and a later route can still raise the limit.
func TestPeekKeepsBodyAndLimitAdjustable(t *testing.T) {
	peek := func(n int) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				head, err := bodylimit.Peek(r, n)
				if err != nil || strings.Trim(string(head), "x") != "" {
					t.Error("peek", len(head), err)
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	raised := applied(10, peek(4)(peek(8)(bodylimit.Limit(100)(http.HandlerFunc(readAll)))))
	if w := post(raised, 100); w.Body.String() != "100" {
		t.Fatal("raise after peek", w.Code, w.Body.String())
	}
	if w := post(raised, 101); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(w.Code)
	}
	// Peek never reads past the current limit.
	capped := applied(10, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if head, _ := bodylimit.Peek(r, 64); len(head) != 10 {
			t.Error("peek exceeded limit", len(head))
		}
		readAll(w, r)
	}))
	if w := post(capped, 50); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(w.Code)
	}
	if w := post(capped, 10); w.Body.String() != "10" {
		t.Fatal(w.Body.String())
	}
	// Without Apply the prefix is put back in front of the body.
	if w := post(peek(3)(http.HandlerFunc(readAll)), 7); w.Body.String() != "7" {
		t.Fatal("unapplied", w.Body.String())
	}
}

func TestPeekIsolation(t *testing.T) {
	const data = "0123456789"
	for _, mode := range []string{"raw", "applied", "wrapped", "after read"} {
		t.Run(mode, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/", strings.NewReader(data))
			r.ContentLength = 3 // An underestimate must not truncate the prefix.
			if mode != "raw" {
				r = bodylimit.Apply(w, r, int64(len(data)))
			}
			want := data
			switch mode {
			case "wrapped":
				r.Body = io.NopCloser(r.Body)
			case "after read":
				if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
					t.Fatal(err)
				}
				want = data[1:]
			}
			view, err := bodylimit.PeekReader(r, 3)
			if err != nil {
				t.Fatal(err)
			}
			head, err := bodylimit.Peek(r, 8)
			if err != nil || string(head) != want[:8] {
				t.Fatalf("peek = %q, %v", head, err)
			}
			clear(head)
			again, err := bodylimit.Peek(r, 8)
			if err != nil || string(again) != want[:8] {
				t.Fatalf("second peek = %q, %v", again, err)
			}
			got, err := io.ReadAll(r.Body)
			if err != nil || string(got) != want {
				t.Fatalf("body = %q, %v", got, err)
			}
			prefix, err := io.ReadAll(view)
			if err != nil || string(prefix) != want[:3] {
				t.Fatalf("original view = %q, %v", prefix, err)
			}
		})
	}
}

func TestStreamingReadConcurrentSetAndPeek(t *testing.T) {
	const size = 1 << 20
	data := make([]byte, size+1)
	for i := range data {
		data[i] = byte(i % 251)
	}
	w := httptest.NewRecorder()
	r := bodylimit.Apply(w, httptest.NewRequest("POST", "/", bytes.NewReader(data)), 64<<10)
	if head, err := bodylimit.Peek(r, size); err != nil || len(head) != 64<<10 {
		t.Fatalf("initial peek = %d, %v", len(head), err)
	}
	if err := bodylimit.Set(w, r, size); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4<<10)
	if _, err := io.ReadFull(r.Body, buf); err != nil || !bytes.Equal(buf, data[:len(buf)]) {
		t.Fatalf("first chunk: %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 256 {
			if err := bodylimit.Set(w, r, 2*size); !errors.Is(err, bodylimit.ErrBodyRead) {
				t.Errorf("set after read: %v", err)
				return
			}
			head, err := bodylimit.Peek(r, 16)
			var tooLarge *http.MaxBytesError
			if err != nil && !errors.Is(err, bodylimit.ErrBodyRead) && !errors.As(err, &tooLarge) {
				t.Errorf("concurrent peek: %v", err)
				return
			}
			clear(head)
		}
	})
	defer wg.Wait()
	total := len(buf)
	for {
		n, err := r.Body.Read(buf)
		if !bytes.Equal(buf[:n], data[total:total+n]) {
			t.Fatalf("corruption at offset %d", total)
		}
		total += n
		if err != nil {
			var tooLarge *http.MaxBytesError
			if !errors.As(err, &tooLarge) || tooLarge.Limit != size || total != size {
				t.Fatalf("read %d bytes, error %v", total, err)
			}
			break
		}
	}
}

type blockingBody struct {
	started chan struct{}
	closed  chan struct{}
}

func (b *blockingBody) Read([]byte) (int, error) {
	close(b.started)
	<-b.closed
	return 0, io.ErrClosedPipe
}

func (b *blockingBody) Close() error {
	close(b.closed)
	return nil
}

func TestCloseUnblocksReadAndPeek(t *testing.T) {
	for _, op := range []string{"read", "peek"} {
		t.Run(op, func(t *testing.T) {
			body := &blockingBody{make(chan struct{}), make(chan struct{})}
			w := httptest.NewRecorder()
			r := bodylimit.Apply(w, httptest.NewRequest("POST", "/", body), 64<<10)
			done := make(chan error, 1)
			go func() {
				if op == "peek" {
					_, err := bodylimit.Peek(r, 64<<10)
					done <- err
				} else {
					_, err := r.Body.Read(make([]byte, 4<<10))
					done <- err
				}
			}()
			timeout := time.After(5 * time.Second)
			select {
			case <-body.started:
			case <-timeout:
				t.Fatal("body did not start " + op)
			}
			if op == "read" {
				if _, err := bodylimit.Peek(r, 1); !errors.Is(err, bodylimit.ErrBodyRead) {
					t.Fatalf("peek during read: %v", err)
				}
				if err := bodylimit.Set(w, r, 1); !errors.Is(err, bodylimit.ErrBodyRead) {
					t.Fatalf("set during read: %v", err)
				}
			}
			closed := make(chan error, 1)
			go func() { closed <- r.Body.Close() }()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-timeout:
				t.Fatal("Close blocked during " + op)
			}
			select {
			case err := <-done:
				if !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("%s returned %v", op, err)
				}
			case <-timeout:
				t.Fatal("Close did not unblock " + op)
			}
		})
	}
}
