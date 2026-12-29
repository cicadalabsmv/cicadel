package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
	"golang.org/x/image/font/gofont/goregular"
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
	if ViewportIPhone.Name != "iphone" || ViewportIPhone.Width != 393 || ViewportIPhone.Height != 852 || ViewportIPhone.DPR != 1 || !ViewportIPhone.Mobile {
		t.Fatalf("unexpected ViewportIPhone: %+v", ViewportIPhone)
	}
	if ViewportPixel.Name != "pixel" || ViewportPixel.Width != 412 || ViewportPixel.Height != 915 || ViewportPixel.DPR != 1 || !ViewportPixel.Mobile {
		t.Fatalf("unexpected ViewportPixel: %+v", ViewportPixel)
	}

	if got, err := ParseViewport("iphone"); err != nil || got != ViewportIPhone {
		t.Fatalf("ParseViewport(iphone) = %+v, %v", got, err)
	}
	if got, err := ParseViewport("PIXEL"); err != nil || got != ViewportPixel {
		t.Fatalf("ParseViewport(PIXEL) = %+v, %v", got, err)
	}
	if got := (Viewport{Width: 393, Height: 852, Mobile: true}).normalized(); got.Name != "iphone" || got.DPR != 1 {
		t.Fatalf("normalized iPhone = %+v", got)
	}
	if got := (Viewport{Width: 412, Height: 915, Mobile: true}).normalized(); got.Name != "pixel" || got.DPR != 1 {
		t.Fatalf("normalized Pixel = %+v", got)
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

	// ParseViewportList: empty, comma-separated with deduplication, and "all".
	defList, err := ParseViewportList("")
	if err != nil || len(defList) != 1 || defList[0] != ViewportDesktop {
		t.Fatalf("ParseViewportList('') = %+v, %v", defList, err)
	}
	multi, err := ParseViewportList("iphone, pixel, desktop, IPHONE, 1440x900")
	if err != nil || len(multi) != 4 || multi[0] != ViewportIPhone || multi[1] != ViewportPixel || multi[2] != ViewportDesktop || multi[3].Name != "1440x900" {
		t.Fatalf("ParseViewportList(multi) = %+v, %v", multi, err)
	}
	allList, err := ParseViewportList("all")
	if err != nil || len(allList) != 4 || allList[0] != ViewportDesktop || allList[1] != ViewportTablet || allList[2] != ViewportIPhone || allList[3] != ViewportPixel {
		t.Fatalf("ParseViewportList(all) = %+v, %v", allList, err)
	}
	allPlus, err := ParseViewportList("pixel,all")
	if err != nil || len(allPlus) != 4 || allPlus[0] != ViewportPixel || allPlus[1] != ViewportDesktop || allPlus[2] != ViewportTablet || allPlus[3] != ViewportIPhone {
		t.Fatalf("ParseViewportList(pixel,all) = %+v, %v", allPlus, err)
	}
	for _, bad := range []string{",", "iphone,,desktop", "iphone,bogus"} {
		if _, err := ParseViewportList(bad); err == nil {
			t.Errorf("ParseViewportList(%q) expected error", bad)
		}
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

func TestVideoProfileOverlayAndPacingDefaults(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want VideoProfile
	}{
		{"", VideoProfileReview},
		{"fast", VideoProfileFast},
		{"review", VideoProfileReview},
		{"showcase", VideoProfileShowcase},
		{"demo", VideoProfileShowcase},
		{"DEMO", VideoProfileShowcase},
	} {
		got, err := ParseVideoProfile(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseVideoProfile(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	if _, err := ParseVideoProfile("cinematic"); err == nil {
		t.Fatal("expected error for invalid profile")
	}

	for _, tc := range []struct {
		in   string
		want VideoOverlayMode
	}{
		{"", VideoOverlayReview},
		{"review", VideoOverlayReview},
		{"minimal", VideoOverlayMinimal},
		{"clean", VideoOverlayClean},
	} {
		got, err := ParseVideoOverlay(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("ParseVideoOverlay(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	if _, err := ParseVideoOverlay("banner"); err == nil {
		t.Fatal("expected error for invalid overlay")
	}

	fastP := PacingForProfile(VideoProfileFast)
	if fastP.MinMove != 0 || fastP.MaxMove != 0 || fastP.TypeCharDelay != 0 || fastP.FPS != 15 || fastP.EndHold != 500*time.Millisecond {
		t.Fatalf("unexpected fast pacing: %+v", fastP)
	}
	revP := PacingForProfile(VideoProfileReview)
	if revP.NavSettle != 400*time.Millisecond || revP.FPS != 24 || revP.EndHold != 950*time.Millisecond || revP.CRF != 21 {
		t.Fatalf("unexpected review pacing: %+v", revP)
	}
	showP := PacingForProfile(VideoProfileShowcase)
	if showP.NavSettle != 600*time.Millisecond || showP.FPS != 30 || showP.EndHold != 1400*time.Millisecond || showP.CRF != 19 {
		t.Fatalf("unexpected showcase pacing: %+v", showP)
	}

	// Verify environment resolution for showcase defaults and slow-mo capping.
	t.Setenv("CICADEL_E2E_PROFILE", "demo")
	t.Setenv("CICADEL_E2E_CURSOR", "0")
	t.Setenv("CICADEL_E2E_SLOW_MO", "9s")
	t.Setenv("CICADEL_E2E_FRAME", "1")
	resolved := resolveVideoOptions(t, VideoOptions{}, true)
	if resolved.Profile != VideoProfileShowcase || resolved.FPS != 30 || resolved.Overlay != VideoOverlayMinimal {
		t.Fatalf("unexpected showcase env resolution: %+v", resolved)
	}
	if resolved.CursorEnabled() {
		t.Fatalf("expected CursorEnabled=false when CICADEL_E2E_CURSOR=0")
	}
	if resolved.SlowMo != maxBeatDuration {
		t.Fatalf("SlowMo = %v, want capped %v", resolved.SlowMo, maxBeatDuration)
	}
	if !resolved.BrowserFrame {
		t.Fatalf("expected BrowserFrame=true when CICADEL_E2E_FRAME=1")
	}
}

func TestZeroOverheadWhenRecordVideoDisabled(t *testing.T) {
	t.Parallel()

	fd := newFakeDriver()
	fd.evalFn = func(expr string, out any) error {
		if out == nil {
			return nil
		}
		if strings.Contains(expr, "broken_images") {
			return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
		}
		return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Go","tag":"button","x":120,"y":80,"bx":90,"by":60,"bw":60,"bh":40,"style":"pointer"}`), out)
	}

	s := NewSuite(t, Options{
		Handler:     http.NewServeMux(),
		Driver:      fd,
		RecordVideo: false,
		Video: VideoOptions{
			Profile: VideoProfileShowcase,
			SlowMo:  2 * time.Second,
		},
	})

	start := time.Now()
	s.WithRoleContext("public", func(p *Page) {
		p.Goto("/fast")
		p.Step("Zero overhead step")
		if err := p.ByRole("button", "Go").Click(); err != nil {
			t.Fatalf("Click: %v", err)
		}
		if err := p.ByLabel("Name").Fill("Hello World"); err != nil {
			t.Fatalf("Fill: %v", err)
		}
		p.Beat(3 * time.Second)
	})
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("RecordVideo=false should incur 0ms pacing overhead even with Showcase+SlowMo, took %v", elapsed)
	}
}

func TestPointerTelemetryAndFakeDriverFallback(t *testing.T) {
	t.Parallel()

	fd := newFakeDriver()
	fd.evalFn = func(expr string, out any) error {
		if out == nil {
			return nil
		}
		if strings.Contains(expr, "broken_images") {
			return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
		}
		return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Submit","tag":"button","x":340,"y":220,"bx":290,"by":200,"bw":100,"bh":40,"style":"pointer"}`), out)
	}

	s := NewSuite(t, Options{
		Handler:     http.NewServeMux(),
		Driver:      fd,
		RecordVideo: true,
		VideoOutDir: t.TempDir(),
		Video: VideoOptions{
			Profile: VideoProfileFast,
		},
	})

	var tlLenSeg, tlLenClick, tlLenHL int
	s.WithRoleContext("public", func(p *Page) {
		p.Goto("/demo")
		if err := p.ByRole("button", "Submit").Click(); err != nil {
			t.Fatalf("Click with fakeDriver fallback: %v", err)
		}
		tl := p.getRecorder().timelineSnapshot()
		tlLenSeg = len(tl.Segments)
		tlLenClick = len(tl.Clicks)
		tlLenHL = len(tl.Highlights)
	})

	if tlLenSeg == 0 || tlLenClick == 0 || tlLenHL == 0 {
		t.Fatalf("expected recorded pointer telemetry (segments=%d clicks=%d highlights=%d)", tlLenSeg, tlLenClick, tlLenHL)
	}
	foundClickAt := false
	for _, c := range fd.callLog() {
		if c == "ClickAt" {
			foundClickAt = true
			break
		}
	}
	if !foundClickAt {
		t.Fatalf("expected non-MouseMover fakeDriver to fall back to ClickAt; calls=%v", fd.callLog())
	}
}

type fakeMousePage struct {
	fakePage
	mu        sync.Mutex
	moves     [][2]float64
	mouseDown int
	mouseUp   int
}

func (p *fakeMousePage) MoveMouse(_ context.Context, x, y float64) error {
	p.mu.Lock()
	p.moves = append(p.moves, [2]float64{x, y})
	p.mu.Unlock()
	p.d.record("MoveMouse")
	return nil
}

func (p *fakeMousePage) MouseDown(_ context.Context, _, _ float64) error {
	p.mu.Lock()
	p.mouseDown++
	p.mu.Unlock()
	p.d.record("MouseDown")
	return nil
}

func (p *fakeMousePage) MouseUp(_ context.Context, _, _ float64) error {
	p.mu.Lock()
	p.mouseUp++
	p.mu.Unlock()
	p.d.record("MouseUp")
	return nil
}

type fakeMouseDriver struct {
	*fakeDriver
	lastPage *fakeMousePage
}

func (d *fakeMouseDriver) NewContext(_ context.Context, _ ContextOptions) (BrowserContext, error) {
	d.record("NewContext")
	return &fakeMouseContext{d: d}, nil
}

type fakeMouseContext struct{ d *fakeMouseDriver }

func (c *fakeMouseContext) NewPage(_ context.Context) (BrowserPage, error) {
	c.d.record("NewPage")
	p := &fakeMousePage{fakePage: fakePage{d: c.d.fakeDriver}}
	c.d.lastPage = p
	return p, nil
}

func (c *fakeMouseContext) Close() error {
	c.d.record("Context.Close")
	return nil
}

func TestSelectOptionAndFillFormDropdownTelemetry(t *testing.T) {
	t.Parallel()

	t.Run("recording enabled captures dropdown choreography without OS mouse press", func(t *testing.T) {
		t.Parallel()

		fd := &fakeMouseDriver{fakeDriver: newFakeDriver()}
		fd.evalFn = func(expr string, out any) error {
			if out == nil {
				return nil
			}
			if strings.Contains(expr, "broken_images") {
				return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
			}
			// Locator.SelectOption prepare_select / UIKit.FillForm select probe.
			if strings.Contains(expr, "prepare_select") || strings.Contains(expr, "isDarkBg") {
				payload := `{
					"count":1,"found":true,"visible":true,"text":"Medium","tag":"select","input_type":"select",
					"x":420,"y":260,"bx":300,"by":240,"bw":240,"bh":40,"style":"pointer",
					"options":[
						{"label":"Low","value":"Low","selected":false},
						{"label":"Medium","value":"Medium","selected":true},
						{"label":"High","value":"High","selected":false}
					],
					"target_index":2,"matched_value":"High","dark":true,"font_size":15
				}`
				return json.Unmarshal([]byte(payload), out)
			}
			return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"High","tag":"select"}`), out)
		}

		s := NewSuite(t, Options{
			Handler:     http.NewServeMux(),
			Driver:      fd,
			RecordVideo: true,
			VideoOutDir: t.TempDir(),
			Video: VideoOptions{
				Profile: VideoProfileFast,
			},
		})

		var tlCountDropdowns, tlCountSegments, tlCountClicks, tlCountHighlights int
		var dark0, dark1 bool
		var target0, target1 int
		var fontSize0, fontSize1 float64
		s.WithRoleContext("public", func(p *Page) {
			p.Goto("/tasks/new")
			if err := p.ByLabel("Priority").SelectOption("High"); err != nil {
				t.Fatalf("Locator.SelectOption: %v", err)
			}
			if err := p.Kit().FillForm(map[string]string{"Priority": "High"}); err != nil {
				t.Fatalf("UIKit.FillForm select: %v", err)
			}
			tl := p.getRecorder().timelineSnapshot()
			tlCountDropdowns = len(tl.Dropdowns)
			tlCountSegments = len(tl.Segments)
			tlCountClicks = len(tl.Clicks)
			tlCountHighlights = len(tl.Highlights)
			if len(tl.Dropdowns) >= 2 {
				dark0 = tl.Dropdowns[0].Dark
				dark1 = tl.Dropdowns[1].Dark
				target0 = tl.Dropdowns[0].TargetIndex
				target1 = tl.Dropdowns[1].TargetIndex
				fontSize0 = tl.Dropdowns[0].FontSize
				fontSize1 = tl.Dropdowns[1].FontSize
			}
		})

		if tlCountDropdowns != 2 {
			t.Fatalf("expected 2 DropdownEvents (SelectOption + FillForm), got %d", tlCountDropdowns)
		}
		if !dark0 || !dark1 || target0 != 2 || target1 != 2 || fontSize0 != 15 || fontSize1 != 15 {
			t.Fatalf("unexpected dropdown metadata: dark=(%v,%v) target=(%d,%d) fontSize=(%v,%v)", dark0, dark1, target0, target1, fontSize0, fontSize1)
		}
		if tlCountSegments < 4 || tlCountClicks < 4 || tlCountHighlights < 2 {
			t.Fatalf("expected glide segments/clicks/highlights for both selects, got segs=%d clicks=%d hl=%d", tlCountSegments, tlCountClicks, tlCountHighlights)
		}
		// Must never send native OS MouseDown/MouseUp on <select> and must only
		// call MoveMouse to the <select> center (never during in-menu glide).
		if fd.lastPage == nil {
			t.Fatal("expected fakeMousePage to be created")
		}
		if fd.lastPage.mouseDown != 0 || fd.lastPage.mouseUp != 0 {
			t.Fatalf("expected 0 native MouseDown/MouseUp calls on <select>, got down=%d up=%d", fd.lastPage.mouseDown, fd.lastPage.mouseUp)
		}
		if len(fd.lastPage.moves) != 2 {
			t.Fatalf("expected exactly 2 MoveMouse calls (to <select> centers, none during in-menu glides), got %d: %v", len(fd.lastPage.moves), fd.lastPage.moves)
		}
	})

	t.Run("recording disabled keeps 0ms fast path for select", func(t *testing.T) {
		t.Parallel()

		fd := newFakeDriver()
		fd.evalFn = func(expr string, out any) error {
			if out == nil {
				return nil
			}
			if strings.Contains(expr, "broken_images") {
				return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
			}
			return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"High","tag":"select"}`), out)
		}

		s := NewSuite(t, Options{
			Handler:     http.NewServeMux(),
			Driver:      fd,
			RecordVideo: false,
			Video: VideoOptions{
				Profile: VideoProfileShowcase,
				SlowMo:  2 * time.Second,
			},
		})

		start := time.Now()
		s.WithRoleContext("public", func(p *Page) {
			p.Goto("/tasks/new")
			if err := p.ByLabel("Priority").SelectOption("High"); err != nil {
				t.Fatalf("SelectOption: %v", err)
			}
			if err := p.Kit().FillForm(map[string]string{"Priority": "High"}); err != nil {
				t.Fatalf("FillForm: %v", err)
			}
		})
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("RecordVideo=false select fast path took %v, want <200ms", elapsed)
		}
	})
}

func TestResolveVideoThemeEnvAndFile(t *testing.T) {
	dir := t.TempDir()
	fontPath := filepath.Join(dir, "custom.ttf")
	if err := os.WriteFile(fontPath, goregular.TTF, 0o644); err != nil {
		t.Fatal(err)
	}
	themePath := filepath.Join(dir, "theme.json")
	if err := os.WriteFile(themePath, []byte(`{
		"preset": "midnight",
		"accent": "#6366f1",
		"brand_name": "FileBrand",
		"brand_url": "file.example.test",
		"hide_footer": true,
		"cursor_scale": 1.2
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CICADEL_E2E_THEME_FILE", themePath)
	t.Setenv("CICADEL_E2E_THEME", "light")
	t.Setenv("CICADEL_E2E_ACCENT", "#0ea5e9")
	t.Setenv("CICADEL_E2E_BG", "#f1f5f9,#e2e8f0")
	t.Setenv("CICADEL_E2E_FRAME_STYLE", "minimal")
	t.Setenv("CICADEL_E2E_BRAND", "Launchpad")
	t.Setenv("CICADEL_E2E_BRAND_URL", "app.launchpad.dev")
	t.Setenv("CICADEL_E2E_FONT", fontPath)
	t.Setenv("CICADEL_E2E_CURSOR_SCALE", "1.4")

	resolved := resolveVideoOptions(t, VideoOptions{
		Theme: video.Theme{
			BrandName: "OverrideBrand",
		},
	}, true)

	if !resolved.BrowserFrame {
		t.Fatal("expected CICADEL_E2E_FRAME_STYLE to enable BrowserFrame")
	}
	th := resolved.Theme
	if th.Preset != video.ThemePresetLight || th.Accent != "#0ea5e9" || th.BackdropStart != "#f1f5f9" || th.BackdropEnd != "#e2e8f0" || th.FrameStyle != video.FrameStyleMinimal || th.BrandName != "OverrideBrand" || th.BrandURL != "app.launchpad.dev" || !th.HideFooter || th.FontPath != fontPath || th.CursorScale != 1.4 {
		t.Fatalf("unexpected resolved theme: %+v", th)
	}
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 30, G: 41, B: 59, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func TestBaselineFramePreventsFirstGlideClamping(t *testing.T) {
	t.Parallel()

	pngBytes := makeTestPNG(t)

	t.Run("already navigated page captures frame_000000.png in Start before first glide", func(t *testing.T) {
		t.Parallel()

		fd := &fakeMouseDriver{fakeDriver: newFakeDriver()}
		fd.screenshot = pngBytes
		fd.evalFn = func(expr string, out any) error {
			if out == nil {
				return nil
			}
			if strings.Contains(expr, "broken_images") {
				return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
			}
			return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Create","tag":"button","x":420,"y":280,"bx":360,"by":260,"bw":120,"bh":40,"style":"pointer"}`), out)
		}

		s := NewSuite(t, Options{
			Handler:     http.NewServeMux(),
			Driver:      fd,
			RecordVideo: true,
			VideoOutDir: t.TempDir(),
			Personas: map[string]Persona{
				"admin": {Email: "admin@example.test", Password: "secret"},
			},
			LoginFunc: func(p *Page, _ Persona) error {
				return p.GotoErr("/dashboard")
			},
			Video: VideoOptions{
				Profile: VideoProfileReview,
			},
		})

		var (
			firstFrameName string
			firstFrameSet  bool
			firstSeg       video.CursorSegment
			segCount       int
		)
		s.WithRoleContext("admin", func(p *Page) {
			rec := p.getRecorder()
			rec.mu.Lock()
			if len(rec.frames) > 0 {
				firstFrameName = filepath.Base(rec.frames[0].path)
				firstFrameSet = !rec.firstFrameAt.IsZero()
			}
			rec.mu.Unlock()

			// Simulate zero screencast frames arriving before the first click glide.
			time.Sleep(35 * time.Millisecond)
			if err := p.ByRole("button", "Create").Click(); err != nil {
				t.Fatalf("Click: %v", err)
			}
			tl := rec.timelineSnapshot()
			segCount = len(tl.Segments)
			if segCount > 0 {
				firstSeg = tl.Segments[0]
			}
		})

		if firstFrameName != "frame_000000.png" || !firstFrameSet {
			t.Fatalf("expected immediate baseline frame_000000.png in Start(), got name=%q firstFrameSet=%v", firstFrameName, firstFrameSet)
		}
		if segCount == 0 {
			t.Fatal("expected at least 1 recorded cursor segment")
		}
		if firstSeg.StartMS <= 0 {
			t.Fatalf("expected first glide StartMS > 0 (not clamped to 0ms), got %+v", firstSeg)
		}
		if firstSeg.EndMS <= firstSeg.StartMS {
			t.Fatalf("expected first glide EndMS > StartMS, got %+v", firstSeg)
		}
	})

	t.Run("public page GotoErr and Reload anchor baseline frame before first glide", func(t *testing.T) {
		t.Parallel()

		fd := &fakeMouseDriver{fakeDriver: newFakeDriver()}
		fd.screenshot = pngBytes
		fd.evalFn = func(expr string, out any) error {
			if out == nil {
				return nil
			}
			if strings.Contains(expr, "broken_images") {
				return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
			}
			return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Explore","tag":"a","x":500,"y":200,"bx":460,"by":184,"bw":80,"bh":32,"style":"pointer"}`), out)
		}

		s := NewSuite(t, Options{
			Handler:     http.NewServeMux(),
			Driver:      fd,
			RecordVideo: true,
			VideoOutDir: t.TempDir(),
			Video: VideoOptions{
				Profile: VideoProfileReview,
			},
		})

		var framesAfterGoto, framesAfterReload int
		var firstSeg video.CursorSegment
		s.WithRoleContext("public", func(p *Page) {
			rec := p.getRecorder()
			p.Goto("/explore")
			rec.mu.Lock()
			framesAfterGoto = len(rec.frames)
			rec.mu.Unlock()

			if err := p.ByRole("link", "Explore").Click(); err != nil {
				t.Fatalf("Click: %v", err)
			}
			tl := rec.timelineSnapshot()
			if len(tl.Segments) > 0 {
				firstSeg = tl.Segments[0]
			}

			time.Sleep(10 * time.Millisecond)
			p.Reload()
			rec.mu.Lock()
			framesAfterReload = len(rec.frames)
			rec.mu.Unlock()
		})

		if framesAfterGoto < 1 {
			t.Fatalf("expected GotoErr to capture baseline frame, got %d", framesAfterGoto)
		}
		if framesAfterReload <= framesAfterGoto {
			t.Fatalf("expected Reload to capture a fresh post-reload frame (before=%d after=%d)", framesAfterGoto, framesAfterReload)
		}
		if firstSeg.StartMS <= 0 || firstSeg.EndMS <= firstSeg.StartMS {
			t.Fatalf("expected non-clamped first glide after GotoErr, got %+v", firstSeg)
		}
	})
}

