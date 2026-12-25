package devserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
	"github.com/cicadalabsmv/cicadel/internal/mcp"
)

func mcpCall(name, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cicadel_dev_%s","arguments":%s}}`, name, args)
}

func toolText(t *testing.T, body string, wantError bool) string {
	t.Helper()
	var frame struct{ Result mcp.CallToolResult }
	if err := json.Unmarshal([]byte(body), &frame); err != nil || frame.Result.IsError != wantError || len(frame.Result.Content) != 1 {
		t.Fatalf("unexpected MCP response: %s (%v)", body, err)
	}
	text := frame.Result.Content[0].Text
	if !wantError && !json.Valid([]byte(text)) {
		t.Fatalf("invalid JSON tool response: %s", text)
	}
	return text
}

func stdioDev(t *testing.T, root, name, args string, allow bool) string {
	t.Helper()
	flags := []string{"--dir", root}
	if allow {
		flags = append(flags, "--allow-mutate")
	}
	var out bytes.Buffer
	if err := mcp.Command(t.Context(), flags, strings.NewReader(mcpCall(name, args)+"\n"), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	return toolText(t, out.String(), name == "restart" && !allow)
}

func postMCP(t *testing.T, d devcontrol.Discovery, body string, want int) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", d.URL+devPath+"mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Origin", d.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	if d.Token != "" {
		req.Header.Set("Authorization", "Bearer "+d.Token)
	}
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want || (want == 202 && len(data) != 0) {
		t.Fatal(res.Status, err, string(data))
	}
	if want == 200 && (res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Mcp-Protocol-Version") != "2025-06-18" || !json.Valid(data) || strings.Contains(string(data), d.Token)) {
		t.Fatal("invalid MCP response headers, JSON or leaked credential")
	}
	return string(data)
}

func TestMCPHTTPAccessAndMutation(t *testing.T) {
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprintf("allow=%t", allow), func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			p := newProxy(root, time.Second)
			p.allowMutate = allow
			srv := httptest.NewUnstartedServer(p)
			cleanup, err := p.discover(srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			srv.Start()
			defer srv.Close()
			d, err := devcontrol.Discover(root)
			if err != nil {
				t.Fatal(err)
			}
			cleanup() // HTTP must stay pinned even when discovery has been replaced.
			for _, token := range []string{"", "wrong"} {
				bad := d
				bad.Token = token
				postMCP(t, bad, mcpCall("restart", "{}"), 401)
			}
			init := postMCP(t, d, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, 200)
			if !strings.Contains(init, `"protocolVersion":"2025-06-18"`) {
				t.Fatal(init)
			}
			postMCP(t, d, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202)
			list := postMCP(t, d, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, 200)
			if !strings.Contains(list, "cicadel_describe") || !strings.Contains(list, "cicadel_dev_wait_ready") {
				t.Fatal(list)
			}
			if !allow {
				for _, call := range []string{`{"name":"cicadel_generate","arguments":{"dry_run":false}}`, `{"name":"cicadel_verify","arguments":{"check_only":false}}`} {
					got := postMCP(t, d, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+call+`}`, 200)
					if !strings.Contains(toolText(t, got, true), "--allow-mutate") {
						t.Fatal(got)
					}
				}
			}
			got := toolText(t, postMCP(t, d, mcpCall("restart", "{}"), 200), !allow)
			if allow {
				if len(p.restart) != 1 || <-p.restart != full || !strings.Contains(got, "accepted") {
					t.Fatal(got)
				}
			} else if len(p.restart) > 0 || !strings.Contains(got, "--allow-mutate") {
				t.Fatal(got)
			}
		})
	}
}

func TestMCPDevLoop(t *testing.T) {
	root := project(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("APP_SECRET", "env-value")
	write(t, filepath.Join(root, ".env"), "OTHER=dotenv-value\n")
	source := strings.Replace(application, "time.Sleep", `fmt.Println("level=error app-started env-value dotenv-value")
 http.HandleFunc("/broken",func(w http.ResponseWriter,r *http.Request){
 fmt.Println("level=error request_id=test-id panic=env-value stack=example")
 w.Header().Set("X-Request-ID","test-id")
 w.WriteHeader(500)
 })
 time.Sleep`, 1)
	main := filepath.Join(root, "manage.go")
	write(t, main, source)
	log := &events{changed: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Command(ctx, []string{"--dir", root, "--addr", "127.0.0.1:0", "--allow-mutate", "--shutdown-timeout", "1s"}, log)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	log.wait(t, "listening on")
	d, err := devcontrol.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	call := func(name, args string, want ...string) string {
		t.Helper()
		text := stdioDev(t, root, name, args, false)
		for _, secret := range []string{"env-value", "dotenv-value", "query-canary", d.Token} {
			if strings.Contains(text, secret) {
				t.Fatal("secret leaked by", name)
			}
		}
		for _, part := range want {
			if !strings.Contains(text, part) {
				t.Fatalf("%s: missing %q in %s", name, part, text)
			}
		}
		return text
	}
	var first, second statusReport
	status := call("wait_ready", `{"min_gen":1,"timeout_sec":60,"settle_ms":20}`, `"state":"ready"`)
	if json.Unmarshal([]byte(status), &first) != nil || first.ChildPID <= 0 || first.ReadyGeneration != 1 {
		t.Fatal(status)
	}
	call("wait_ready", `{"min_gen":2,"timeout_sec":1}`, `"timed_out":true`, `"ready_generation":1`)
	fetch(t, d.URL+"/broken?key=query-canary", "", 500)
	res, err := http.Post(d.URL+devPath+"telemetry", "application/json", strings.NewReader(`{"type":"error","url":"/broken","message":"browser-failed env-value"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatal(res.Status)
	}
	call("status", "{}", `"running":true`, `"browser":1`, `"runtime":1`)
	call("logs", `{"level":"error","stream":"app","since_seq":0}`, "app-started", "[redacted]")
	call("requests", `{"path_prefix":"/bro","status_min":500,"limit":1}`, `"status":500`, `"path":"/broken"`)
	call("requests", `{"since_seq":9999}`, `"requests":[]`)
	call("errors", `{"kind":"browser","limit":1}`, "browser-failed", "[redacted]")
	call("errors", `{"kind":"runtime"}`, `"type":"panic"`, "[redacted]")
	call("restart", `{"clear_buffers":true}`, "--allow-mutate")
	call("errors", "{}", "browser-failed")
	if got := stdioDev(t, root, "restart", `{"rebuild":false,"clear_buffers":true}`, true); !strings.Contains(got, "accepted") {
		t.Fatal(got)
	}
	status = call("wait_ready", `{"min_gen":2}`, `"state":"ready"`)
	if json.Unmarshal([]byte(status), &second) != nil || second.ChildPID == first.ChildPID || second.ReadyGeneration != 2 {
		t.Fatal(status)
	}
	call("errors", "{}", `"errors":[]`)
	if strings.Contains(call("logs", `{"stream":"build"}`), "Building application.") {
		t.Fatal("unexpected recompile")
	}
	toolText(t, postMCP(t, d, mcpCall("restart", `{"rebuild":true}`), 200), false)
	status = toolText(t, postMCP(t, d, mcpCall("wait_ready", `{"min_gen":3}`), 200), false)
	if !strings.Contains(status, `"ready_generation":3`) {
		t.Fatal(status)
	}
	call("logs", `{"stream":"build"}`, "Building application.")
	write(t, main, source+"\nvar bad = absent\n")
	call("wait_ready", `{"min_gen":4,"settle_ms":60000}`, "build_error", "absent")
	call("errors", `{"kind":"build"}`, "absent")
}
