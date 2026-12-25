package cicadeltest

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/httpcache"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/compress"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/timeouts"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestChainOrderAndNilSkipping(t *testing.T) {
	var order []string
	step := func(label string) cicadel.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, "before:"+label)
				next.ServeHTTP(w, r)
				order = append(order, "after:"+label)
			})
		}
	}

	chained := cicadel.Chain(step("a"), nil, step("b"), step("c"))
	h := chained(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		order = append(order, "handler")
		response.NoContent(w)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	want := "before:a,before:b,before:c,handler,after:c,after:b,after:a"
	if got := strings.Join(order, ","); got != want {
		t.Fatalf("order = %q, want %q", got, want)
	}
}

func TestAllowedHostsWildcardAndCaseInsensitivity(t *testing.T) {
	s := settings.Defaults()
	s.AllowedHosts = []string{".example.com", "Exact.Test"}
	app, err := cicadel.New(s, []cicadel.App{{
		Name: "hosts",
		Routes: []urls.Route{
			urls.Path("GET", "/ping", "hosts:ping", func(w http.ResponseWriter, _ *http.Request) {
				_ = response.Text(w, http.StatusOK, "pong")
			}),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	for _, host := range []string{"example.com", "sub.example.com", "SUB.EXAMPLE.COM:443", "exact.test"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "https://"+host+"/ping", nil)
		app.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("host %q got %d, want 200", host, w.Code)
		}
	}
	for _, host := range []string{"evil-example.com", "sub.exact.test", "other.test"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "https://"+host+"/ping", nil)
		app.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("host %q got %d, want 400", host, w.Code)
		}
	}
}

// TestStreamingAndTimeoutsThroughFullMiddlewareStack verifies on a real live
// HTTP server that observability.Middleware, errorpages.Middleware,
// compress.Gzip, response.Conditional, and httpcache.Middleware all preserve
// http.ResponseController unwrapping (timeouts.Write) and unbuffered SSE
// streaming with prompt cancellation on client disconnect.
func TestStreamingAndTimeoutsThroughFullMiddlewareStack(t *testing.T) {
	s := apptest.LiveSettings()
	s.WriteTimeout = 150 * time.Millisecond

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var events []observability.Event
	obsMW := observability.Middleware(logger, func(_ context.Context, e observability.Event) {
		events = append(events, e)
	})
	errMW := errorpages.Middleware(errorpages.Options{Logger: logger})
	gzipMW, err := compress.Gzip(compress.Config{MinBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	cacheClient := apptest.NewCache(t)
	cacheMW, err := httpcache.Middleware(cacheClient, httpcache.Config{TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	condMW := response.Conditional(1 << 20)

	streamProceed := make(chan struct{})
	clientDisconnected := make(chan struct{})
	var deadlineErr error

	app := apptest.New(t, s, []cicadel.App{{
		Name: "live",
		Routes: []urls.Route{
			urls.Path("GET", "/sse", "live:sse", timeouts.Write(5*time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Confirm ResponseController reaches the live connection
				// through every middleware wrapper.
				deadlineErr = timeouts.SetWrite(w, 5*time.Second)
				_ = response.SSE(w, r, func(sw *response.SSEWriter) error {
					if err := sw.Send(response.SSEEvent{
						ID:    "1",
						Event: "tick",
						Data:  "first:" + response.LastEventID(r),
					}); err != nil {
						return err
					}
					select {
					case <-streamProceed:
					case <-r.Context().Done():
						return r.Context().Err()
					}
					// Wait beyond settings.WriteTimeout (150ms) to prove
					// timeouts.Write actually extended the socket deadline.
					time.Sleep(220 * time.Millisecond)
					if err := sw.Send(response.SSEEvent{
						ID:    "2",
						Event: "tick",
						Data:  "second",
					}); err != nil {
						return err
					}
					<-r.Context().Done()
					close(clientDisconnected)
					return r.Context().Err()
				})
			})).ServeHTTP),
		},
	}}, cicadel.Chain(obsMW, errMW, gzipMW, condMW, cacheMW))

	// Ensure cacheClient isn't unused if anything changes.
	var _ *cache.Client = cacheClient

	srv := apptest.StartServer(t, app)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/sse", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Last-Event-ID", "0")

	resp, err := srv.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("SSE stream must not be gzip-buffered, got Content-Encoding=%q", enc)
	}

	reader := bufio.NewReader(resp.Body)
	readEvent := func() string {
		t.Helper()
		var lines []string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("reading SSE frame: %v (got %v)", err, lines)
			}
			if line == "\n" {
				return strings.Join(lines, "")
			}
			lines = append(lines, line)
		}
	}

	ev1 := readEvent()
	if !strings.Contains(ev1, "id: 1\n") || !strings.Contains(ev1, "event: tick\n") || !strings.Contains(ev1, "data: first:0\n") {
		t.Fatalf("unexpected first SSE event: %q", ev1)
	}

	// Release second event (which sleeps past the 150ms default WriteTimeout).
	close(streamProceed)
	ev2 := readEvent()
	if !strings.Contains(ev2, "id: 2\n") || !strings.Contains(ev2, "data: second\n") {
		t.Fatalf("unexpected second SSE event: %q", ev2)
	}

	// Cancel client request and verify server handler exits promptly.
	cancel()
	select {
	case <-clientDisconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("server SSE handler did not observe client disconnect")
	}

	if deadlineErr != nil {
		t.Fatalf("timeouts.SetWrite failed through middleware stack: %v", deadlineErr)
	}
}
