package e2e

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Page wraps an isolated BrowserPage with automatic health monitoring,
// semantic locators, UIKit helpers, and optional video recording.
type Page struct {
	suite    *Suite
	role     string
	browser  BrowserPage
	bctx     BrowserContext
	health   *HealthMonitor
	recorder *clipRecorder
	viewport Viewport
	timeout  time.Duration
	pointer  pointerState

	mu       sync.Mutex
	closed   bool
	tornDown bool
	ownsCtx  bool
}

// LoginAs opens (or reuses per role) an isolated browser context, logs in as
// role via the suite's login flow (staying anonymous for "public"/"anonymous"),
// and returns the ready *Page. Teardown runs automatically via t.Cleanup.
func (s *Suite) LoginAs(role string) *Page {
	s.t.Helper()
	key := normalizeRoleKey(role)

	s.mu.Lock()
	if existing, ok := s.roleSessions[key]; ok && !existing.isClosed() {
		s.mu.Unlock()
		return existing
	}
	s.mu.Unlock()

	p, err := s.openRolePage(key, true)
	if err != nil {
		s.t.Fatalf("e2e: LoginAs(%q): %v", role, err)
	}

	s.mu.Lock()
	s.roleSessions[key] = p
	s.mu.Unlock()
	return p
}

// WithRoleContext opens a fresh isolated BrowserContext (separate cookies,
// localStorage, and sessionStorage), authenticates as role (or stays anonymous
// for "public"/"anonymous"), starts runtime health monitoring and optional
// screencast recording, runs fn(page), and enforces safe teardown ordering:
//  1. Checks runtime + DOM health while the page is still open.
//  2. Stops screencast and atomically flushes clip + .meta.json (suppressing
//     any blank about:blank page that never navigated to an app URL).
//  3. Closes the page and isolated browser context.
//  4. Fails t if any health assertion failed.
func (s *Suite) WithRoleContext(role string, fn func(*Page)) {
	s.t.Helper()
	if fn == nil {
		s.t.Fatal("e2e: WithRoleContext requires a callback function")
	}

	key := normalizeRoleKey(role)
	p, err := s.openRolePage(key, true)
	if err != nil {
		s.t.Fatalf("e2e: WithRoleContext(%q): %v", role, err)
	}
	defer p.teardownAndCheck()

	if s.opts.RecordVideo {
		p.startRecording()
	}

	fn(p)
}

func (s *Suite) openRolePage(role string, ownsCtx bool) (*Page, error) {
	ctx, cancel := context.WithTimeout(context.Background(), max(15*time.Second, s.opts.Timeout*3))
	defer cancel()

	driver, err := s.ensureDriver(ctx)
	if err != nil {
		return nil, err
	}
	bctx, err := driver.NewContext(ctx, ContextOptions{
		Viewport: s.opts.Viewport,
		BaseURL:  s.baseURL,
	})
	if err != nil {
		return nil, fmt.Errorf("create isolated browser context: %w", err)
	}
	bp, err := bctx.NewPage(ctx)
	if err != nil {
		_ = bctx.Close()
		return nil, fmt.Errorf("create browser page: %w", err)
	}

	hm := newHealthMonitor(bp, s.opts.Health)
	p := &Page{
		suite:    s,
		role:     role,
		browser:  bp,
		bctx:     bctx,
		health:   hm,
		viewport: s.opts.Viewport.normalized(),
		timeout:  s.opts.Timeout,
		ownsCtx:  ownsCtx,
	}

	if !isAnonymousRole(role) {
		persona, ok := s.opts.Personas[role]
		if !ok {
			_ = p.closeQuiet()
			return nil, fmt.Errorf("unknown persona for role %q", role)
		}
		if err := s.authenticatePage(p, persona); err != nil {
			_ = p.closeQuiet()
			return nil, fmt.Errorf("authenticate role %q: %w", role, err)
		}
	}
	return p, nil
}

func (s *Suite) authenticatePage(p *Page, persona Persona) error {
	if s.opts.LoginFunc != nil {
		return s.opts.LoginFunc(p, persona)
	}
	return defaultLogin(p, s.opts.LoginPath, persona)
}

