package cicadeltest

import (
	"context"
	"errors"
	"fmt"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

func TestInstalledCompatibility(t *testing.T) {
	base := func() []cicadel.App {
		return []cicadel.App{{Name: "feature", Manifest: &cicadel.Manifest{Module: "example.com/feature", Version: "v1.0.0", API: cicadel.AppAPIVersion, Requires: []cicadel.Requirement{{Name: "base", Version: cicadel.VersionRange{Min: "v1.0.0", Before: "v2.0.0"}}}}}, {Name: "base", Manifest: testManifest("base")}}
	}
	a := testApp(t, base()...)
	if a.InstalledApps()[0].Name != "base" {
		t.Fatal("dependency order")
	}
	cases := []struct {
		name, match string
		change      func([]cicadel.App) []cicadel.App
	}{
		{"api", "app API", func(a []cicadel.App) []cicadel.App { a[0].Manifest.API++; return a }},
		{"version", "requires base", func(a []cicadel.App) []cicadel.App { a[1].Manifest.Version = "v2.0.0"; return a }},
		{"missing", "missing dependency", func(a []cicadel.App) []cicadel.App { return a[:1] }},
		{"unversioned", "no version manifest", func(a []cicadel.App) []cicadel.App { a[1].Manifest = nil; return a }},
		{"range", "version range", func(a []cicadel.App) []cicadel.App { a[0].Manifest.Requires[0].Version.Before = ""; return a }},
		{"cycle", "cycle", func(a []cicadel.App) []cicadel.App { a[1].DependsOn = []string{"feature"}; return a }},
		{"duplicate", "duplicate app", func(a []cicadel.App) []cicadel.App { return append(a, a[0]) }},
		{"module", "module path", func(a []cicadel.App) []cicadel.App { a[0].Manifest.Module = "../bad"; return a }},
		{"migration provider", "declared database", func(a []cicadel.App) []cicadel.App { a[0].Migrations = fstest.MapFS{}; return a }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := settings.Defaults()
			s.Debug = true
			if _, e := cicadel.New(s, tt.change(base())); e == nil || !strings.Contains(e.Error(), tt.match) {
				t.Fatalf("expected %s, got %v", tt.match, e)
			}
		})
	}
}
func TestNamespaceAndSnapshots(t *testing.T) {
	m := testManifest("hello")
	checks := map[string]cicadel.Check{"config": func(context.Context) error { return nil }}
	app := cicadel.App{Name: "hello", Manifest: m, Checks: checks, Commands: map[string]cicadel.Command{"ping": func(context.Context, []string) error { return nil }}, Resources: fstest.MapFS{"static/hello.css": {Data: []byte("body{}")}}}
	a := testApp(t, app)
	m.API = 999
	checks["config"] = func(context.Context) error { return errors.New("mutated") }
	a.Apps[0].Checks["config"] = nil
	installed := a.InstalledApps()
	installed[0].Manifest.Version = "bad"
	if e := a.Check(context.Background()); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(a.CommandNames(), []string{"hello:ping"}) {
		t.Fatal(a.CommandNames())
	}
	source, ok := a.Resources("hello")
	if !ok {
		t.Fatal("missing resources")
	}
	if b, e := fs.ReadFile(source, "static/hello.css"); e != nil || string(b) != "body{}" {
		t.Fatal(e)
	}
	s := settings.Defaults()
	s.Debug = true
	app.Manifest = testManifest("hello")
	bad := cicadel.App{Name: "bad", Manifest: testManifest("bad"), Routes: []urls.Route{urls.Path("GET", "/", "hello:home", func(http.ResponseWriter, *http.Request) {})}}
	if _, e := cicadel.New(s, []cicadel.App{app, bad}); e == nil || !strings.Contains(e.Error(), "namespace") {
		t.Fatal("foreign namespace accepted")
	}
}
func TestLifecycleRollback(t *testing.T) {
	var events []string
	boom := errors.New("start failed")
	cleanupError := errors.New("cleanup failed")
	hook := func(name string, fail bool) cicadel.Startup {
		return func(ctx context.Context) (cicadel.Cleanup, error) {
			events = append(events, "start:"+name)
			close := func(ctx context.Context) error {
				if ctx.Err() != nil {
					t.Error("cleanup inherited startup cancellation")
				}
				events = append(events, "close:"+name)
				if name == "base" {
					return cleanupError
				}
				return nil
			}
			if fail {
				return close, boom
			}
			return close, nil
		}
	}
	a := testApp(t, cicadel.App{Name: "feature", DependsOn: []string{"base"}, Start: hook("feature", true)}, cicadel.App{Name: "base", Start: hook("base", false)})
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 {
		t.Fatal("served before startup")
	}
	e := a.Start(context.Background())
	if !errors.Is(e, boom) || !errors.Is(e, cleanupError) {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(events, []string{"start:base", "start:feature", "close:feature", "close:base"}) {
		t.Fatal(events)
	}
	_ = a.Close(context.Background())
	if len(events) != 4 {
		t.Fatal("cleanup repeated")
	}
	if a.Start(context.Background()) == nil {
		t.Fatal("restarted failed instance")
	}
}
func TestLifecycleExactlyOnce(t *testing.T) {
	var starts, closes atomic.Int64
	a := testApp(t, cicadel.App{Name: "one", Start: func(context.Context) (cicadel.Cleanup, error) {
		starts.Add(1)
		return func(context.Context) error { closes.Add(1); return nil }, nil
	}})
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := a.Start(context.Background()); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := a.Close(context.Background()); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if starts.Load() != 1 || closes.Load() != 1 {
		t.Fatal(starts.Load(), closes.Load())
	}
}
func TestChecksBeforeHooksAndScopedMiddleware(t *testing.T) {
	started := false
	a := testApp(t, cicadel.App{Name: "bad", Checks: map[string]cicadel.Check{"config": func(context.Context) error { return errors.New("missing config") }}, Start: func(context.Context) (cicadel.Cleanup, error) { started = true; return nil, nil }})
	if e := a.Start(context.Background()); e == nil || !strings.Contains(e.Error(), "bad:config") || started {
		t.Fatal(e, started)
	}
	mw := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-App", "hello"); next.ServeHTTP(w, r) })
	}
	h := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }
	a = testApp(t, cicadel.App{Name: "hello", Manifest: testManifest("hello"), Middleware: []cicadel.Middleware{mw}, Routes: []urls.Route{urls.Path("GET", "/hello", "hello:index", h)}}, cicadel.App{Name: "other", Routes: []urls.Route{urls.Path("GET", "/other", "other:index", h)}})
	if e := a.Start(context.Background()); e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	for path, header := range map[string]string{"/hello": "hello", "/other": ""} {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 204 || w.Header().Get("X-App") != header {
			t.Fatal(path, w.Code, w.Header())
		}
	}
}

