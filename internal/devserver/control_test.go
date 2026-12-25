package devserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
)

func localRequest(method, name, body string) *http.Request {
	r := httptest.NewRequest(method, "http://localhost"+devPath+name, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Content-Type", "application/json")
	return r
}

func call(p *proxy, method, name, body string) *httptest.ResponseRecorder {
	r := localRequest(method, name, body)
	if name != "telemetry" {
		r.Header.Set("Authorization", "Bearer "+p.token)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

func TestStatusWakeAndSettle(t *testing.T) {
	for _, state := range []phase{ready, buildError, startupError} {
		p := newProxy(t.TempDir(), time.Second)
		synctest.Test(t, func(t *testing.T) {
			p.publish("localhost:1", assets{}, true)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- call(p, "GET", "status?wait=15s&min_gen=2&settle_ms=350", "") }()
			synctest.Wait()
			if len(done) > 0 {
				t.Fatal("returned before generation 2")
			}
			p.begin()
			p.publish("localhost:2", assets{}, true)
			time.Sleep(300 * time.Millisecond)
			if len(done) > 0 {
				t.Fatal("returned during settle interval")
			}
			p.begin()
			start := time.Now()
			if state == ready {
				p.publish("localhost:3", assets{}, true)
			} else {
				p.fail(&problem{State: state, Message: "broken"})
			}
			w := <-done
			var s statusReport
			if json.Unmarshal(w.Body.Bytes(), &s) != nil || s.State != state || s.TimedOut {
				t.Fatal(w.Body)
			}
			want := time.Duration(0)
			if state == ready {
				want = 350 * time.Millisecond
			}
			if elapsed := time.Since(start); elapsed != want {
				t.Fatalf("%s waited %s", state, elapsed)
			}
		})
	}
}

func TestDevAccess(t *testing.T) {
	p := newProxy(t.TempDir(), time.Second)
	t.Setenv("CICADEL_ALLOWED_HOSTS", "attacker.test")
	for _, name := range []string{"client.js", "client.css", "events", "telemetry", "status", "errors", "requests", "logs", "inspect", "clear", "restart", "mcp"} {
		method := "GET"
		if name == "telemetry" || name == "restart" || name == "mcp" || name == "clear" {
			method = "POST"
		}
		for _, attack := range []func(*http.Request){
			func(r *http.Request) { r.Host = "attacker.test" },
			func(r *http.Request) { r.RemoteAddr = "192.0.2.1:123" },
			func(r *http.Request) { r.Header.Set("Origin", "http://localhost:8888") },
			func(r *http.Request) { r.Header.Set("Origin", "null") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		} {
			r := localRequest(method, name, "")
			r.Header.Set("Authorization", "Bearer "+p.token)
			attack(r)
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatalf("%s: %d", name, w.Code)
			}
		}
		if name == "client.js" || name == "client.css" || name == "events" || name == "telemetry" {
			continue
		}
		for _, token := range []string{"", "Bearer invalid"} {
			r := localRequest(method, name, "")
			r.Header.Set("Authorization", token)
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Fatalf("%s: %d", name, w.Code)
			}
		}
	}
	if call(p, "POST", "restart", "").Code != 202 || len(p.restart) != 1 {
		t.Fatal("restart not queued")
	}
	if call(p, "GET", "clear", "").Code != 405 {
		t.Fatal("clear via GET")
	}
}

func TestDiscoveryAndCLI(t *testing.T) {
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
	cache, _ := os.UserCacheDir()
	path := filepath.Join(cache, "cicadel", "dev", fmt.Sprintf("%x.json", sha256.Sum256([]byte(root))))
	info, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) || strings.HasPrefix(path, root) {
		t.Fatal(info, err)
	}
	data, _ := os.ReadFile(path)
	var d devcontrol.Discovery
	if json.Unmarshal(data, &d) != nil || d.PID != os.Getpid() || d.Dir != root || d.Token != p.token || d.URL != srv.URL || d.StartedAt.IsZero() {
		t.Fatal("incorrect discovery metadata")
	}
	p.publish("localhost:1", assets{}, true)
	for _, kind := range []string{"error", "console.error", "fetch", "htmx:responseError"} {
		req, _ := http.NewRequest("POST", srv.URL+devPath+"telemetry", strings.NewReader(fmt.Sprintf(`{"type":%q,"url":"/bad?token=canary","message":"Cookie: canary","status":500}`, kind)))
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Content-Type", "application/json")
		response, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 204 {
			t.Fatal(response.Status)
		}
	}
	for _, args := range [][]string{{"errors", "--kind", "browser", "--since-seq", "0", "--limit", "50"}, {"status", "--wait", "--min-gen", "1", "--settle-ms", "1"}, {"logs", "--level", "error", "--stream", "app"}, {"requests", "--path-prefix", "/bad", "--status-min", "400"}} {
		var out bytes.Buffer
		if err := Command(t.Context(), append(args, "--dir", root, "--json"), &out); err != nil {
			t.Fatal(err)
		}
		if !json.Valid(out.Bytes()) || strings.Contains(out.String(), "canary") || strings.Contains(out.String(), p.token) {
			t.Fatal(out.String())
		}
		if args[0] == "errors" {
			for _, want := range []string{"error", "console.error", "fetch", "htmx:responseError", "[redacted]"} {
				if !strings.Contains(out.String(), want) {
					t.Fatal(out.String())
				}
			}
		}
	}
	cleanup()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestTelemetryLimitsAndClear(t *testing.T) {
	p := newProxy(t.TempDir(), time.Second)
	post := func(body string) int { return call(p, "POST", "telemetry", body).Code }
	if post(strings.Repeat("x", 16385)) != 413 || post("bad json") != 400 {
		t.Fatal("invalid size or JSON accepted")
	}
	if post(`{"type":"fetch","url":"http://localhost/_cicadel/dev/errors"}`) != 204 || len(p.history.browser.items) != 0 {
		t.Fatal("recursive telemetry")
	}
	for range 50 {
		if post(`{"type":"error","client":"a"}`) != 204 {
			t.Fatal("premature rate limit")
		}
	}
	if post(`{"type":"error","client":"a"}`) != 429 || post(`{"type":"error","client":"b"}`) != 204 {
		t.Fatal("missing per-tab throttling")
	}
	if call(p, "POST", "clear", "").Code != 204 || len(p.history.browser.items) != 0 {
		t.Fatal("clear")
	}
	post(`{"type":"console.warn","client":"b"}`)
	if p.history.browser.items[0].Seq != 52 {
		t.Fatal("clear reset the sequence")
	}
}

func TestScrubbedHistoryAndPanicCorrelation(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("DATABASE_URL", "postgres://user:db-canary@local/db")
	t.Setenv("CICADEL_SECRET_KEY", "key-canary")
	t.Setenv("SERVICE_TOKEN", "escaped&canary")
	write(t, filepath.Join(root, ".env"), "INVALID LINE\nOTHER=dotenv-canary\n")
	write(t, filepath.Join(root, "card_templ.go"), "package app\nfunc card(){\ncicadelui.Frame(\"card\",\"card.templ\",14,1,nil)\n}\n")
	p := newProxy(root, time.Second)
	child := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", r.URL.Path[1:])
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(500)
		io.WriteString(w, "<html><body>response-canary</body></html>")
	}))
	defer child.Close()
	p.publish(child.Listener.Addr().String(), assets{}, true)
	log := &logWriter{b: &p.history, dst: io.Discard, stream: "app"}
	slog.New(slog.NewJSONHandler(log, nil)).Info("escaped&canary")
	stack := fmt.Sprintf("main.card()\n\t%s:3 +0xf\nnet/http.server()\n\t/usr/lib/http.go:4 +0x1", filepath.Join(root, "card_templ.go"))
	for _, id := range []string{"early", "late"} {
		handler := slog.Handler(slog.NewJSONHandler(log, nil))
		if id == "late" {
			handler = slog.NewTextHandler(log, nil)
		}
		emit := func() {
			slog.New(handler).Error("request panic", "request_id", id, "panic", "boom key-canary dotenv-canary db-canary", "stack", stack)
		}
		if id == "early" {
			emit()
		}
		req := httptest.NewRequest("POST", "http://localhost/"+id+"?token=query-canary", strings.NewReader("body-canary"))
		req.Header.Set("Cookie", "sid=cookie-canary")
		req.Header.Set("Authorization", "Bearer bearer-canary")
		req.Header.Set("X-CSRF-Token", "csrf-canary")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), `data-status="500"`) {
			t.Fatal(w.Body)
		}
		if id == "late" {
			emit()
		}
	}
	for _, line := range []string{"Cookie: sid=cookie-canary", "Authorization: Bearer auth-canary", "X-CSRF-Token: csrf-canary", "GET /?password=password-canary", p.token, "key-canary"} {
		fmt.Fprint(log, line[:3])
		fmt.Fprintln(log, line[3:])
		p.history.log("build", line, p.history.cleaner())
	}
	if len(p.history.runtime.items) != 2 {
		t.Fatal("runtime history")
	}
	for _, f := range p.history.runtime.items {
		if f.Type != "panic" || len(f.Frames.App) != 1 || f.Frames.App[0].File != "card.templ" || f.Frames.App[0].Line != 14 || len(f.Frames.Framework) != 1 || !strings.Contains(f.Message, "boom") {
			t.Fatal(f)
		}
	}
	problem := diagnose(root, buildError, errors.New("key-canary\nCookie: session-canary"), "dotenv-canary db-canary\nAuthorization: auth-canary\nX-CSRF-Token: csrf-canary")
	p.fail(problem)
	for _, path := range []string{"logs", "requests", "errors", "status", "logs?stream=app&level=error", "requests?status_min=500&path_prefix=/early", "errors?kind=runtime&limit=1"} {
		w := call(p, "GET", path, "")
		if w.Code != 200 || strings.Contains(w.Body.String(), "canary") || strings.Contains(w.Body.String(), p.token) {
			t.Fatal(path, w.Body)
		}
		switch {
		case strings.HasPrefix(path, "logs?"):
			if strings.Count(w.Body.String(), `"seq":`) != 2 || strings.Contains(w.Body.String(), `"stream":"build"`) {
				t.Fatal(w.Body)
			}
		case strings.HasPrefix(path, "requests?"):
			if !strings.Contains(w.Body.String(), "/early") || strings.Contains(w.Body.String(), "/late") || !strings.Contains(w.Body.String(), `"duration_ms":`) || strings.Contains(w.Body.String(), `"bytes":0`) {
				t.Fatal(w.Body)
			}
		case strings.HasPrefix(path, "errors?"):
			if strings.Contains(w.Body.String(), "/early") || !strings.Contains(w.Body.String(), "/late") {
				t.Fatal(w.Body)
			}
		}
	}
	w := httptest.NewRecorder()
	problem.serve(w, httptest.NewRequest("GET", "/", nil))
	if strings.Contains(w.Body.String(), "canary") {
		t.Fatal(w.Body)
	}
	for range 520 {
		p.history.log("app", "entry", p.history.cleaner())
	}
	if len(p.history.logs.items) != 512 {
		t.Fatal("unbounded logs")
	}
}

func TestInspectPerGeneration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	p := newProxy(t.TempDir(), time.Second)
	p.binary = filepath.Join(p.root, "describe")
	if err := os.WriteFile(p.binary, []byte(`#!/bin/sh
test "$1 $2" = "describe --json" || exit 1
echo run >> count
echo '{"routes":["/hello"],"password":"canary"}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		p.publish("localhost:1", assets{}, true)
		for range 2 {
			w := call(p, "GET", "inspect", "")
			if w.Code != 200 || strings.Contains(w.Body.String(), "canary") || !strings.Contains(w.Body.String(), "/hello") {
				t.Fatal(w.Body)
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(p.root, "count")); err != nil || string(data) != "run\nrun\n" {
		t.Fatal(string(data), err)
	}
}

func TestBrowserClient(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	cmd := exec.CommandContext(t.Context(), node, "testdata/client.cjs")
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
}