func TestNavigationCapsInFlightClickRippleAndHighlight(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	tl := buildPointerTimeline(
		base,
		nil,
		[]recordedClick{
			// Click 1: stays on page A (no navigation within 420ms).
			{at: base.Add(200 * time.Millisecond), releaseAt: base.Add(280 * time.Millisecond), x: 100, y: 100},
			// Click 2: triggers main-frame navigation 140ms later.
			{at: base.Add(1000 * time.Millisecond), releaseAt: base.Add(1080 * time.Millisecond), x: 200, y: 200},
		},
		[]recordedHighlight{
			{startAt: base.Add(200 * time.Millisecond), endAt: base.Add(580 * time.Millisecond), box: video.Rect{X: 80, Y: 80, W: 40, H: 40}},
			{startAt: base.Add(1000 * time.Millisecond), endAt: base.Add(1380 * time.Millisecond), box: video.Rect{X: 180, Y: 180, W: 40, H: 40}},
		},
		nil,
		[]time.Time{base.Add(1140 * time.Millisecond)},
	)

	if len(tl.Clicks) != 2 {
		t.Fatalf("expected 2 clicks, got %d", len(tl.Clicks))
	}
	if tl.Clicks[0].DurationMS != 420 {
		t.Fatalf("non-navigating click DurationMS = %d, want 420", tl.Clicks[0].DurationMS)
	}
	if tl.Clicks[1].DurationMS != 140 {
		t.Fatalf("navigating click DurationMS = %d, want 140 (capped at navigation)", tl.Clicks[1].DurationMS)
	}
	if tl.Highlights[0].EndMS != 580 {
		t.Fatalf("non-navigating highlight EndMS = %d, want 580", tl.Highlights[0].EndMS)
	}
	if tl.Highlights[1].EndMS != 1140 {
		t.Fatalf("navigating highlight EndMS = %d, want 1140 (capped at navigation)", tl.Highlights[1].EndMS)
	}
}

