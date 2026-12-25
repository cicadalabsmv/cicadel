package devserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/internal/devserver/devcontrol"
)

const application = `package main

import ("fmt";"net/http";"os";"time")
func main(){
 if config,_:=os.ReadFile(".env");string(config)=="OTHER=dotenv-value\nBROKEN=yes\n"{
    fmt.Println("opening database")
    fmt.Fprintln(os.Stderr,"startup refused dotenv-value env-value")
    os.Exit(1)
 }
 time.Sleep(100*time.Millisecond)
 addr:=os.Getenv("CICADEL_ADDRESS")
 http.HandleFunc("/",func(w http.ResponseWriter,r *http.Request){fmt.Fprint(w,"first ",addr)})
 panic(http.ListenAndServe(addr,nil))
}
`

func project(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "go.mod"), "module example.com/devtest\n\ngo 1.26.12\n")
	write(t, filepath.Join(root, "manage.go"), application)
	return root
}

func stream(t *testing.T, base string) func(string) event {
	t.Helper()
	client := http.Client{Timeout: 90 * time.Second}
	res, err := client.Get(base + devPath + "events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(res.Header)
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(nil, 2<<20)
	return func(want string) event {
		t.Helper()
		var e event
		if !scanner.Scan() || scanner.Text() != "event: "+want {
			t.Fatalf("want %s, got %q (%v)", want, scanner.Text(), scanner.Err())
		}
		if !scanner.Scan() {
			t.Fatal(scanner.Err())
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &e); err != nil {
			t.Fatal(err)
		}
		if !scanner.Scan() || scanner.Text() != "" {
			t.Fatal("missing event boundary")
		}
		return e
	}
}

func fetch(t *testing.T, url, accept string, status int) (string, http.Header) {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", accept)
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		t.Fatalf("%s: %v %s", res.Status, err, body)
	}
	return string(body), res.Header
}