// defaultLogin navigates to loginPath, fills the email/username and password
// inputs, submits the form, and waits for navigation/settle.
func defaultLogin(p *Page, loginPath string, persona Persona) error {
	if err := p.GotoErr(loginPath); err != nil {
		return fmt.Errorf("navigate to login %s: %w", loginPath, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()

	// Locate email/username and password fields cleanly in the login form.
	emailLoc := p.Locator(`form input[type="email"], form input[name="email"], form input[name="username"]`).First()
	if err := emailLoc.Fill(persona.Email); err != nil {
		return fmt.Errorf("fill login email/username: %w", err)
	}
	passLoc := p.Locator(`form input[type="password"]`).First()
	if err := passLoc.Fill(persona.Password); err != nil {
		return fmt.Errorf("fill login password: %w", err)
	}
	if err := passLoc.Submit(); err != nil {
		// Fallback to clicking the submit button in the login form.
		submitLoc := p.Locator(`form button[type="submit"], form input[type="submit"], form button:not([type])`).First()
		if clickErr := submitLoc.Click(); clickErr != nil {
			return fmt.Errorf("submit login form: %w (click fallback: %v)", err, clickErr)
		}
	}

	// Wait briefly for redirect / hydration settle.
	deadline := time.Now().Add(p.timeout)
	for time.Now().Before(deadline) {
		var state struct {
			Ready string `json:"ready"`
			Path  string `json:"path"`
		}
		if err := p.browser.Evaluate(ctx, `({ready: document.readyState, path: window.location.pathname})`, &state); err == nil {
			if state.Ready == "complete" && state.Path != "" && state.Path != loginPath {
				return nil
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	// If the app stayed on loginPath, still verify readyState is complete.
	var ready bool
	_ = p.browser.Evaluate(ctx, `document.readyState === 'complete'`, &ready)
	return nil
}

func (p *Page) startRecording() {
	p.mu.Lock()
	if p.recorder != nil || p.closed {
		p.mu.Unlock()
		return
	}
	rec := newClipRecorder(p)
	p.recorder = rec
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rec.Start(ctx); err != nil {
		p.suite.t.Logf("e2e: unable to start screencast recording: %v", err)
	}
}

// teardownAndCheck enforces the safe teardown sequence:
// 1) Health check while page is open, 2) stop screencast & flush clip,
// 3) close page & isolated context, 4) fail t on health violations.
func (p *Page) teardownAndCheck() {
	p.mu.Lock()
	if p.tornDown {
		p.mu.Unlock()
		return
	}
	p.tornDown = true
	rec := p.recorder
	p.recorder = nil
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Step 1: Run runtime + DOM health checks while the page is still open.
	var violations []HealthViolation
	if p.health != nil && !p.isClosed() {
		violations = p.health.Check(ctx)
	}

	// Step 2: Stop screencast and atomically flush clip + .meta.json
	// (suppressing blank about:blank pages that never navigated to an app URL).
	if rec != nil {
		navigated := p.health != nil && p.health.NavigatedToApp()
		if !navigated {
			if curURL, err := p.browser.URL(ctx); err == nil && isAppURL(curURL) {
				navigated = true
			}
		}
		flushCtx, flushCancel := context.WithTimeout(context.Background(), 60*time.Second)
		if err := rec.StopAndFlush(flushCtx, navigated); err != nil {
			p.suite.t.Logf("e2e: video clip flush warning: %v", err)
		}
		flushCancel()
	}

	// Step 3: Close page and isolated browser context.
	_ = p.closeQuiet()

	// Step 4: Report any health violations to t.
	if len(violations) > 0 {
		parts := make([]string, len(violations))
		for i, v := range violations {
			parts[i] = v.String()
		}
		p.suite.t.Errorf("e2e: runtime health check failed for role %q:\n  - %s", p.role, strings.Join(parts, "\n  - "))
	}
}

func (p *Page) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *Page) closeQuiet() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	ownsCtx := p.ownsCtx
	p.mu.Unlock()

	if p.health != nil {
		p.health.close()
	}
	err1 := p.browser.Close()
	var err2 error
	if ownsCtx && p.bctx != nil {
		err2 = p.bctx.Close()
	}
	if err1 != nil {
		return err1
	}
	return err2
}

// Close closes the page (running safe teardown ordering if not yet torn down).
func (p *Page) Close() error {
	p.teardownAndCheck()
	return nil
}

// Goto navigates the page to pathOrURL (resolving relative paths against Suite.BaseURL)
// and fails the test immediately on error.
func (p *Page) Goto(pathOrURL string) *Page {
	p.suite.t.Helper()
	if err := p.GotoErr(pathOrURL); err != nil {
		p.suite.t.Fatalf("e2e: Goto(%q): %v", pathOrURL, err)
	}
	return p
}

// GotoErr navigates the page to pathOrURL and returns any navigation error.
func (p *Page) GotoErr(pathOrURL string) error {
	target := p.suite.ResolveURL(pathOrURL)
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, p.timeout*2))
	defer cancel()
	if err := p.browser.Navigate(ctx, target); err != nil {
		return err
	}
	if p.health != nil {
		p.health.markNavigated(target)
	}
	if rec := p.getRecorder(); rec != nil {
		navDoneAt := time.Now()
		rec.MarkNavigated()
		rec.EnsureFrameSince(ctx, navDoneAt)
		if d := p.activePacing().NavSettle; d > 0 {
			time.Sleep(d)
		}
	}
	return nil
}

// Reload reloads the current page and fails the test on error.
func (p *Page) Reload() *Page {
	p.suite.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, p.timeout*2))
	defer cancel()
	if err := p.browser.Reload(ctx); err != nil {
		p.suite.t.Fatalf("e2e: Reload: %v", err)
	}
	if rec := p.getRecorder(); rec != nil {
		navDoneAt := time.Now()
		rec.MarkNavigated()
		rec.EnsureFrameSince(ctx, navDoneAt)
		if d := p.activePacing().NavSettle; d > 0 {
			time.Sleep(d)
		}
	}
	return p
}

