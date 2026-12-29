// Package cicadel composes explicitly registered Django-familiar apps.
package cicadel

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/cache"
	"github.com/cicadalabsmv/cicadel/pkg/cache/redis"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/internal/reqstate"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/bodylimit"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/riverqueue/river"
)

type Middleware func(http.Handler) http.Handler

// Chain composes middleware in declaration order so the first entry runs
// outermost (first on the request, last on the response). Nil entries are
// skipped.
func Chain(middleware ...Middleware) Middleware {
	copied := make([]Middleware, 0, len(middleware))
	for _, mw := range middleware {
		if mw != nil {
			copied = append(copied, mw)
		}
	}
	return func(next http.Handler) http.Handler {
		h := next
		for i := len(copied) - 1; i >= 0; i-- {
			h = copied[i](h)
		}
		return h
	}
}

// App describes one installed app: its routes, models, migrations, commands,
// checks and lifecycle hooks. Apps are registered explicitly in New.
type App struct {
	// Models declares owned runtime model types; registration never changes schemas.
	Models []Model
	// Permissions declares app-owned custom model actions for accounts to sync.
	Permissions []Permission

	// Components exports compiled typed contracts in this app namespace.
	Components []ui.Export
	// RenderHelpers registers app-owned typed helpers for request rendering.
	RenderHelpers []ui.HelperExport
	// ComponentAssets lists required paths within Static, validated at construction.
	ComponentAssets []string
	// ComponentOverrides are allowed only on the local project app.
	ComponentOverrides []ui.Export
	Name               string
	DependsOn          []string
	Routes             []urls.Route
	Migrations         fs.FS
	// MigrationDirectory is the authored checkout destination for offline generation.
	MigrationDirectory string
	// DatabaseAlias places this app's models and migration history on a named
	// PostgreSQL database. Empty means default.
	DatabaseAlias string
	// Manifest is required for distributable apps; local legacy apps may omit it.
	Manifest *Manifest
	// Commands are management commands keyed by their local name. An app
	// command is always namespaced with the app name and run as
	// "<app>:<command>": Commands{"seedqueen": fn} on the app "queen" runs
	// with
	//
	//	go run manage.go queen:seedqueen
	//
	// The bare name ("manage.go seedqueen") is not registered; manage.go
	// answers it with a "did you mean" hint. Names are lowercase letters,
	// digits, "_" and "-". "go run manage.go help" lists every command by its
	// full name; describe them in CommandHelp, keyed by the same local name.
	// The application runs Start before a command and Close after it.
	Commands map[string]Command
	// BuildCommands run without provider checks, runtime hooks or global app checks.
	// They must validate their own build inputs and must not mutate databases.
	// Like Commands they are namespaced and run as "<app>:<command>".
	BuildCommands map[string]Command
	Checks        map[string]Check
	SystemChecks  map[string]SystemCheck
	// CommandHelp describes runtime and build commands without executing them,
	// keyed by the local command name used in Commands and BuildCommands.
	CommandHelp map[string]string
	// Middleware applies only to this app's routes, in declaration order.
	Middleware []Middleware
	// Resources holds private app files. They are never served implicitly.
	Resources fs.FS
	// Static holds public assets published at <StaticURL><Name>/<path> with
	// content-hashed URLs. Resolve them with static.URL in request handlers.
	Static fs.FS
	// Fixtures holds JSON fixtures for loaddata, found by file name such as
	// "demo.json" or "demo". It is never read implicitly. It is also the
	// home of seed data: load starter rows once, after migrate, with
	// "go run manage.go loaddata --if-empty NAME", which skips a fixture
	// whose tables already have rows.
	Fixtures fs.FS
	// Start acquires this app's runtime resources when the application
	// starts: before the server accepts requests, before the worker runs
	// and before every app or project management command. It does not run
	// for migrate, showmigrations, check or the offline commands.
	//
	// Start must not assume a migrated schema. It can run against an empty
	// or partly migrated database, for example when a command or the server
	// is started before migrate, so it must not query or write application
	// tables. Open connections and clients, start background helpers and
	// return their cleanup; put seed and bootstrap data in Fixtures or a
	// data migration instead.
	Start Startup
	// Settings declares typed, environment-overridable package settings,
	// usually a *settings.Package. New resolves them from Settings.Env before
	// Start; check reports invalid values without printing them.
	Settings settings.PackageSettings
	// Events declares the typed events this app emits; each must be created
	// with events.New using this app's Name as owner.
	Events []events.Declaration
	// Subscriptions handle events declared by installed apps, including this
	// one. Handlers run in app dependency order, then in this order.
	Subscriptions []events.Subscription
	// Jobs declares River workers, periodic jobs and queues. The worker
	// management command runs every installed app's workers together, and
	// migrate applies River's schema when any app declares Jobs.
	Jobs *jobs.Jobs
}

