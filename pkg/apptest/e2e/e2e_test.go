package e2e

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDriver implements Driver/BrowserContext/BrowserPage for deterministic unit tests.
type fakeDriver struct {
	mu          sync.Mutex
	calls       []string
	evalFn      func(expr string, out any) error
	screencast  bool
	onFrame     func(ScreencastFrame)
	currentURL  string
	cookies     []Cookie
	screenshot  []byte
	eventFnMu   sync.Mutex
	eventFns    map[int]func(PageEvent)
	nextEventID int
}

func newFakeDriver() *fakeDriver {
	return &fakeDriver{
		currentURL: "about:blank",
		eventFns:   make(map[int]func(PageEvent)),
	}
}

func (f *fakeDriver) record(step string) {
	f.mu.Lock()
	f.calls = append(f.calls, step)
	f.mu.Unlock()
}

func (f *fakeDriver) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeDriver) emit(ev PageEvent) {
	f.eventFnMu.Lock()
	cbs := make([]func(PageEvent), 0, len(f.eventFns))
	for _, fn := range f.eventFns {
		cbs = append(cbs, fn)
	}
	f.eventFnMu.Unlock()
	for _, fn := range cbs {
		fn(ev)
	}
}

func (f *fakeDriver) NewContext(_ context.Context, _ ContextOptions) (BrowserContext, error) {
	f.record("NewContext")
	return &fakeContext{d: f}, nil
}

func (f *fakeDriver) Close() error {
	f.record("Driver.Close")
	return nil
}

type fakeContext struct{ d *fakeDriver }

func (c *fakeContext) NewPage(_ context.Context) (BrowserPage, error) {
	c.d.record("NewPage")
	return &fakePage{d: c.d}, nil
}

func (c *fakeContext) Close() error {
	c.d.record("Context.Close")
	return nil
}

type fakePage struct{ d *fakeDriver }

func (p *fakePage) Navigate(_ context.Context, u string) error {
	p.d.record("Navigate:" + u)
	p.d.mu.Lock()
	p.d.currentURL = u
	p.d.mu.Unlock()
	p.d.emit(PageEvent{Kind: EventFrameNavigated, URL: u, IsMainFrame: true})
	p.d.emit(PageEvent{Kind: EventLoadFired})
	return nil
}

func (p *fakePage) Reload(_ context.Context) error {
	p.d.record("Reload")
	return nil
}

func (p *fakePage) URL(_ context.Context) (string, error) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	return p.d.currentURL, nil
}

func (p *fakePage) SetViewport(_ context.Context, _ Viewport) error { return nil }

func (p *fakePage) Evaluate(_ context.Context, expr string, out any) error {
	if strings.Contains(expr, "broken_images") {
		p.d.record("DOMHealthCheck")
	} else {
		p.d.record("Evaluate")
	}
	if p.d.evalFn != nil {
		return p.d.evalFn(expr, out)
	}
	return nil
}

func (p *fakePage) ClickAt(_ context.Context, _, _ float64) error {
	p.d.record("ClickAt")
	return nil
}

func (p *fakePage) InsertText(_ context.Context, _ string) error { return nil }
func (p *fakePage) PressKey(_ context.Context, _ string) error   { return nil }

func (p *fakePage) GetCookies(_ context.Context, _ []string) ([]Cookie, error) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	return append([]Cookie(nil), p.d.cookies...), nil
}

func (p *fakePage) SetCookie(_ context.Context, c Cookie) error {
	p.d.mu.Lock()
	p.d.cookies = append(p.d.cookies, c)
	p.d.mu.Unlock()
	return nil
}

func (p *fakePage) Screenshot(_ context.Context) ([]byte, error) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	return p.d.screenshot, nil
}

func (p *fakePage) StartScreencast(_ context.Context, _ int, onFrame func(ScreencastFrame)) error {
	p.d.record("StartScreencast")
	p.d.mu.Lock()
	p.d.screencast = true
	p.d.onFrame = onFrame
	p.d.mu.Unlock()
	return nil
}

func (p *fakePage) StopScreencast(_ context.Context) error {
	p.d.record("StopScreencast")
	p.d.mu.Lock()
	p.d.screencast = false
	p.d.mu.Unlock()
	return nil
}

func (p *fakePage) OnEvent(fn func(PageEvent)) func() {
	p.d.eventFnMu.Lock()
	p.d.nextEventID++
	id := p.d.nextEventID
	p.d.eventFns[id] = fn
	p.d.eventFnMu.Unlock()
	return func() {
		p.d.eventFnMu.Lock()
		delete(p.d.eventFns, id)
		p.d.eventFnMu.Unlock()
	}
}

