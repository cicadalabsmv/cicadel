package timeouts_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/timeouts"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

const (
	serverTimeout = 100 * time.Millisecond
	slowWork      = 3 * serverTimeout
)

// slow writes its answer after the server's write timeout has passed.
func slow(w http.ResponseWriter, r *http.Request) {
	time.Sleep(slowWork)
	_, _ = io.WriteString(w, "done")
}

// readBody echoes the request body, which the client sends after the server's
// read timeout has passed.
func readBody(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read failed", http.StatusBadRequest)
		return
	}
	_, _ = w.Write(body)
}

// serve runs a real Application through Serve, so the http.Server carries
// settings.WriteTimeout and settings.ReadTimeout, behind the framework's
// response-writer wrappers.
func serve(t *testing.T) string {
	t.Helper()
	s := settings.Defaults()
	s.AllowedHosts = []string{"127.0.0.1"}
	s.WriteTimeout = serverTimeout
	s.ReadTimeout = serverTimeout
	logs := slog.New(slog.NewTextHandler(io.Discard, nil))
	routes := []urls.Route{
		urls.Path("GET", "/default", "jobs:default", slow),
		{Method: "GET", Path: "/chat", Name: "jobs:chat", Handler: timeouts.Write(5 * time.Second)(http.HandlerFunc(slow))},
		{Method: "GET", Path: "/export", Name: "jobs:export", Handler: timeouts.Write(0)(http.HandlerFunc(slow))},
		urls.Path("GET", "/inline", "jobs:inline", func(w http.ResponseWriter, r *http.Request) {
			if err := timeouts.SetWrite(w, 5*time.Second); err != nil {
				t.Error(err)
			}
			slow(w, r)
		}),
		urls.Path("POST", "/upload-default", "jobs:upload-default", readBody),
		{Method: "POST", Path: "/upload", Name: "jobs:upload", Handler: timeouts.Read(5 * time.Second)(timeouts.Write(5 * time.Second)(http.HandlerFunc(readBody)))},
	}
	app, err := cicadel.New(s, []cicadel.App{{Name: "jobs", Routes: routes}},
		observability.Middleware(logs, nil),
		errorpages.Middleware(errorpages.Options{Logger: logs}))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return "http://" + listener.Addr().String()
}

func get(base, path string) (string, error) {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get(base + path)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return string(body), err
}

// slowPost sends the request headers at once and the body after the server's
// read timeout has passed.
func slowPost(base, path string) (string, error) {
	reader, writer := io.Pipe()
	go func() {
		time.Sleep(slowWork)
		_, _ = io.WriteString(writer, "payload")
		_ = writer.Close()
	}()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Post(base+path, "text/plain", reader)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", &statusError{res.StatusCode}
	}
	body, err := io.ReadAll(res.Body)
	return string(body), err
}

type statusError struct{ code int }

func (e *statusError) Error() string { return http.StatusText(e.code) }

func TestWriteOverridesServerTimeoutForOneRoute(t *testing.T) {
	base := serve(t)
	if body, err := get(base, "/default"); err == nil {
		t.Fatalf("default route outlived the write timeout: %q", body)
	}
	for _, path := range []string{"/chat", "/export", "/inline"} {
		body, err := get(base, path)
		if err != nil || body != "done" {
			t.Fatalf("%s: %q %v", path, body, err)
		}
	}
	// The override lasts for one request: the default route still times out.
	if body, err := get(base, "/default"); err == nil {
		t.Fatalf("default route outlived the write timeout after an override: %q", body)
	}
}

func TestReadOverridesServerTimeoutForOneRoute(t *testing.T) {
	base := serve(t)
	if body, err := slowPost(base, "/upload-default"); err == nil {
		t.Fatalf("default route read past the read timeout: %q", body)
	}
	if body, err := slowPost(base, "/upload"); err != nil || body != "payload" {
		t.Fatalf("upload: %q %v", body, err)
	}
}

func TestWithoutConnection(t *testing.T) {
	w := httptest.NewRecorder()
	timeouts.Write(time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Body.String() != "ok" {
		t.Fatal(w.Body.String())
	}
	if err := timeouts.SetRead(httptest.NewRecorder(), time.Second); err == nil {
		t.Fatal("recorder reported a read deadline")
	}
}

func TestNegativeDurationPanics(t *testing.T) {
	for name, build := range map[string]func(){
		"Write": func() { timeouts.Write(-time.Second) },
		"Read":  func() { timeouts.Read(-time.Second) },
	} {
		func() {
			defer func() {
				if v := recover(); v == nil || !strings.Contains(v.(string), "negative") {
					t.Errorf("%s: %v", name, v)
				}
			}()
			build()
		}()
	}
}