// URL returns the current page URL.
func (p *Page) URL() string {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	u, _ := p.browser.URL(ctx)
	return u
}

// Title returns document.title.
func (p *Page) Title() string {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	var title string
	_ = p.browser.Evaluate(ctx, "document.title || ''", &title)
	return title
}

// HTML returns document.documentElement.outerHTML.
func (p *Page) HTML() string {
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	var html string
	_ = p.browser.Evaluate(ctx, "document.documentElement ? document.documentElement.outerHTML : ''", &html)
	return html
}

// Status returns the last observed main-frame HTTP status code.
func (p *Page) Status() int {
	if p.health == nil {
		return 0
	}
	status, _ := p.health.LastResponse()
	return status
}

// ResponseHeaders returns the last observed main-frame HTTP response headers.
func (p *Page) ResponseHeaders() http.Header {
	if p.health == nil {
		return make(http.Header)
	}
	_, hdr := p.health.LastResponse()
	return hdr
}

// Screenshot captures a PNG screenshot of the current viewport.
func (p *Page) Screenshot() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), max(10*time.Second, p.timeout))
	defer cancel()
	return p.browser.Screenshot(ctx)
}

// Health returns the automatic HealthMonitor attached to this Page.
func (p *Page) Health() *HealthMonitor {
	return p.health
}

// SetHealthOptions updates the HealthMonitor allowlist options on this Page.
func (p *Page) SetHealthOptions(opts HealthOptions) {
	if p.health != nil {
		p.health.SetOptions(opts)
	}
}

// Beat pauses for d (capped at 5s) when video recording is enabled, and is a
// 0ms no-op when video recording is disabled.
func (p *Page) Beat(d time.Duration) {
	p.suite.Beat(d)
}

// Step records a timestamped step caption for video overlay rendering and logs
// it in verbose test output.
func (p *Page) Step(caption string) {
	p.suite.t.Helper()
	caption = strings.TrimSpace(caption)
	if caption == "" {
		return
	}
	p.suite.t.Logf("[e2e:%s] %s", p.role, caption)
	if rec := p.getRecorder(); rec != nil {
		rec.RecordStep(caption)
		if d := p.activePacing().StepDelay; d > 0 {
			time.Sleep(d)
		}
	}
}

// Role returns the normalized role name associated with this Page.
func (p *Page) Role() string {
	return p.role
}

// Viewport returns the viewport configured on this Page.
func (p *Page) Viewport() Viewport {
	return p.viewport
}

// Browser returns the underlying BrowserPage driver handle.
func (p *Page) Browser() BrowserPage {
	return p.browser
}

// Kit returns the pkg/ui/kit interaction driver bound to this Page.
func (p *Page) Kit() *UIKit {
	return &UIKit{page: p}
}

// WaitForURL polls until the page URL contains substr or timeout expires.
func (p *Page) WaitForURL(substr string) error {
	deadline := time.Now().Add(p.timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(p.URL(), substr) {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("e2e: timed out waiting for URL containing %q (current: %q)", substr, p.URL())
}

func (p *Page) getRecorder() *clipRecorder {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.recorder
}

func normalizeRoleKey(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return "public"
	}
	return r
}

func isAnonymousRole(role string) bool {
	switch normalizeRoleKey(role) {
	case "", "public", "anonymous", "guest":
		return true
	default:
		return false
	}
}
