package devbrowser

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func requireChrome(t *testing.T) {
	t.Helper()
	if _, err := FindChrome(""); errors.Is(err, ErrNoChrome) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
}

func TestChrome(t *testing.T) {
	requireChrome(t)
	var touched, logins atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { touched.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "test-"+r.URL.Path)
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/accounts/login":
			if r.Method == "GET" {
				http.SetCookie(w, &http.Cookie{Name: "csrf", Value: "x"})
				fmt.Fprint(w, `<script>console.error('login only')</script><form method=post><input name=username><input type=password name=password><input type=hidden name=csrf_token value=x></form>`)
				return
			}
			logins.Add(1)
			if r.FormValue("password") != "pass" || r.FormValue("username") != "user" || r.FormValue("csrf_token") != "x" || !strings.Contains(r.Header.Get("Cookie"), "csrf=x") {
				w.WriteHeader(403)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "yes", Path: "/", HttpOnly: true})
			http.Redirect(w, r, "/", 303)
		case "/private":
			if _, e := r.Cookie("session"); e != nil {
				w.WriteHeader(401)
			}
			fmt.Fprint(w, "<p>private</p>")
		case "/fail":
			w.WriteHeader(500)
			fmt.Fprintf(w, `<!doctype html><meta name=viewport content="width=device-width"><form method=post></form><div style="width:3000px;height:5px"></div><img src="/missing"><img src="%s"><script>console.error('bad');throw Error('boom')</script>`, other.URL)
		case "/missing":
			w.WriteHeader(404)
		case "/done":
			fmt.Fprint(w, `<p role="alert">Saved</p>`)
		case "/_cicadel/dev/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			fmt.Fprint(w, `<!doctype html><meta name=viewport content="width=device-width"><main><h1 style="width:200px;height:50px">Hello</h1><form method=post action="/done"><input type=hidden name=csrf_token value=test><input id=name><select><option>a<option>b</select><button type=button onclick="this.textContent='Clicked'">Click</button></form></main><script>new EventSource('/_cicadel/dev/events')</script>`)
		}
	}))
	defer srv.Close()
	b := new(Pool)
	defer b.Close()
	run := func(kind string, r Request) Result {
		t.Helper()
		res, err := b.Run(t.Context(), srv.URL, kind, r, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	shot := run("screenshot", Request{Path: "/", Selector: "h1", WaitSelector: "form", ColorScheme: "dark"})
	config, e := png.DecodeConfig(bytes.NewReader(shot.PNG))
	if e != nil || config.Width != 200 || config.Height != 50 || shot.Reports[0].RequestID != "test-/" || !shot.Reports[0].Summary.Forms[0].HasCSRF {
		t.Fatalf("%v %v %+v", config, e, shot.Reports)
	}
	first := b.client
	snap := run("snapshot", Request{Path: "/", Selector: "h1"}).Reports[0]
	if !strings.Contains(snap.Snapshot, "heading Hello") || strings.Contains(snap.Snapshot, "Click") || first != b.client {
		t.Fatal(snap)
	}
	check := run("check", Request{Paths: []string{"/fail", "/"}, Viewport: "desktop,mobile", AllowExternal: true})
	if len(check.Reports) != 4 || touched.Load() != 0 {
		t.Fatal(check.Reports, touched.Load())
	}
	for _, r := range check.Reports[:2] {
		for _, issue := range []string{"console_errors", "page_exceptions", "network_failures", "broken_images", "horizontal_overflow", "missing_csrf", "http_status"} {
			if !slices.Contains(r.Issues, issue) {
				t.Fatalf("missing %s %+v", issue, r)
			}
		}
	}
	flow := run("interact", Request{Path: "/", Screenshot: true, Steps: []Step{
		{Action: "navigate", Path: "/"},
		{Action: "fill", Selector: "#name", Value: "me"},
		{Action: "select", Selector: "select", Value: "b"},
		{Action: "click", Selector: "button"},
		{Action: "submit", Selector: "form"},
		{Action: "wait_idle"},
		{Action: "wait_selector", Selector: "[role=alert]"},
	}})
	if r := flow.Reports[0]; len(r.Steps) != 7 || len(r.Summary.Alerts) != 1 || len(flow.PNG) == 0 {
		t.Fatal(r)
	}
	logged := run("check", Request{Paths: []string{"/private", "/private"}, LoginEmail: "user", Password: "pass"})
	if len(logged.Reports[0].Console) > 0 || logins.Load() != 1 || logged.Reports[0].Status != 200 || logged.Reports[1].Status != 200 {
		t.Fatal(logged.Reports)
	}
	if r := run("snapshot", Request{Path: "/private"}).Reports[0]; r.Status != 401 || !slices.Contains(r.Issues, "http_status") {
		t.Fatal(r)
	}
}

func TestChromeWebsocket(t *testing.T) {
	requireChrome(t)
	c, err := launch(t.Context(), "", true)
	if err != nil {
		t.Fatal(err)
	}
	defer c.stop()
	if err = c.call(t.Context(), nil, "Browser.getVersion", nil, nil); err != nil {
		t.Fatal(err)
	}
}