// Application is the composed project: installed apps, router, middleware
// and services. New only constructs it. It becomes ready to serve requests
// when Start succeeds (Run and Serve call it) and stops when Close runs; see
// ServeHTTP.
type Application struct {
	Components     *ui.Registry
	Settings       settings.Settings
	Router         *urls.Router
	Apps           []App
	static         *static.Manifest
	keyring        *signing.Keyring
	events         *events.Dispatcher
	helpers        *ui.HelperRegistry
	baseCtx        context.Context
	handler        http.Handler
	installed      []App
	commands       map[string]Command
	buildCommands  map[string]bool
	lifecycleMu    sync.Mutex
	lifecycleState string
	cleanups       []appCleanup
	closeErr       error
	ready          atomic.Bool
	jobQueues      map[string]int
	cache          cache.Backend
	cacheClosed    bool
}

// New validates settings and apps and composes the application. It starts
// nothing: call Start, Run or Serve before using the result as an
// http.Handler, or ServeHTTP answers 503.
func New(s settings.Settings, apps []App, middleware ...Middleware) (*Application, error) {
	if e := s.Validate(); e != nil {
		return nil, e
	}
	s.AllowedHosts = append([]string(nil), s.AllowedHosts...)
	s.SecretKeyFallbacks = append([]string(nil), s.SecretKeyFallbacks...)
	s.FrameSources = append([]string(nil), s.FrameSources...)
	s.CSRFTrustedOrigins = append([]string(nil), s.CSRFTrustedOrigins...)
	var keyring *signing.Keyring
	if s.SecretKey != "" {
		var e error
		if keyring, e = signing.NewKeyring(s.SigningKeys()); e != nil {
			return nil, e
		}
	}
	apps = cloneApps(apps)
	if e := validateApps(apps); e != nil {
		return nil, e
	}
	if e := validateDatabasePlacement(s, apps); e != nil {
		return nil, e
	}
	ordered, e := Order(apps)
	if e != nil {
		return nil, e
	}
	if e := resolvePackageSettings(ordered, s.Env()); e != nil {
		return nil, e
	}
	var jobQueues map[string]int
	if value, ok := s.Env()(jobs.QueuesEnv); ok {
		if jobQueues, e = jobs.ParseQueues(value); e != nil {
			return nil, e
		}
	}
	contributions := make([]events.App, 0, len(ordered))
	for _, a := range ordered {
		contributions = append(contributions, events.App{Name: a.Name, Events: a.Events, Subscriptions: a.Subscriptions})
	}
	dispatcher, e := events.NewDispatcher(contributions...)
	if e != nil {
		return nil, e
	}
	components, e := ComponentRegistry(ordered)
	if e != nil {
		return nil, e
	}
	helperApps := make([]ui.HelperApp, 0, len(ordered))
	for _, a := range ordered {
		helperApps = append(helperApps, ui.HelperApp{Name: a.Name, Helpers: a.RenderHelpers})
	}
	helpers, e := ui.NewHelperRegistry(helperApps)
	if e != nil {
		return nil, e
	}
	sources := make([]static.Source, 0, len(ordered))
	for _, a := range ordered {
		sources = append(sources, static.Source{App: a.Name, Files: a.Static})
	}
	assets, e := static.NewManifest(s.StaticURL, sources)
	if e != nil {
		return nil, e
	}
	var routes []urls.Route
	for _, a := range ordered {
		for _, route := range a.Routes {
			for i := len(a.Middleware) - 1; i >= 0; i-- {
				route.Handler = a.Middleware[i](route.Handler)
			}
			routes = append(routes, route)
		}
	}
	r, e := urls.New(routes...)
	if e != nil {
		return nil, e
	}
	var h http.Handler = r
	for i := len(middleware) - 1; i >= 0; i-- {
		h = middleware[i](h)
	}
	if !assets.Empty() {
		h, e = withStatic(assets, routes, h)
		if e != nil {
			return nil, e
		}
	}
	backend, e := openCache(s.CacheURL)
	if e != nil {
		return nil, e
	}
	baseCtx := events.WithDispatcher(context.Background(), dispatcher)
	baseCtx = ui.WithHelperRegistry(baseCtx, helpers)
	baseCtx = urls.WithRouter(baseCtx, r)
	if len(s.FrameSources) > 0 {
		baseCtx = ui.WithFrameSources(baseCtx, s.FrameOrigins())
	}
	if keyring != nil {
		baseCtx = signing.WithKeyring(baseCtx, keyring)
	}
	if assets != nil && !assets.Empty() {
		baseCtx = static.WithManifest(baseCtx, assets)
	}
	app := &Application{Components: components, Settings: s, Router: r, Apps: cloneApps(ordered), static: assets, keyring: keyring, events: dispatcher, helpers: helpers, baseCtx: baseCtx, installed: ordered, commands: map[string]Command{}, buildCommands: map[string]bool{}, jobQueues: jobQueues, cache: backend}
	next := h
	h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(app.requestContext(r.Context())))
	})
	app.handler = limits(s, h)
	needsStartup := false
	for _, installed := range ordered {
		if installed.Start != nil || installed.Manifest != nil || installed.Settings != nil || len(installed.Checks) > 0 || len(installed.SystemChecks) > 0 {
			needsStartup = true
		}
		for name, command := range installed.BuildCommands {
			qualified := installed.Name + ":" + name
			app.commands[qualified] = app.withContext(command)
			app.buildCommands[qualified] = true
		}
		for name, command := range installed.Commands {
			app.commands[installed.Name+":"+name] = app.withContext(command)
		}
	}
	app.ready.Store(!needsStartup)
	return app, nil
}