func TestServeDrainsBeforeCleanup(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	closed := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	a := testApp(t, cicadel.App{Name: "server", Manifest: testManifest("server"), Start: func(context.Context) (cicadel.Cleanup, error) {
		return func(context.Context) error { close(closed); return nil }, nil
	}, Routes: []urls.Route{urls.Path("GET", "/", "server:home", func(w http.ResponseWriter, r *http.Request) { close(entered); <-release; w.WriteHeader(204) })}})
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- a.Serve(ctx, listener) }()
	request := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 3 * time.Second}
		res, e := client.Get("http://" + listener.Addr().String() + "/")
		if e == nil {
			res.Body.Close()
			if res.StatusCode != 204 {
				e = fmt.Errorf("status %d", res.StatusCode)
			}
		}
		request <- e
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler not reached")
	}
	cancel()
	select {
	case <-closed:
		t.Fatal("resources closed before request drained")
	case <-time.After(30 * time.Millisecond):
	}
	once.Do(func() { close(release) })
	if e := <-request; e != nil {
		t.Fatal(e)
	}
	if e := <-served; e != nil {
		t.Fatal(e)
	}
	select {
	case <-closed:
	default:
		t.Fatal("missing cleanup")
	}
}
func TestBindFailureCleansStartedApps(t *testing.T) {
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	closed := false
	a := testApp(t, cicadel.App{Name: "resource", Start: func(context.Context) (cicadel.Cleanup, error) {
		return func(context.Context) error { closed = true; return nil }, nil
	}})
	a.Settings.Address = listener.Addr().String()
	if e = a.Start(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e = a.Run(context.Background()); e == nil || !closed {
		t.Fatal(e, closed)
	}
}
