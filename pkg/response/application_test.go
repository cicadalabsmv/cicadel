package response_test

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// TestDownloadsAndStreamsThroughApplication serves a download and a stream
// from handlers routed by a real Application over TLS, checking that Range
// requests and per-write flushing survive the application's middleware.
func TestDownloadsAndStreamsThroughApplication(t *testing.T) {
	s := settings.Defaults()
	s.AllowedHosts = []string{"example.com"}
	s.HSTSSeconds = settings.HSTSYear
	s.ContentSecurityPolicy = settings.DefaultContentSecurityPolicy
	release := make(chan struct{})
	download := func(w http.ResponseWriter, r *http.Request) {
		response.File(w, r, "../Q1 ދިވެހި\r\nreport.csv", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), strings.NewReader("id,name\n1,Ali\n"))
	}
	stream := func(w http.ResponseWriter, r *http.Request) {
		if err := response.Stream(w, "text/event-stream", func(out io.Writer) error {
			if _, err := io.WriteString(out, "data: first\n\n"); err != nil {
				return err
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return r.Context().Err()
			}
			_, err := io.WriteString(out, "data: second\n\n")
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	app, err := cicadel.New(s, []cicadel.App{{Name: "files", Routes: urls.Include("/files", "files",
		urls.Path("GET", "/report/", "report", download),
		urls.Path("GET", "/events/", "events", stream),
	)}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(app)
	defer srv.Close()
	get := func(path string, headers map[string]string) *http.Response {
		r, _ := http.NewRequest("GET", srv.URL+path, nil)
		r.Host = "example.com"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	res := get("/files/report/", map[string]string{"Range": "bytes=8-"})
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	h := res.Header
	if res.StatusCode != 206 || string(body) != "1,Ali\n" || !strings.HasPrefix(h.Get("Content-Type"), "text/csv") || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Disposition") != `attachment; filename="Q1 ______report.csv"; filename*=UTF-8''Q1%20%DE%8B%DE%A8%DE%88%DE%AC%DE%80%DE%A8report.csv` {
		t.Fatal(res.StatusCode, h, string(body))
	}

	res = get("/files/events/", nil)
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatal(res.StatusCode, res.Header)
	}
	lines := bufio.NewReader(res.Body)
	// The handler is blocked until release closes, so this line can only
	// arrive if the first write was flushed.
	if line, err := lines.ReadString('\n'); err != nil || line != "data: first\n" {
		t.Fatal(line, err)
	}
	close(release)
	rest, _ := io.ReadAll(lines)
	if string(rest) != "\ndata: second\n\n" {
		t.Fatal(string(rest))
	}
}