// withStatic serves the manifest at a local prefix ahead of global middleware.
// The manifest is already attached to the request context by Application.Context.
func withStatic(assets *static.Manifest, routes []urls.Route, next http.Handler) (http.Handler, error) {
	if !assets.Local() {
		return next, nil
	}
	prefix := assets.Base()
	for _, route := range routes {
		if strings.HasPrefix(route.Path, prefix) || route.Path+"/" == prefix {
			return nil, fmt.Errorf("route %s path %s conflicts with static URL %s", route.Name, route.Path, prefix)
		}
	}
	files := http.StripPrefix(strings.TrimSuffix(prefix, "/"), assets.Handler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, prefix) {
			files.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	}), nil
}

// Signer returns a signer for purpose using Settings.SecretKey and its
// fallbacks. Handlers can use signing.For with the request context instead.
// It returns signing.ErrNoKey when no secret key is configured.
func (a *Application) Signer(purpose string) (*signing.Signer, error) {
	return a.keyring.Signer(purpose)
}

type appContext struct {
	parent    context.Context
	base      context.Context
	hasState  bool
	reqState  reqstate.State
}

func (c *appContext) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c *appContext) Done() <-chan struct{}       { return c.parent.Done() }
func (c *appContext) Err() error                  { return c.parent.Err() }
func (c *appContext) Value(key any) any {
	if c.hasState {
		if _, ok := key.(reqstate.Key); ok {
			return &c.reqState
		}
	}
	if v := c.base.Value(key); v != nil {
		return v
	}
	return c.parent.Value(key)
}

// Context returns ctx carrying the application's per-request services: the
// event dispatcher, signing keys, static-file manifest, URL router (for
// urls.Reverse) and embed frame sources (for ui.Embed). Requests, Start and
// cleanup hooks and app commands receive them automatically; call Context for
// other work the application owns, such as background jobs, so that events
// reach their subscribers and signing.For and static.URL work there too.
func (a *Application) Context(ctx context.Context) context.Context {
	if a.baseCtx != nil {
		return &appContext{parent: ctx, base: a.baseCtx}
	}
	ctx = events.WithDispatcher(ctx, a.events)
	ctx = ui.WithHelperRegistry(ctx, a.helpers)
	ctx = urls.WithRouter(ctx, a.Router)
	if len(a.Settings.FrameSources) > 0 {
		ctx = ui.WithFrameSources(ctx, a.Settings.FrameOrigins())
	}
	if a.keyring != nil {
		ctx = signing.WithKeyring(ctx, a.keyring)
	}
	if a.static != nil && !a.static.Empty() {
		ctx = static.WithManifest(ctx, a.static)
	}
	return ctx
}

func (a *Application) requestContext(ctx context.Context) context.Context {
	return &appContext{parent: ctx, base: a.baseCtx, hasState: true}
}

func (a *Application) withContext(command Command) Command {
	return func(ctx context.Context, args []string) error { return command(a.Context(ctx), args) }
}

