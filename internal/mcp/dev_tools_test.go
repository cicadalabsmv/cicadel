package mcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
)

func TestScrubReportPreservesTypedFields(t *testing.T) {
	t.Setenv("TEST_PASSWORD", "hidden&value")
	server, err := NewServer(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	got := server.scrubText(`{"code":"UI_STALE","secret_key_configured":true,"settings":[{"key":"APP_TOKEN","secret":true}],"secret":"never-return","key":"never-return","message":"hidden\u0026value","token":"never-return"}`)
	if !json.Valid([]byte(got)) || strings.Contains(got, "never-return") || strings.Contains(got, "hidden") || !strings.Contains(got, "UI_STALE") || !strings.Contains(got, "APP_TOKEN") || !strings.Contains(got, `"secret_key_configured": true`) {
		t.Fatal(got)
	}
}

func TestContentBlocks(t *testing.T) {
	data, err := json.Marshal([]ToolContent{{Type: "image", Data: "AQI=", MimeType: "image/png"}, {Type: "text", Text: "caption"}})
	if err != nil || string(data) != `[{"type":"image","data":"AQI=","mimeType":"image/png"},{"type":"text","text":"caption"}]` {
		t.Fatalf("%s: %v", data, err)
	}
}

func TestDevDiscoveryAndOfflineTools(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path, err := devcontrol.Path(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	client := startTestServer(t, dir, true)
	call := func(name string) string {
		t.Helper()
		result := decodeToolResult(t, client.request(1, "tools/call", map[string]any{"name": "cicadel_dev_" + name}))
		if result.IsError {
			t.Fatalf("%s: %+v", name, result)
		}
		return result.Content[0].Text
	}
	expectOffline := func(name string) {
		t.Helper()
		if got := call(name); got != `{"running":false,"hint":"Run: go tool cicadel dev"}` {
			t.Fatalf("%s: %s", name, got)
		}
	}
	for _, name := range []string{"status", "wait_ready", "logs", "errors", "requests", "restart"} {
		expectOffline(name)
	}
	token := "local-test-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Origin") != "http://"+r.Host || r.URL.Path != devcontrol.Prefix+"status" || r.Method != "GET" {
			t.Error("missing loopback headers or wrong route")
		}
		io.WriteString(w, `{"state":"ready","message":"local-test-token","seq":9007199254740993}`)
	}))
	defer srv.Close()
	d := devcontrol.Discovery{PID: 2147483647, URL: srv.URL, Token: token, Dir: dir}
	save := func() {
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	expectOffline("status") // A stale PID must fail even on a listening port.
	d.PID = os.Getpid()
	save()
	if runtime.GOOS != "windows" {
		if err = os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		expectOffline("status")
		if err = os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := call("status"); got != `{"message":"[redacted]","seq":9007199254740993,"state":"ready"}` {
		t.Fatal(got)
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+devcontrol.Prefix+"status", 302)
	}))
	defer redirect.Close()
	d.URL = redirect.URL
	save()
	expectOffline("status")
	d.URL = srv.URL
	save()
	srv.Close()
	expectOffline("status")
}

func TestDevArgumentValidation(t *testing.T) {
	client := startTestServer(t, t.TempDir(), true)
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"status", "wait", 1}, {"wait_ready", "min_gen", -1}, {"logs", "limit", "3"}, {"errors", "kind", nil}, {"requests", "path_prefix", false}, {"restart", "rebuild", "false"},
	} {
		resp := client.request(1, "tools/call", map[string]any{"name": "cicadel_dev_" + tc.name, "arguments": map[string]any{tc.key: tc.value}})
		if resp.Error == nil || resp.Error.Code != errCodeInvalidParams {
			t.Fatal(tc, resp)
		}
	}
}

func TestHTTPTransport(t *testing.T) {
	s, err := NewServer(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.HTTPHandler()
	const ping = `{"jsonrpc":"2.0","id":"a","method":"ping"}`
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"ping", ping, 200, `"id":"a","result":{}`},
		{"notify", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, ""},
		{"syntax", `{`, 400, `"code":-32700`},
		{"invalid", `{}`, 400, `"code":-32600`},
		{"multiple", ping + ping, 400, `"code":-32700`},
		{"batch", "[" + ping + "]", 400, `"code":-32600`},
		{"params", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, 200, `"code":-32602`},
		{"unknown", `{"jsonrpc":"2.0","id":1,"method":"wrong"}`, 200, `"code":-32601`},
		{"method", ping, 405, ""},
		{"type", ping, 415, ""},
		{"version", ping, 400, ""},
		{"accept", ping, 406, ""},
		{"limit", strings.Repeat(" ", maxHTTPBody) + ping, 413, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/mcp", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
			r.Header.Set("Accept", "application/json, text/event-stream")
			switch tc.name {
			case "method":
				r.Method = "GET"
			case "type":
				r.Header.Set("Content-Type", "text/plain")
			case "version":
				r.Header.Set("Mcp-Protocol-Version", "bogus")
			case "accept":
				r.Header.Set("Accept", "text/html")
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) || (tc.status == 202 && w.Body.Len() != 0) || (tc.status == 405 && w.Header().Get("Allow") != "POST") {
				t.Fatal(w.Code, w.Body)
			}
			if tc.want != "" && (!json.Valid(w.Body.Bytes()) || w.Header().Get("Content-Type") != "application/json") {
				t.Fatal(w.Header(), w.Body)
			}
		})
	}
}

func TestBrowserTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-token" || r.URL.RawQuery != "" {
			t.Error("invalid browser request")
		}
		switch r.URL.Path {
		case devcontrol.Prefix + "browser/screenshot", devcontrol.Prefix + "browser/interact":
			io.WriteString(w, `{"png":"AQI=","reports":[{"request_id":"test-token","http_status":200,"a11y_summary":{"forms":[{"has_csrf":true}]}}]}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	d := &devcontrol.Discovery{URL: srv.URL, Token: "test-token"}
	for _, allow := range []bool{false, true} {
		s, err := NewServer(Options{Dir: t.TempDir(), DevServer: d, AllowMutate: allow})
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range s.browserTools() {
			args := `{"path":"/"}`
			switch tool.def.Name {
			case "cicadel_dev_interact":
				args = `{"path":"/","steps":[{"action":"submit","selector":"form"}],"screenshot":true}`
			case "cicadel_dev_screenshot":
				for _, bad := range []string{`{"path":"file:///private"}`, `{"path":"/","steps":[{"action":"submit","selector":"form"}]}`, `{"path":"/","password":"secret"}`} {
					if _, rpc := tool.handler(t.Context(), json.RawMessage(bad)); rpc == nil {
						t.Fatal("unsafe request accepted")
					}
				}
			default:
				continue
			}
			got, rpc := tool.handler(t.Context(), json.RawMessage(args))
			if rpc != nil {
				t.Fatal(rpc)
			}
			if !allow && tool.def.Name == "cicadel_dev_interact" {
				if !got.IsError || !strings.Contains(got.Content[0].Text, "--allow-mutate") {
					t.Fatal(got)
				}
				continue
			}
			if got.IsError || len(got.Content) != 2 || got.Content[0].Data != "AQI=" || got.Content[0].MimeType != "image/png" || got.Content[1].Type != "text" || strings.Contains(got.Content[1].Text, d.Token) || !strings.Contains(got.Content[1].Text, `"has_csrf":true`) {
				t.Fatal(got)
			}
		}
	}
}