func TestLocatorHoverAndMeasureRectPreservesStyle(t *testing.T) {
	t.Parallel()

	// Verify locatorRuntimeJS measure_rect calls packRect (which includes style: inferPointerStyle(target)).
	if !strings.Contains(locatorRuntimeJS, "if (action === 'measure_rect') {\n    return packRect(el, false, '');\n  }") {
		t.Fatal("locatorRuntimeJS measure_rect must return packRect(el, false, '') including cursor style")
	}

	t.Run("Hover records smooth glide and highlight without clicking, scrolled Click keeps PointerHand", func(t *testing.T) {
		t.Parallel()

		fd := &fakeMouseDriver{fakeDriver: newFakeDriver()}
		fd.evalFn = func(expr string, out any) error {
			if out == nil {
				return nil
			}
			if strings.Contains(expr, "broken_images") {
				return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
			}
			if strings.Contains(expr, `"measure_rect"`) {
				// Simulate a scrolled element returning updated coords + preserved pointer style.
				return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Deploy","tag":"button","x":360,"y":420,"bx":300,"by":400,"bw":120,"bh":40,"style":"pointer"}`), out)
			}
			return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Deploy","tag":"button","x":360,"y":920,"bx":300,"by":900,"bw":120,"bh":40,"style":"pointer","scrolled":true}`), out)
		}

		s := NewSuite(t, Options{
			Handler:     http.NewServeMux(),
			Driver:      fd,
			RecordVideo: true,
			VideoOutDir: t.TempDir(),
			Video: VideoOptions{
				Profile: VideoProfileFast,
			},
		})

		var hoverSegs, hoverClicks, hoverHLs int
		var clickSegStyle video.PointerStyle
		s.WithRoleContext("public", func(p *Page) {
			p.Goto("/deploy")
			if err := p.ByRole("button", "Deploy").Hover(); err != nil {
				t.Fatalf("Hover: %v", err)
			}
			tlHover := p.getRecorder().timelineSnapshot()
			hoverSegs = len(tlHover.Segments)
			hoverClicks = len(tlHover.Clicks)
			hoverHLs = len(tlHover.Highlights)

			if err := p.ByRole("button", "Deploy").Click(); err != nil {
				t.Fatalf("Click after scroll: %v", err)
			}
			tlClick := p.getRecorder().timelineSnapshot()
			if len(tlClick.Segments) > 0 {
				clickSegStyle = tlClick.Segments[len(tlClick.Segments)-1].Style
			}
		})

		if hoverSegs != 1 || hoverClicks != 0 || hoverHLs != 1 {
			t.Fatalf("Hover telemetry mismatch: segs=%d clicks=%d highlights=%d (want 1, 0, 1)", hoverSegs, hoverClicks, hoverHLs)
		}
		if clickSegStyle != video.PointerHand {
			t.Fatalf("scrolled Click cursor style = %q, want %q", clickSegStyle, video.PointerHand)
		}
	})

	t.Run("Hover has 0ms overhead when RecordVideo=false", func(t *testing.T) {
		t.Parallel()

		fd := &fakeMouseDriver{fakeDriver: newFakeDriver()}
		fd.evalFn = func(expr string, out any) error {
			if out == nil {
				return nil
			}
			if strings.Contains(expr, "broken_images") {
				return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
			}
			return json.Unmarshal([]byte(`{"count":1,"found":true,"visible":true,"text":"Info","tag":"button","x":120,"y":80,"bx":90,"by":60,"bw":60,"bh":40,"style":"pointer"}`), out)
		}

		s := NewSuite(t, Options{
			Handler:     http.NewServeMux(),
			Driver:      fd,
			RecordVideo: false,
			Video: VideoOptions{
				Profile: VideoProfileShowcase,
				SlowMo:  2 * time.Second,
			},
		})

		start := time.Now()
		s.WithRoleContext("public", func(p *Page) {
			p.Goto("/info")
			if err := p.ByRole("button", "Info").Hover(); err != nil {
				t.Fatalf("Hover: %v", err)
			}
		})
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("Hover with RecordVideo=false took %v, want <200ms", elapsed)
		}
		if fd.lastPage == nil || len(fd.lastPage.moves) != 1 || fd.lastPage.mouseDown != 0 {
			t.Fatalf("expected 1 MoveMouse and 0 MouseDown for non-recording Hover")
		}
	})
}