// Events returns the dispatcher built from the installed apps' events and
// subscriptions.
func (a *Application) Events() *events.Dispatcher { return a.events }

// Static returns the immutable static-file manifest built from App.Static.
func (a *Application) Static() *static.Manifest { return a.static }

// ServeHTTP serves a request through the global middleware and the router.
//
// The application must be running. Until Start has returned successfully,
// and again after Close, every request is answered with
// "503 Application is not running" whenever an installed app has a Start
// hook, a Manifest, package Settings or checks, which includes every
// standard project. Run and Serve call Start themselves. Code that uses the
// application as a plain http.Handler, such as an integration test driving
// project.Build, must call Start first and Close afterwards; apptest.New and
// apptest.FromManager do both.
func (a *Application) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.ready.Load() {
		http.Error(w, "Application is not running", http.StatusServiceUnavailable)
		return
	}
	a.handler.ServeHTTP(w, r)
}

// Order resolves dependencies stably and rejects unknown apps and cycles.
func Order(apps []App) ([]App, error) {
	byName := map[string]App{}
	for _, a := range apps {
		if a.Name == "" {
			return nil, fmt.Errorf("app name is required")
		}
		if _, ok := byName[a.Name]; ok {
			return nil, fmt.Errorf("duplicate app %q", a.Name)
		}
		byName[a.Name] = a
	}
	state := map[string]int{}
	var out []App
	var visit func(string) error
	visit = func(name string) error {
		a, ok := byName[name]
		if !ok {
			return fmt.Errorf("unknown app dependency %q", name)
		}
		if state[name] == 1 {
			return fmt.Errorf("app dependency cycle at %q", name)
		}
		if state[name] == 2 {
			return nil
		}
		state[name] = 1
		dependencies := append([]string{}, a.DependsOn...)
		if a.Manifest != nil {
			for _, requirement := range a.Manifest.Requires {
				dependencies = append(dependencies, requirement.Name)
			}
		}
		for _, d := range dependencies {
			if e := visit(d); e != nil {
				return e
			}
		}
		state[name] = 2
		out = append(out, a)
		return nil
	}
	for _, a := range apps {
		if e := visit(a.Name); e != nil {
			return nil, e
		}
	}
	return out, nil
}
func limits(s settings.Settings, next http.Handler) http.Handler {
	proxies, _ := s.Proxies() // Validate rejected invalid entries earlier.
	hostMatcher := settings.NewHostMatcher(s.AllowedHosts)
	allowAnyHost := s.Debug && len(s.AllowedHosts) == 0
	policy := s.Policy()
	hsts := ""
	if s.HSTSSeconds > 0 && !s.Debug {
		hsts = "max-age=" + strconv.Itoa(s.HSTSSeconds)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = forwarded(proxies, r)
		if !allowAnyHost && !hostMatcher.Match(r.Host) {
			http.Error(w, "Invalid host", http.StatusBadRequest)
			return
		}
		secure := security.IsHTTPS(r)
		if s.SecureRedirect && !s.Debug && !secure {
			http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusPermanentRedirect)
			return
		}
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "same-origin")
		header.Set("X-Frame-Options", "DENY")
		if hsts != "" && secure {
			header.Set("Strict-Transport-Security", hsts)
		}
		if policy != "" {
			// Handlers may replace it with a stricter page-specific policy.
			header.Set("Content-Security-Policy", policy)
		}
		r = bodylimit.Apply(w, r, s.MaxBodyBytes)
		defer func() {
			if v := recover(); v != nil {
				if pr, ok := w.(interface{ ReportPanic(any) }); ok {
					pr.ReportPanic(v)
				}
				slog.Error("request panic", "method", r.Method)
				http.Error(w, "Internal Server Error", 500)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// Serve accepts a listener so tests and deployments control socket ownership.
func (a *Application) Serve(ctx context.Context, listener net.Listener) (result error) {
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), a.Settings.ShutdownTimeout)
		defer cancel()
		result = errors.Join(result, a.Close(closeCtx))
	}()
	if ctx.Err() != nil {
		_ = listener.Close()
		return nil
	}
	if e := a.Start(ctx); e != nil {
		_ = listener.Close()
		if errors.Is(e, context.Canceled) && ctx.Err() != nil {
			return nil
		}
		return e
	}
	s := &http.Server{ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelError), Handler: a, ReadHeaderTimeout: a.Settings.ReadTimeout, ReadTimeout: a.Settings.ReadTimeout, WriteTimeout: a.Settings.WriteTimeout, IdleTimeout: a.Settings.IdleTimeout}
	done := make(chan error, 1)
	go func() { done <- s.Serve(listener) }()
	select {
	case e := <-done:
		if errors.Is(e, http.ErrServerClosed) {
			return nil
		}
		return e
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), a.Settings.ShutdownTimeout)
		defer cancel()
		e := s.Shutdown(shutdown)
		if e != nil {
			_ = s.Close()
		}
		<-done
		return e
	}
}
func (a *Application) Run(ctx context.Context) error {
	l, e := net.Listen("tcp", a.Settings.Address)
	if e != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), a.Settings.ShutdownTimeout)
		defer cancel()
		return errors.Join(e, a.Close(closeCtx))
	}
	slog.Info("serving", "address", l.Addr().String())
	return a.Serve(ctx, l)
}