func TestPublicListenerRebuildAndRecovery(t *testing.T) {
	root, err := filepath.EvalSymlinks(project(t))
	if err != nil {
		t.Fatal(err)
	}
	framework, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "go.work")
	write(t, work, fmt.Sprintf("go 1.26.12\nuse (\n%q\n%q\n)\n", root, framework))
	t.Setenv("GOWORK", work)
	t.Setenv("CICADEL_ADDRESS", "0.0.0.0:0")
	t.Setenv("APP_SECRET", "env-value")
	write(t, filepath.Join(root, ".env"), "OTHER=dotenv-value\n")
	linked := filepath.Join(t.TempDir(), "linked")
	if err = os.Symlink(root, linked); err != nil {
		t.Fatal(err)
	}
	log := &events{changed: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Command(ctx, []string{"--dir", linked, "--addr", "127.0.0.1:0", "--interval", "15ms", "--shutdown-timeout", "1s", "--hold-timeout", "30s"}, log)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("dev did not stop")
		}
		if t.Failed() {
			log.mu.Lock()
			t.Log(log.data.String())
			log.mu.Unlock()
		}
	})
	log.wait(t, "listening on")
	log.mu.Lock()
	base := strings.Fields(log.data.String())[4]
	log.mu.Unlock()
	next := stream(t, base)
	initial := next("connected")
	first, _ := fetch(t, base, "", 200)
	if !strings.HasPrefix(first, "first 127.0.0.1:") || strings.HasSuffix(first, strings.TrimPrefix(base, "http://")) {
		t.Fatal(first)
	}
	if initial.State != ready {
		next("reload")
		next("ready")
	}

	path, err := devcontrol.Path(root)
	if err != nil {
		t.Fatal(err)
	}
	dataFile, err := os.ReadFile(path)
	var d devcontrol.Discovery
	if err != nil || json.Unmarshal(dataFile, &d) != nil || d.URL != base {
		t.Fatal("dev discovery unavailable", err)
	}
	restart, err := http.NewRequest("POST", base+devPath+"restart", nil)
	if err != nil {
		t.Fatal(err)
	}
	restart.Header.Set("Authorization", "Bearer "+d.Token)
	response, err := http.DefaultClient.Do(restart)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 202 {
		t.Fatal(response.Status)
	}
	next("rebuilding")
	next("reload")
	next("ready")
	var status strings.Builder
	if err := Command(t.Context(), []string{"status", "--dir", linked, "--wait", "--min-gen", "2", "--json"}, &status); err != nil || !strings.Contains(status.String(), `"ready_generation":2`) {
		t.Fatal(status.String(), err)
	}

	main := filepath.Join(root, "manage.go")
	second := strings.Replace(application, "first", "second", 1)
	write(t, main, second)
	next("rebuilding")
	var group sync.WaitGroup
	for range 24 {
		group.Go(func() {
			res, err := (&http.Client{Timeout: 30 * time.Second}).Get(base)
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 {
				t.Errorf("held request: %v %d", err, res.StatusCode)
				return
			}
			body := string(b)
			if !strings.HasPrefix(body, "second 127.0.0.1:") || strings.TrimPrefix(body, "second ") == strings.TrimPrefix(first, "first ") {
				t.Error(body)
			}
		})
	}
	group.Wait()
	next("reload")
	next("ready")

	component := filepath.Join(root, "card.templ")
	write(t, component, "package main\n\ntempl Card() {\n <p style=\"bad\">x</p>\n}\n")
	next("rebuilding")
	syntax := next("build-error").Error
	if syntax == nil || syntax.File != "card.templ" || syntax.Line != 4 || syntax.Column == 0 {
		t.Fatalf("%+v", syntax)
	}

	template := "package main\n\n// dotenv-value env-value\n\ntempl Card() {\n <p>{ missingName }</p>\n}\n"
	write(t, component, template)
	next("rebuilding")
	failed := next("build-error").Error
	if failed == nil || failed.File != "card.templ" || failed.Line != 5 || failed.Column != 1 || !strings.Contains(failed.Excerpt, "missingName") {
		t.Fatalf("%+v", failed)
	}
	html, h := fetch(t, base, "text/html", 503)
	strict(t, html, h)
	data, _ := fetch(t, base, "application/json", 503)
	var envelope struct{ Error problem }
	if json.Unmarshal([]byte(data), &envelope) != nil || envelope.Error != *failed || !strings.Contains(html, "card.templ:5:1") {
		t.Fatal(html, data)
	}
	if strings.Contains(html+data, "dotenv-value") || strings.Contains(html+data, "env-value") || !strings.Contains(html, "[redacted]") {
		t.Fatal(html, data)
	}
	write(t, component, strings.Replace(template, "missingName", `"ok"`, 1))
	next("rebuilding")
	next("reload")
	next("ready")
	fetch(t, base, "", 200)

	write(t, main, second+"\nvar bad = absent\n")
	next("rebuilding")
	if e := next("build-error").Error; e == nil || e.File != "manage.go" || !strings.Contains(e.Excerpt, "absent") {
		t.Fatalf("%+v", e)
	}
	write(t, filepath.Join(root, ".env"), "OTHER=dotenv-value\nBROKEN=yes\n")
	write(t, main, second)
	next("rebuilding")
	e := next("startup-error").Error
	if e == nil || !strings.Contains(e.Message, "opening database") || !strings.Contains(e.Message, "startup refused") || strings.Contains(e.Message, "-value") {
		t.Fatalf("%+v", e)
	}
	for _, got := range []string{
		stdioDev(t, linked, "wait_ready", `{"min_gen":999,"settle_ms":60000}`, false),
		stdioDev(t, linked, "errors", `{"kind":"startup","limit":1}`, false),
	} {
		if !strings.Contains(got, "startup_error") || !strings.Contains(got, "startup refused") || strings.Contains(got, "-value") || strings.Contains(got, "timed_out") {
			t.Fatal(got)
		}
	}
	body, _ := fetch(t, base, "", 503)
	if !strings.Contains(body, "startup_error") {
		t.Fatal(body)
	}
	write(t, filepath.Join(root, ".env"), "OTHER=dotenv-value\n")
	next("rebuilding")
	next("reload")
	next("ready")
	fetch(t, base, "", 200)
}
