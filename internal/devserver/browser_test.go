package devserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/internal/mcp"
)

func TestBrowserCLIValidation(t *testing.T) {
	for _, args := range [][]string{
		{"browser"},
		{"screenshot", "/", "--viewport", "bad"},
		{"snapshot", "file:///etc/hosts"},
		{"screenshot", "/", "--as", "user", "--login-email", "x"},
		{"check-page"},
		{"interact", "/", "--steps", "[]"},
		{"snapshot", "/", "--login-email", "user", "--login-password-env", "MISSING_TEST_BROWSER_PASSWORD"},
	} {
		if err := Command(t.Context(), args, io.Discard); err == nil {
			t.Fatal(args)
		}
	}
}

func TestBrowserAccess(t *testing.T) {
	p := newProxy(t.TempDir(), time.Second)
	for _, op := range []string{"screenshot", "snapshot", "check", "interact"} {
		for _, tc := range []struct {
			token, origin, method string
			status                int
		}{
			{"", "", "POST", 401}, {p.token, "http://example.org", "POST", 403}, {p.token, "", "GET", 405}, {p.token, "", "POST", 400},
		} {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1:8000"+devPath+"browser/"+op, strings.NewReader("{}"))
			req.RemoteAddr = "127.0.0.1:5000"
			req.Header.Set("Authorization", "Bearer "+tc.token)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatal(op, w.Code, tc)
			}
		}
	}
}

func TestLiveBrowserControl(t *testing.T) {
	t.Setenv("CICADEL_DEV_AUTH", "1")
	if _, err := devbrowser.FindChrome(""); errors.Is(err, devbrowser.ErrNoChrome) {
		t.Skip(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := newProxy(root, time.Second)
	srv := httptest.NewUnstartedServer(p)
	cleanup, err := p.discover(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	srv.Start()
	defer srv.Close()
	defer p.browser.Close()
	d, err := devcontrol.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Request-ID", "request-test-123")
		w.WriteHeader(500)
		fmt.Fprint(w, `<!doctype html><html><body><h1>Demo</h1><script>console.error('example')</script></body></html>`)
	}))
	defer app.Close()
	timer := time.AfterFunc(50*time.Millisecond, func() { p.publish(app.Listener.Addr().String(), assets{}, false) })
	defer timer.Stop()
	var out bytes.Buffer
	file := filepath.Join(root, "page.png")
	if err = Command(t.Context(), []string{"screenshot", "/", "--dir", root, "--viewport", "640x480", "--dpr", "2", "--out", file, "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var report devbrowser.Report
	if err = json.Unmarshal(out.Bytes(), &report); err != nil || report.Status != 500 || report.RequestID != "request-test-123" || len(report.ServerErrors) != 1 || len(report.Console) == 0 {
		t.Fatal(out.String(), err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, e := png.DecodeConfig(bytes.NewReader(data)); e != nil || cfg.Width != 1280 || cfg.Height != 960 {
		t.Fatal(cfg, e)
	}
	body := postMCP(t, d, mcpCall("screenshot", `{"path":"/","full_page":true}`), 200)
	var frame struct{ Result mcp.CallToolResult }
	if json.Unmarshal([]byte(body), &frame) != nil || len(frame.Result.Content) != 2 {
		t.Fatal(body[:min(len(body), 300)])
	}
	blocks := frame.Result.Content
	if blocks[0].MimeType != "image/png" || blocks[0].Type != "image" || !strings.HasPrefix(blocks[0].Data, "iVBOR") || blocks[1].Type != "text" || !strings.Contains(blocks[1].Text, "request-test-123") {
		t.Fatal("bad MCP blocks")
	}
	out.Reset()
	if err = Command(t.Context(), []string{"check-page", "/", "/two", "--dir", root, "--viewport", "desktop,mobile", "--json"}, &out); err == nil || strings.Count(out.String(), `"http_status":500`) != 4 {
		t.Fatal(out.String(), err)
	}
}

func TestBrowserHTMX(t *testing.T) {
	if _, err := devbrowser.FindChrome(""); errors.Is(err, devbrowser.ErrNoChrome) {
		t.Skip(err)
	}
	mux := http.NewServeMux()
	mux.Handle(htmx.ScriptPath, htmx.Handler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<!doctype html><script src="%s" defer></script>
 <form hx-post="/save" hx-target="#result" hx-swap="innerHTML">
 <input name="city"><select name="unit"><option>C<option>F</select>
 <input type="hidden" name="csrf_token" value="demo"></form><div id="result"></div>`, htmx.ScriptPath)
	})
	mux.HandleFunc("POST /save", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("HX-Request") == "" || r.FormValue("city") != "Paris" || r.FormValue("unit") != "F" || r.FormValue("csrf_token") != "demo" {
			t.Error("unexpected htmx submission")
		}
		fmt.Fprint(w, `<div role="alert">Saved</div>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var out bytes.Buffer
	err := Command(t.Context(), []string{"interact", srv.URL + "/", "--json", "--steps", `[
 {"action":"fill","selector":"input","value":"Paris"},
 {"action":"select","selector":"select","value":"F"},
 {"action":"submit","selector":"form"},
 {"action":"wait_selector","selector":"#result [role=alert]"}]`}, &out)
	var report devbrowser.Report
	if err != nil || json.Unmarshal(out.Bytes(), &report) != nil || len(report.Steps) != 4 || len(report.Summary.Alerts) != 1 || report.Summary.Alerts[0] != "Saved" {
		t.Fatal(err, out.String())
	}
}