// Health returns a small readiness handler with a bounded check.
func Health(check func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if check != nil {
			if e := check(ctx); e != nil {
				http.Error(w, "unavailable", 503)
				return
			}
		}
		w.WriteHeader(204)
	}
}

// forwarded applies X-Forwarded-For and X-Forwarded-Proto only when the
// direct peer is a trusted proxy. The client address is the rightmost
// untrusted entry, so clients cannot spoof it by prepending values. When
// multiple trusted proxies chain X-Forwarded-For and X-Forwarded-Proto, the
// protocol entry corresponding to the outermost trusted hop is selected.
func forwarded(proxies []netip.Prefix, r *http.Request) *http.Request {
	if len(proxies) == 0 {
		return r
	}
	trusted := func(raw string) (netip.Addr, bool) {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil {
			return addr, false
		}
		addr = addr.Unmap()
		for _, p := range proxies {
			if p.Contains(addr) {
				return addr, true
			}
		}
		return addr, false
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if _, ok := trusted(peer); !ok {
		return r
	}
	remoteAddr := r.RemoteAddr
	trustedHops := 0
	if xff := r.Header["X-Forwarded-For"]; len(xff) > 0 {
	outer:
		for i := len(xff) - 1; i >= 0; i-- {
			v := xff[i]
			for {
				comma := strings.LastIndexByte(v, ',')
				hop := v
				if comma >= 0 {
					hop = v[comma+1:]
				}
				addr, ok := trusted(hop)
				if !addr.IsValid() {
					break outer // malformed chain: keep the proxy as the client
				}
				remoteAddr = net.JoinHostPort(addr.String(), "0")
				if !ok {
					break outer
				}
				trustedHops++
				if comma < 0 {
					break
				}
				v = v[:comma]
			}
		}
	}
	isHTTPS := false
	if protos := r.Header["X-Forwarded-Proto"]; len(protos) > 0 {
		var rightmost, selected string
		found := false
		seen := 0
	protoLoop:
		for i := len(protos) - 1; i >= 0; i-- {
			v := protos[i]
			for {
				comma := strings.LastIndexByte(v, ',')
				hop := v
				if comma >= 0 {
					hop = v[comma+1:]
				}
				if seen == 0 {
					rightmost = hop
				}
				if seen == trustedHops {
					selected = hop
					found = true
					break protoLoop
				}
				seen++
				if comma < 0 {
					break
				}
				v = v[:comma]
			}
		}
		if !found {
			selected = rightmost
		}
		if strings.EqualFold(strings.TrimSpace(selected), "https") {
			isHTTPS = true
		}
	}
	if isHTTPS {
		r = security.MarkHTTPS(r)
		r.RemoteAddr = remoteAddr
		return r
	}
	if remoteAddr == r.RemoteAddr {
		return r
	}
	r2 := *r
	r2.RemoteAddr = remoteAddr
	return &r2
}

type appCleanup struct {
	name  string
	close Cleanup
}

// Start runs checks and initializes apps in dependency order, then lets
// ServeHTTP serve requests; before it succeeds ServeHTTP answers 503. Start
// never applies migrations and app Start hooks must not assume a migrated
// schema. Calls are serialized with Close and repeated successful calls are
// harmless. Failed checks may be
// corrected and retried. After a startup hook fails or the instance closes,
// construct a new Application with fresh app factories.
// Hooks must honor cancellation and must not call Start/Close recursively.
func (a *Application) Start(ctx context.Context) error {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.lifecycleState == "running" {
		return nil
	}
	if a.lifecycleState == "closed" {
		return fmt.Errorf("application is closed")
	}
	a.ready.Store(false)
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := a.Check(ctx); e != nil {
		return e
	}
	ctx = a.Context(ctx)
	a.ready.Store(false)
	for _, app := range a.installed {
		if e := ctx.Err(); e != nil {
			return a.failStart(e)
		}
		if app.Start == nil {
			continue
		}
		cleanup, e := app.Start(ctx)
		if cleanup != nil {
			a.cleanups = append(a.cleanups, appCleanup{app.Name, cleanup})
		}
		if e != nil {
			return a.failStart(fmt.Errorf("start app %s: %w", app.Name, e))
		}
	}
	if e := ctx.Err(); e != nil {
		return a.failStart(e)
	}
	a.lifecycleState = "running"
	a.ready.Store(true)
	return nil
}
func (a *Application) failStart(cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), a.Settings.ShutdownTimeout)
	defer cancel()
	a.lifecycleState = "closed"
	a.closeErr = a.cleanup(ctx)
	return errors.Join(cause, a.closeErr)
}
func (a *Application) cleanup(ctx context.Context) error {
	ctx = a.Context(ctx)
	var result error
	for i := len(a.cleanups) - 1; i >= 0; i-- {
		c := a.cleanups[i]
		if e := c.close(ctx); e != nil {
			result = errors.Join(result, fmt.Errorf("close app %s: %w", c.name, e))
		}
	}
	a.cleanups = nil
	return errors.Join(result, a.closeCache(ctx))
}