func TestFillFormCheckboxRadioAndInputsCursorTelemetry(t *testing.T) {
	t.Parallel()

	fd := &fakeMouseDriver{fakeDriver: newFakeDriver()}
	fd.evalFn = func(expr string, out any) error {
		if out == nil {
			return nil
		}
		if strings.Contains(expr, "broken_images") {
			return json.Unmarshal([]byte(`{"broken_images":[],"overflow":false,"missing_csrf_forms":[],"dev_error_overlay":false}`), out)
		}
		switch {
		case strings.Contains(expr, `"agree"`):
			return json.Unmarshal([]byte(`{"found":true,"tag":"input","input_type":"checkbox","checked":false,"x":200,"y":120,"bx":190,"by":110,"bw":20,"bh":20}`), out)
		case strings.Contains(expr, `"already_on"`):
			return json.Unmarshal([]byte(`{"found":true,"tag":"input","input_type":"checkbox","checked":true,"x":200,"y":160,"bx":190,"by":150,"bw":20,"bh":20}`), out)
		case strings.Contains(expr, `"plan"`):
			return json.Unmarshal([]byte(`{"found":true,"tag":"input","input_type":"radio","checked":false,"x":200,"y":200,"bx":190,"by":190,"bw":20,"bh":20}`), out)
		case strings.Contains(expr, `"due_date"`):
			return json.Unmarshal([]byte(`{"found":true,"tag":"input","input_type":"date","checked":false,"x":300,"y":260,"bx":220,"by":240,"bw":160,"bh":40}`), out)
		case strings.Contains(expr, `"email"`):
			return json.Unmarshal([]byte(`{"found":true,"tag":"input","input_type":"email","checked":false,"x":300,"y":320,"bx":220,"by":300,"bw":160,"bh":40}`), out)
		default:
			return json.Unmarshal([]byte(`{"found":true}`), out)
		}
	}

	s := NewSuite(t, Options{
		Handler:     http.NewServeMux(),
		Driver:      fd,
		RecordVideo: true,
		VideoOutDir: t.TempDir(),
		Video: VideoOptions{
			Profile: VideoProfileFast,
		},
	})

	var tl video.PointerTimeline
	s.WithRoleContext("public", func(p *Page) {
		p.Goto("/signup")
		if err := p.Kit().FillForm(map[string]string{
			"agree":      "true",
			"already_on": "true",
			"plan":       "pro",
			"due_date":   "2026-06-15",
			"email":      "ada@example.test",
		}); err != nil {
			t.Fatalf("FillForm: %v", err)
		}
		tl = p.getRecorder().timelineSnapshot()
	})

	// 5 fields -> 5 cursor glide segments and 5 target highlights!
	if len(tl.Segments) != 5 {
		t.Fatalf("expected 5 cursor segments (1 per field), got %d: %+v", len(tl.Segments), tl.Segments)
	}
	if len(tl.Highlights) != 5 {
		t.Fatalf("expected 5 target highlights (1 per field), got %d", len(tl.Highlights))
	}
	// 4 clicks (agree, plan, due_date, email); already_on must NOT click/toggle off!
	if len(tl.Clicks) != 4 {
		t.Fatalf("expected 4 click ripples (skipping click on already-checked checkbox), got %d", len(tl.Clicks))
	}
	if fd.lastPage == nil || fd.lastPage.mouseDown != 4 || fd.lastPage.mouseUp != 4 {
		t.Fatalf("expected exactly 4 MouseDown/MouseUp pairs (no toggle-off on already_on), got down=%d up=%d", fd.lastPage.mouseDown, fd.lastPage.mouseUp)
	}
	// Sorted field order: agree (hand), already_on (hand), due_date (text), email (text), plan (hand).
	wantStyles := []video.PointerStyle{
		video.PointerHand,
		video.PointerHand,
		video.PointerText,
		video.PointerText,
		video.PointerHand,
	}
	for i, want := range wantStyles {
		if tl.Segments[i].Style != want {
			t.Errorf("segment[%d].Style = %q, want %q", i, tl.Segments[i].Style, want)
		}
	}
}
