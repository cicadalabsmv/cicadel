package errorpages_test

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
)

func assertNoLeaks(t *testing.T, res result, debug bool) {
	t.Helper()
	for _, bad := range []string{"canary", "<script", "<style", "style="} {
		if strings.Contains(res.body, bad) {
			t.Fatalf("unsafe debug=%v %s", debug, res.body)
		}
	}
}

func TestDebugPanicPage(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://me:db-canary@local/db")
	t.Setenv("CICADEL_SECRET_KEY", "signing-canary")
	log := slog.New(slog.DiscardHandler)
	for _, debug := range []bool{false, true} {
		opts := errorpages.Options{Debug: debug, Logger: log}
		h := observability.Middleware(log, nil)(observability.QueryStatsMiddleware(observability.QueryStatsOptions{})(errorpages.Middleware(opts)(http.HandlerFunc(panicHandler))))
		headers := map[string]string{"Accept": "text/html", "Authorization": "Bearer auth-canary", "Cookie": "sid=cookie-canary", "X-CSRF-Token": "csrf-canary", "X-Hint": "visible"}
		res := serve(t, h, "GET", "/example?token=query-canary&page=blue", headers)
		if res.status != 500 {
			t.Fatal(res)
		}
		assertNoLeaks(t, res, debug)
		if id := res.header.Get("X-Request-ID"); id == "" || !strings.Contains(res.body, id) {
			t.Fatal(res)
		}
		for _, want := range []string{"failed &lt;script&gt;", "GET /example", "Application frames", "Framework and standard library", "debug_test.go", "source excerpt marker", "<details", "[redacted]", "X-Hint: visible", "Cookie: [redacted]", "Authorization: [redacted]", "X-Csrf-Token: [redacted]", "page: blue", "SQL", "5ms total", "7 rows"} {
			if strings.Contains(res.body, want) != debug {
				t.Fatalf("debug=%v, %q: %s", debug, want, res.body)
			}
		}
		headers["HX-Request"] = "true"
		headers["HX-Request-Type"] = "partial"
		partial := serve(t, h, "GET", "/example", headers)
		if partial.status != 500 || partial.header.Get("HX-Reswap") != "none" || partial.body != "Server error\n" {
			t.Fatal(partial)
		}
	}
}

func TestDebugHandled500DoesNotEchoResponseBody(t *testing.T) {
	h := errorpages.Middleware(errorpages.Options{Debug: true})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "private response", 500) }))
	res := serve(t, h, "GET", "/handled", browser)
	if !strings.Contains(res.body, "GET /handled") || strings.Contains(res.body, "private response") || res.header.Get("Cache-Control") != "no-store" {
		t.Fatal(res)
	}
}

func panicHandler(w http.ResponseWriter, r *http.Request) {
	stats, _ := observability.QueryStatsFrom(r.Context())
	stats.Record(5*time.Millisecond, 7, true, false)
	// source excerpt marker
	panic("failed <script> " + os.Getenv("DATABASE_URL") + " " + os.Getenv("CICADEL_SECRET_KEY") + " " + r.URL.Query().Get("token"))
}
