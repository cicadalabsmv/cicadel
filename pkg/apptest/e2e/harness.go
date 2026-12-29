package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

const (
	defaultLocatorTimeout = 5 * time.Second
	maxBeatDuration       = 5 * time.Second
)

// WorkflowMeta attaches user-story and workflow metadata to an E2E test suite
// for structured reporting, role filtering, and video chapter generation.
type WorkflowMeta struct {
	ID             string
	Role           string
	Title          string
	Story          string
	Module         string
	SpecFile       string
	LifecycleChain string
}

// Options configures NewSuite.
type Options struct {
	// Handler serves the application under test directly.
	Handler http.Handler
	// ProjectBuilder constructs a Cicadel Application directly.
	ProjectBuilder func() (*cicadel.Application, error)
	// BuildFunc integrates with apptest.StartProject (e.g., project.Build).
	BuildFunc apptest.BuildFunc
	// ProjectOptions configures apptest.StartProject when BuildFunc is set.
	ProjectOptions apptest.ProjectOptions

	// ListenAddr defaults to "127.0.0.1:0". When explicitly specified and
	// already in use, NewSuite fails immediately rather than hitting an
	// existing server (such as cicadel dev).
	ListenAddr string

	// Viewport defaults to ViewportDesktop or CICADEL_E2E_VIEWPORT.
	Viewport Viewport

	// RecordVideo enables screencast capture. Auto-enabled when CICADEL_E2E_VIDEO=1.
	RecordVideo bool
	// VideoOutDir defaults to CICADEL_E2E_OUT_DIR or ".cicadel/e2e/clips".
	VideoOutDir string
	// Video configures pacing, cursor compositing, FPS, and overlay defaults
	// when RecordVideo is enabled (zero overhead when RecordVideo is false).
	Video VideoOptions
	// RoleFilter defaults to CICADEL_E2E_ROLE. Non-matching Workflow calls skip cleanly.
	RoleFilter string

	// LoginPath defaults to "/accounts/login".
	LoginPath string
	// LoginFunc overrides the default form-based login flow.
	LoginFunc func(page *Page, persona Persona) error
	// Personas maps role names to synthetic Persona credentials.
	Personas map[string]Persona

	// ChromePath overrides automatic Chrome discovery.
	ChromePath string
	// Driver injects a custom or fake Driver (primarily for unit tests).
	Driver Driver

	// Health sets default runtime health options for pages created by this Suite.
	Health HealthOptions
	// Timeout sets the default auto-waiting locator/navigation timeout (default 5s).
	Timeout time.Duration
}

// Suite owns an isolated ephemeral HTTP server, optional Cicadel project
// harness, shared browser Driver, and multi-role sessions for a test.
type Suite struct {
	t       testing.TB
	opts    Options
	baseURL string
	server  *http.Server
	project *apptest.ProjectHarness

	mu           sync.Mutex
	driver       Driver
	ownsDriver   bool
	workflow     WorkflowMeta
	roleSessions map[string]*Page
}

// NewSuite boots an isolated loopback HTTP server for the target application
// and registers complete teardown on t.Cleanup.
func NewSuite(t testing.TB, opts Options) *Suite {
	t.Helper()

	resolved := resolveOptions(t, opts)
	handler, projectHarness := buildSuiteHandler(t, resolved)

	listenAddr := strings.TrimSpace(resolved.ListenAddr)
	explicitAddr := listenAddr != ""
	if !explicitAddr {
		listenAddr = "127.0.0.1:0"
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		if explicitAddr {
			t.Fatalf("e2e: failed to bind explicit ListenAddr %q (%v); refusing to connect to an already-running server (such as cicadel dev). Leave ListenAddr empty to use an isolated ephemeral 127.0.0.1:0 port", listenAddr, err)
		}
		t.Fatalf("e2e: failed to bind loopback listener %q: %v", listenAddr, err)
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()

	baseURL := "http://" + ln.Addr().String()
	s := &Suite{
		t:            t,
		opts:         resolved,
		baseURL:      baseURL,
		server:       srv,
		project:      projectHarness,
		driver:       resolved.Driver,
		roleSessions: make(map[string]*Page),
	}

	t.Cleanup(func() {
		s.cleanup()
	})

	return s
}

func resolveOptions(t testing.TB, opts Options) Options {
	t.Helper()
	if opts.Viewport.Width <= 0 || opts.Viewport.Height <= 0 {
		if envVP := strings.TrimSpace(os.Getenv("CICADEL_E2E_VIEWPORT")); envVP != "" {
			vp, err := ParseViewport(envVP)
			if err != nil {
				t.Fatalf("e2e: invalid CICADEL_E2E_VIEWPORT: %v", err)
			}
			opts.Viewport = vp
		} else {
			opts.Viewport = ViewportDesktop
		}
	} else {
		opts.Viewport = opts.Viewport.normalized()
	}

	if !opts.RecordVideo {
		envRec := strings.ToLower(strings.TrimSpace(os.Getenv("CICADEL_E2E_VIDEO")))
		if envRec == "1" || envRec == "true" || envRec == "yes" {
			opts.RecordVideo = true
		}
	}
	if strings.TrimSpace(opts.VideoOutDir) == "" {
		if envDir := strings.TrimSpace(os.Getenv("CICADEL_E2E_OUT_DIR")); envDir != "" {
			opts.VideoOutDir = envDir
		} else {
			opts.VideoOutDir = filepath.Join(".cicadel", "e2e", "clips")
		}
	}
	opts.Video = resolveVideoOptions(t, opts.Video, opts.RecordVideo)
	if strings.TrimSpace(opts.RoleFilter) == "" {
		opts.RoleFilter = strings.TrimSpace(os.Getenv("CICADEL_E2E_ROLE"))
	}
	if strings.TrimSpace(opts.LoginPath) == "" {
		opts.LoginPath = "/accounts/login"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultLocatorTimeout
	}
	if opts.Personas == nil {
		primary, _ := DefaultTenants()
		opts.Personas = primary.Personas
	}
	return opts
}

func buildSuiteHandler(t testing.TB, opts Options) (http.Handler, *apptest.ProjectHarness) {
	t.Helper()
	if opts.Handler != nil {
		return opts.Handler, nil
	}
	if opts.BuildFunc != nil {
		stripAmbientSecrets(t)
		pOpts := opts.ProjectOptions
		if pOpts.Env == nil {
			pOpts.Env = map[string]string{}
		}
		if _, exists := pOpts.Env["CICADEL_ALLOWED_HOSTS"]; !exists {
			pOpts.Env["CICADEL_ALLOWED_HOSTS"] = "127.0.0.1,localhost,testserver"
		}
		h := apptest.StartProject(t, opts.BuildFunc, pOpts)
		return h.App, h
	}
	if opts.ProjectBuilder != nil {
		stripAmbientSecrets(t)
		app, err := opts.ProjectBuilder()
		if err != nil {
			t.Fatalf("e2e: ProjectBuilder failed: %v", err)
		}
		startCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := app.Start(startCtx); err != nil {
			t.Fatalf("e2e: start application: %v", err)
		}
		t.Cleanup(func() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer closeCancel()
			_ = app.Close(closeCtx)
		})
		return app, nil
	}
	t.Fatal("e2e: Options requires one of Handler, BuildFunc, or ProjectBuilder")
	return nil, nil
}