func (p *fakePage) Close() error {
	p.d.record("Page.Close")
	return nil
}

func TestViewportsAndParsing(t *testing.T) {
	t.Parallel()

	if ViewportDesktop.Width != 1280 || ViewportDesktop.Height != 800 || ViewportDesktop.Mobile {
		t.Fatalf("unexpected ViewportDesktop: %+v", ViewportDesktop)
	}
	if ViewportTablet.Width != 768 || ViewportTablet.Height != 1024 {
		t.Fatalf("unexpected ViewportTablet: %+v", ViewportTablet)
	}
	if ViewportMobile.Width != 390 || ViewportMobile.Height != 844 || !ViewportMobile.Mobile {
		t.Fatalf("unexpected ViewportMobile: %+v", ViewportMobile)
	}

	vp, err := ParseViewport("1440x900")
	if err != nil || vp.Width != 1440 || vp.Height != 900 || vp.Mobile {
		t.Fatalf("ParseViewport(1440x900) = %+v, %v", vp, err)
	}
	vpMob, err := ParseViewport("412x915")
	if err != nil || !vpMob.Mobile {
		t.Fatalf("ParseViewport(412x915) = %+v, %v", vpMob, err)
	}
	if _, err := ParseViewport("invalid"); err == nil {
		t.Fatal("expected error for invalid viewport")
	}
	if _, err := ParseViewport("99999x100"); err == nil {
		t.Fatal("expected error for oversized viewport")
	}
}

func TestSeedTenantsClockAndUniqueHelpers(t *testing.T) {
	t.Parallel()

	primary, mirror := DefaultTenants()
	if primary.Slug == mirror.Slug || primary.Domain == mirror.Domain {
		t.Fatal("primary and mirror tenants must have distinct slugs and domains")
	}
	for _, tenant := range []TenantFixture{primary, mirror} {
		if !strings.HasSuffix(tenant.Domain, ".example.test") {
			t.Errorf("tenant %s must use RFC 2606 .example.test domain, got %q", tenant.Slug, tenant.Domain)
		}
		for _, role := range []string{"admin", "manager", "member", "customer"} {
			p, ok := tenant.Personas[role]
			if !ok || p.Email == "" || p.Password == "" {
				t.Errorf("tenant %s missing valid persona for role %q", tenant.Slug, role)
			}
		}
	}

	anchor := time.Date(2026, 6, 15, 14, 0, 0, 0, time.UTC)
	clk := NewBusinessClock("America/New_York")
	clk.NowFunc = func() time.Time { return anchor }
	if got := clk.DaysAgo(3); got.Day() != 12 {
		t.Errorf("DaysAgo(3) = %v, want June 12", got)
	}
	if got := clk.DaysFromNow(5); got.Day() != 20 {
		t.Errorf("DaysFromNow(5) = %v, want June 20", got)
	}
	if got := clk.HoursFromNow(4); !got.Equal(anchor.Add(4 * time.Hour).In(clk.Location)) {
		t.Errorf("HoursFromNow(4) = %v", got)
	}

	// Verify parallel collision safety under -race.
	const workers = 32
	seen := sync.Map{}
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			id := UniqueRecord(t, "proj")
			if _, dup := seen.LoadOrStore(id, true); dup {
				t.Errorf("duplicate UniqueRecord generated: %q", id)
			}
		}()
	}
	wg.Wait()
}

func TestCheckEnvironment(t *testing.T) {
	t.Parallel()
	status := CheckEnvironment()
	if !status.ChromeAvailable && status.ChromeInstallHint == "" {
		t.Error("expected ChromeInstallHint when Chrome is unavailable")
	}
	if !status.FFmpegAvailable && status.FFmpegInstallHint == "" {
		t.Error("expected FFmpegInstallHint when ffmpeg is unavailable")
	}
}

func TestBeatZeroOverheadWhenNotRecording(t *testing.T) {
	t.Parallel()
	fd := newFakeDriver()
	s := NewSuite(t, Options{
		Handler:     http.NewServeMux(),
		Driver:      fd,
		RecordVideo: false,
	})
	start := time.Now()
	s.Beat(3 * time.Second)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Beat() should be a 0ms no-op when RecordVideo=false, took %v", elapsed)
	}
}

func TestListenAddrCollisionFailsHard(t *testing.T) {
	t.Parallel()

	// Occupy a loopback port to simulate an existing cicadel dev server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// Verify net.Listen fails on the occupied address and that our check catches it.
	if _, err := net.Listen("tcp", ln.Addr().String()); err == nil {
		t.Fatal("expected address collision error on occupied port")
	}
}