// Close must be called after requests/commands have drained. Serve does this
// automatically. All acquired resources receive cleanup, even if another fails.
func (a *Application) Close(ctx context.Context) error {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.lifecycleState == "closed" {
		return a.closeErr
	}
	a.ready.Store(false)
	a.lifecycleState = "closed"
	a.closeErr = a.cleanup(ctx)
	return a.closeErr
}

// Default limits of the memory backend Application.Cache uses when
// Settings.CacheURL is empty.
const (
	DefaultCacheEntries    = 10000
	DefaultCacheValueBytes = 1 << 20
)

// openCache builds the backend named by Settings.CacheURL. The Redis client
// connects lazily, so construction never contacts the server.
func openCache(rawURL string) (cache.Backend, error) {
	if rawURL == "" {
		return cache.NewMemoryBackend(DefaultCacheEntries, DefaultCacheValueBytes)
	}
	b, err := redis.Open(rawURL)
	if err != nil {
		return nil, fmt.Errorf("cache: %w", err)
	}
	return b, nil
}

// Cache returns the application's cache backend, selected by
// Settings.CacheURL: a process-local *cache.MemoryBackend when it is empty, or
// a shared *redis.Backend for redis:// and rediss:// URLs. Wrap it in
// cache.NewRegistry aliases. Both backends implement cache.Counter, so the
// clients also serve ratelimit. Close releases a Redis connection pool.
func (a *Application) Cache() cache.Backend { return a.cache }

// closeCache releases the backend's connections once, after app cleanups.
func (a *Application) closeCache(context.Context) error {
	closer, ok := a.cache.(interface{ Close() error })
	if !ok || a.cacheClosed {
		return nil
	}
	a.cacheClosed = true
	if err := closer.Close(); err != nil {
		return fmt.Errorf("close cache: %w", err)
	}
	return nil
}

// UsesJobs reports whether any installed app declares Jobs, so River's
// schema belongs to this project's migrations.
func (a *Application) UsesJobs() bool {
	for _, app := range a.installed {
		if app.Jobs != nil {
			return true
		}
	}
	return false
}

// WorkerConfig builds the River configuration that runs every installed app's
// workers, periodic jobs and queues. Each job's context comes from
// Application.Context unless o.Context is set, and queue sizes from
// CICADEL_JOBS_QUEUES apply unless o.Queues is set. ShutdownTimeout defaults
// to Settings.ShutdownTimeout.
func (a *Application) WorkerConfig(o jobs.Options) (*river.Config, error) {
	registrations := make([]jobs.Registration, 0, len(a.installed))
	for _, app := range a.installed {
		registrations = append(registrations, jobs.Registration{App: app.Name, Jobs: app.Jobs})
	}
	if o.Context == nil {
		o.Context = a.Context
	}
	if o.Queues == nil {
		o.Queues = a.jobQueues
	}
	if o.ShutdownTimeout == 0 {
		o.ShutdownTimeout = a.Settings.ShutdownTimeout
	}
	return jobs.Config(registrations, o)
}