var ambientSecretPrefixes = []string{
	"AWS_",
	"STRIPE_",
	"OPENAI_",
	"ANTHROPIC_",
	"RESEND_",
	"SENDGRID_",
}

// stripAmbientSecrets clears sensitive ambient provider credentials from the
// test process environment when booting an isolated project harness.
func stripAmbientSecrets(t testing.TB) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if key == "CICADEL_SECRET_KEY" {
			t.Setenv(key, "")
			continue
		}
		for _, prefix := range ambientSecretPrefixes {
			if strings.HasPrefix(key, prefix) {
				t.Setenv(key, "")
				break
			}
		}
	}
}

// BaseURL returns the isolated loopback server base URL (e.g. http://127.0.0.1:54321).
func (s *Suite) BaseURL() string {
	return s.baseURL
}

// Project returns the underlying apptest.ProjectHarness when BuildFunc was used.
func (s *Suite) Project() *apptest.ProjectHarness {
	return s.project
}

// Options returns a copy of the resolved suite options.
func (s *Suite) Options() Options {
	return s.opts
}

// Workflow attaches workflow metadata to the suite. When RoleFilter is active
// (via Options.RoleFilter or CICADEL_E2E_ROLE) and meta.Role does not match,
// Workflow skips the current test cleanly.
func (s *Suite) Workflow(meta WorkflowMeta) *Suite {
	s.t.Helper()
	s.mu.Lock()
	s.workflow = meta
	s.mu.Unlock()

	if filter := strings.TrimSpace(s.opts.RoleFilter); filter != "" && strings.TrimSpace(meta.Role) != "" {
		if !strings.EqualFold(filter, strings.TrimSpace(meta.Role)) {
			s.t.Skipf("e2e: skipping workflow %s (role %q does not match role filter %q)", meta.ID, meta.Role, filter)
		}
	}
	return s
}

// CurrentWorkflow returns the currently attached WorkflowMeta.
func (s *Suite) CurrentWorkflow() WorkflowMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workflow
}

// Beat pauses for d (capped at 5s) when video recording is enabled, and is a
// zero-overhead 0ms no-op when video recording is disabled.
func (s *Suite) Beat(d time.Duration) {
	if !s.opts.RecordVideo || d <= 0 {
		return
	}
	if d > maxBeatDuration {
		d = maxBeatDuration
	}
	time.Sleep(d)
}

// ResolveURL turns a relative path into a full loopback URL against BaseURL.
func (s *Suite) ResolveURL(pathOrURL string) string {
	trimmed := strings.TrimSpace(pathOrURL)
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return s.baseURL + trimmed
}

func (s *Suite) ensureDriver(ctx context.Context) (Driver, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.driver != nil {
		return s.driver, nil
	}
	d, err := NewCDPDriver(ctx, CDPDriverOptions{
		ChromePath: s.opts.ChromePath,
	})
	if err != nil {
		return nil, fmt.Errorf("e2e: start Chrome driver: %w", err)
	}
	s.driver = d
	s.ownsDriver = true
	return d, nil
}

func (s *Suite) cleanup() {
	s.mu.Lock()
	sessions := make([]*Page, 0, len(s.roleSessions))
	for _, p := range s.roleSessions {
		sessions = append(sessions, p)
	}
	s.roleSessions = make(map[string]*Page)
	driver := s.driver
	ownsDriver := s.ownsDriver
	s.driver = nil
	s.ownsDriver = false
	s.mu.Unlock()

	for _, p := range sessions {
		p.teardownAndCheck()
	}

	if ownsDriver && driver != nil {
		_ = driver.Close()
	}
	if s.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.server.Shutdown(ctx)
	}
}