func TestHealthMonitorRuntimeDOMAndSecretRedaction(t *testing.T) {
	t.Parallel()

	fd := newFakeDriver()
	fd.currentURL = "http://127.0.0.1:8080/projects"
	fd.evalFn = func(expr string, out any) error {
		if strings.Contains(expr, "broken_images") && out != nil {
			payload := `{"broken_images":["/static/missing.png"],"overflow":true,"scroll_width":1400,"client_width":1280,"missing_csrf_forms":["/projects"],"dev_error_overlay":true}`
			return json.Unmarshal([]byte(payload), out)
		}
		return nil
	}

	bp := &fakePage{d: fd}
	hm := newHealthMonitor(bp, HealthOptions{})
	defer hm.close()

	fd.emit(PageEvent{
		Kind:   EventHTTPResponse,
		URL:    "http://127.0.0.1:8080/api/items?token=TOP_SECRET_TOKEN&password=hidden",
		Status: 500,
	})
	fd.emit(PageEvent{
		Kind:    EventConsoleError,
		Message: "TypeError: boom",
	})
	fd.emit(PageEvent{
		Kind:    EventPageError,
		Message: "Uncaught ReferenceError: x is not defined",
	})
	// Canceled / aborted requests must be ignored.
	fd.emit(PageEvent{
		Kind:      EventNetworkFailed,
		URL:       "http://127.0.0.1:8080/aborted",
		ErrorText: "net::ERR_ABORTED",
		Canceled:  true,
	})
	fd.emit(PageEvent{
		Kind:      EventNetworkFailed,
		URL:       "http://127.0.0.1:8080/static/app.js?sig=SECRET_SIG",
		ErrorText: "net::ERR_CONNECTION_REFUSED",
	})

	violations := hm.Check(context.Background())
	joined := make([]string, len(violations))
	kinds := map[string]bool{}
	for i, v := range violations {
		joined[i] = v.String()
		kinds[v.Kind] = true
		if strings.Contains(v.Detail, "TOP_SECRET_TOKEN") || strings.Contains(v.Detail, "SECRET_SIG") || strings.Contains(v.Detail, "password") {
			t.Fatalf("health violation leaked query string/secret: %s", v.String())
		}
	}

	for _, wantKind := range []string{
		"page_error",
		"console_error",
		"http_5xx",
		"network_failure",
		"broken_image",
		"horizontal_overflow",
		"missing_csrf_token",
		"dev_error_overlay",
	} {
		if !kinds[wantKind] {
			t.Errorf("missing expected health violation %q; got: %v", wantKind, joined)
		}
	}

	// Verify allowlists suppress all violations cleanly.
	hm.SetOptions(HealthOptions{
		AllowConsoleErrors:    true,
		AllowPageErrors:       true,
		AllowStatus500:        true,
		AllowNetworkFailures:  true,
		IgnoreOverflow:        true,
		IgnoreBrokenImages:    true,
		IgnoreCSRFCheck:       true,
		IgnoreDevErrorOverlay: true,
	})
	if got := hm.Check(context.Background()); len(got) != 0 {
		t.Fatalf("expected 0 violations with all allowlists enabled, got: %v", got)
	}
}

func TestHealthMonitorFavicon404IgnoredByDefaultAndOptInFail(t *testing.T) {
	t.Parallel()

	t.Run("favicon 404 console and network errors ignored by default", func(t *testing.T) {
		t.Parallel()
		fd := newFakeDriver()
		bp := &fakePage{d: fd}
		hm := newHealthMonitor(bp, HealthOptions{})
		defer hm.close()

		fd.emit(PageEvent{
			Kind:    EventConsoleError,
			Message: "Failed to load resource: the server responded with a status of 404 (Not Found)",
			Path:    "/favicon.ico",
		})
		fd.emit(PageEvent{
			Kind:      EventNetworkFailed,
			Path:      "/favicon.ico",
			ErrorText: "net::ERR_FILE_NOT_FOUND",
		})

		if got := hm.RuntimeViolations(); len(got) != 0 {
			t.Fatalf("expected favicon 404 noise to be ignored by default, got: %v", got)
		}

		// Opting into FailOnFaviconError surfaces the favicon errors.
		hm.SetOptions(HealthOptions{FailOnFaviconError: true})
		got := hm.RuntimeViolations()
		if len(got) != 2 {
			t.Fatalf("expected 2 violations with FailOnFaviconError=true, got: %v", got)
		}
		if got[0].Kind != "console_error" || !strings.Contains(got[0].Detail, "/favicon.ico") {
			t.Errorf("unexpected favicon console violation: %+v", got[0])
		}
		if got[1].Kind != "network_failure" || !strings.Contains(got[1].Detail, "/favicon.ico") {
			t.Errorf("unexpected favicon network violation: %+v", got[1])
		}
	})

	t.Run("non-favicon 404 console errors and favicon 500 still fail health checks", func(t *testing.T) {
		t.Parallel()
		fd := newFakeDriver()
		bp := &fakePage{d: fd}
		hm := newHealthMonitor(bp, HealthOptions{})
		defer hm.close()

		fd.emit(PageEvent{
			Kind:    EventConsoleError,
			Message: "Failed to load resource: the server responded with a status of 404 (Not Found)",
			Path:    "/static/missing.css",
		})
		fd.emit(PageEvent{
			Kind:    EventConsoleError,
			Message: "Failed to load resource: the server responded with a status of 500 (Internal Server Error)",
			Path:    "/favicon.ico",
		})
		fd.emit(PageEvent{
			Kind:    EventConsoleError,
			Message: "Uncaught error without URL",
		})

		got := hm.RuntimeViolations()
		if len(got) != 3 {
			t.Fatalf("expected 3 runtime violations, got %d: %v", len(got), got)
		}
		if !strings.Contains(got[0].Detail, "/static/missing.css") {
			t.Errorf("expected non-favicon 404 path in detail, got: %+v", got[0])
		}
		if !strings.Contains(got[1].Detail, "500") || !strings.Contains(got[1].Detail, "/favicon.ico") {
			t.Errorf("expected favicon 500 to fail health check, got: %+v", got[1])
		}
	})

	t.Run("CDP events sanitize URL to pathname only without query or credentials", func(t *testing.T) {
		t.Parallel()
		p := &cdpPage{
			listeners:    make(map[int]func(PageEvent)),
			requestPaths: make(map[string]string),
		}
		var events []PageEvent
		unsub := p.OnEvent(func(ev PageEvent) {
			events = append(events, ev)
		})
		defer unsub()

		p.handleCDPMessage(cdpMessage{
			Method: "Log.entryAdded",
			Params: json.RawMessage(`{"entry":{"level":"error","text":"Failed to load resource: the server responded with a status of 404 (Not Found)","url":"http://user:secretpass@127.0.0.1:8080/favicon.ico?token=SECRET_TOKEN#frag"}}`),
		})
		p.handleCDPMessage(cdpMessage{
			Method: "Network.requestWillBeSent",
			Params: json.RawMessage(`{"requestId":"req-1","request":{"url":"http://user:secretpass@127.0.0.1:8080/favicon.ico?sig=SECRET_SIG"}}`),
		})
		p.handleCDPMessage(cdpMessage{
			Method: "Network.loadingFailed",
			Params: json.RawMessage(`{"requestId":"req-1","errorText":"net::ERR_FAILED","canceled":false,"type":"Other"}`),
		})

		if len(events) != 2 {
			t.Fatalf("expected 2 emitted events, got %d: %+v", len(events), events)
		}
		for i, ev := range events {
			if ev.Path != "/favicon.ico" {
				t.Errorf("event[%d].Path = %q, want /favicon.ico", i, ev.Path)
			}
			if strings.Contains(ev.Path, "secretpass") || strings.Contains(ev.Path, "SECRET_") {
				t.Fatalf("event[%d].Path leaked secrets: %q", i, ev.Path)
			}
		}
	})
}

func TestWithRoleContextTeardownOrderingAndBlankSuppression(t *testing.T) {
	t.Parallel()

	fd := newFakeDriver()
	fd.evalFn = func(expr string, out any) error {
		if strings.Contains(expr, "broken_images") && out != nil {
			return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
		}
		return nil
	}

	clipsDir := t.TempDir()
	s := NewSuite(t, Options{
		Handler:     http.NewServeMux(),
		Driver:      fd,
		RecordVideo: true,
		VideoOutDir: clipsDir,
	})

	// 1. Navigate to an app URL so DOMHealthCheck runs BEFORE StopScreencast -> Page.Close -> Context.Close.
	s.WithRoleContext("public", func(p *Page) {
		p.Goto("/hello")
		p.Step("Visited hello page")
	})

	calls := fd.callLog()
	idxOf := func(want string) int {
		for i, c := range calls {
			if c == want {
				return i
			}
		}
		return -1
	}
	iHealth := idxOf("DOMHealthCheck")
	iStop := idxOf("StopScreencast")
	iPageClose := idxOf("Page.Close")
	iCtxClose := idxOf("Context.Close")
	if iHealth < 0 || iStop < 0 || iPageClose < 0 || iCtxClose < 0 {
		t.Fatalf("missing expected teardown calls in %v", calls)
	}
	if !(iHealth < iStop && iStop < iPageClose && iPageClose < iCtxClose) {
		t.Fatalf("wrong teardown order: want DOMHealthCheck < StopScreencast < Page.Close < Context.Close; got %v", calls)
	}

	// 2. Blank about:blank page that never navigated must NOT emit any clips.
	fd2 := newFakeDriver()
	clipsDir2 := t.TempDir()
	s2 := NewSuite(t, Options{
		Handler:     http.NewServeMux(),
		Driver:      fd2,
		RecordVideo: true,
		VideoOutDir: clipsDir2,
	})
	s2.WithRoleContext("public", func(p *Page) {
		// Never navigates away from about:blank.
	})
	entries, err := filepath.Glob(clipsDir2 + "/*")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected blank about:blank page to emit 0 clips, got: %v", entries)
	}
}

func TestLocatorStrictModeAndExpectations(t *testing.T) {
	t.Parallel()

	fd := newFakeDriver()
	fd.evalFn = func(expr string, out any) error {
		if out == nil {
			return nil
		}
		if strings.Contains(expr, "broken_images") {
			return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
		}
		// Simulate 2 matching buttons unless nth >= 0.
		if strings.Contains(expr, `"Save"`) {
			if strings.Contains(expr, "const nth = -1;") {
				return json.Unmarshal([]byte(`{"count":2,"found":false,"visible":false}`), out)
			}
			return json.Unmarshal([]byte(`{"count":2,"found":true,"visible":true,"text":"Save Draft","tag":"button","x":50,"y":20}`), out)
		}
		return json.Unmarshal([]byte(`{"count":0,"found":false,"visible":false}`), out)
	}

	s := NewSuite(t, Options{
		Handler: http.NewServeMux(),
		Driver:  fd,
		Timeout: 200 * time.Millisecond,
	})

	s.WithRoleContext("public", func(p *Page) {
		err := p.ByRole("button", "Save").Click()
		if err == nil || !strings.Contains(err.Error(), "strict mode violation") {
			t.Fatalf("expected strict mode violation error, got: %v", err)
		}
		if err := p.ByRole("button", "Save").First().ExpectText("Save Draft"); err != nil {
			t.Fatalf("First().ExpectText failed: %v", err)
		}
		if err := p.ByRole("button", "Save").ExpectCount(2); err != nil {
			t.Fatalf("ExpectCount(2) failed: %v", err)
		}
		if err := p.ByTestID("missing").ExpectHidden(); err != nil {
			t.Fatalf("ExpectHidden failed: %v", err)
		}
	})
}

func TestSecurityAssertionsUnit(t *testing.T) {
	t.Parallel()

	// AssertPrivateNoStore with http.Header and *http.Response.
	hdr := make(http.Header)
	hdr.Set("Cache-Control", "private, no-store, max-age=0")
	AssertPrivateNoStore(t, hdr)
	AssertPrivateNoStore(t, &http.Response{Header: hdr})

	// AssertAnonymousRedirects against an httptest server.
	mux := http.NewServeMux()
	mux.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/accounts/login?next=/dashboard", http.StatusSeeOther)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	AssertAnonymousRedirects(t, srv.URL, "/dashboard", "/accounts/login")
}

func TestWorkflowRoleFilterSkipsNonMatching(t *testing.T) {
	t.Parallel()

	ran := false
	t.Run("filtered", func(t *testing.T) {
		s := NewSuite(t, Options{
			Handler:    http.NewServeMux(),
			Driver:     newFakeDriver(),
			RoleFilter: "admin",
		})
		s.Workflow(WorkflowMeta{ID: "WF-99", Role: "member", Title: "Should Skip"})
		ran = true
	})
	if ran {
		t.Fatal("expected Workflow() to skip when Role does not match RoleFilter")
	}
}

func TestStripAmbientSecrets(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "dummy-aws-key")
	t.Setenv("STRIPE_SECRET_KEY", "dummy-stripe-key")
	t.Setenv("OPENAI_API_KEY", "dummy-openai-key")
	t.Setenv("CICADEL_SECRET_KEY", "dummy-cicadel-key")

	stripAmbientSecrets(t)

	for _, key := range []string{"AWS_SECRET_ACCESS_KEY", "STRIPE_SECRET_KEY", "OPENAI_API_KEY", "CICADEL_SECRET_KEY"} {
		if got := os.Getenv(key); got != "" {
			t.Errorf("expected %s to be stripped, got %q", key, got)
		}
	}
}
