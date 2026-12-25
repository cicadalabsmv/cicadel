package admin

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"golang.org/x/mod/semver"
	"gorm.io/gorm"
)

//go:embed all:migrations
var migrations embed.FS

const (
	modulePath   = "github.com/cicadalabsmv/cicadel"
	siteHTMXPath = "/admin/_htmx-" + htmx.Version + ".min.js"
)

// Member is the staff user making an admin request.
type Member struct {
	ID   int64
	Name string
	// ImpersonatorID and Impersonator identify the superuser acting as this
	// member during an impersonation session; zero and empty otherwise.
	ImpersonatorID int64
	Impersonator   string
}

// Staff decides who may use a Site and what they may do there. The accounts
// module provides the standard implementation, accounts.AdminStaff.
type Staff interface {
	// Member returns the request's staff member. ok is false when the
	// request has no signed-in, active staff user; the site then answers 403.
	Member(r *http.Request) (m Member, ok bool)
	// HasPermission reports whether m holds permission, a string built by
	// Permission. An error denies the request.
	HasPermission(ctx context.Context, m Member, permission string) (bool, error)
}

// Permission is the permission a staff member needs for action on the model
// registered as slug: "<slug>.<action>", for example "products.update" or
// "products.publish" for a custom bulk action. List and View are both
// "<slug>.view", which "<slug>.update" also grants.
func Permission(slug string, action Action) string {
	if action == List {
		action = View
	}
	return slug + "." + string(action)
}

// SiteConfig configures a Site.
type SiteConfig struct {
	// DB is the default database of registered models and holds admin_log.
	DB *gorm.DB
	// Staff decides access. Required.
	Staff Staff
	// CSRFToken is the default Config.CSRFToken. Required.
	CSRFToken func(context.Context) string
	// Title names the site. Default "Administration".
	Title string
	// Middleware wraps every site route, in order: typically the session
	// middleware that resolves the signed-in user, then a login redirect.
	Middleware []cicadel.Middleware
}

// Site is the administration site: registered models under /admin/<slug>/,
// an index at /admin/, the change log at /admin/log/ and a history page for
// every object. Install it with App.
type Site struct {
	config SiteConfig
	log    *Log

	mu            sync.Mutex
	models        []*registration
	autocompletes []autocompleteTarget
	sealed        bool
	sealedAC      atomic.Pointer[map[string]autocompleteBackend]
}

type autocompleteTarget struct {
	ownerSlug  string
	field      string
	targetSlug string
}

type registration struct {
	slug, title  string
	routes       []urls.Route
	canList      func(*http.Request) bool
	autocomplete autocompleteBackend
}

// Autocomplete returns an Autocomplete backed by the model registered as slug
// on s. The target model may be registered before or after the referencing
// model (including self-references), and must configure Search. Its Scope,
// Authorize (List and View), Label and Search apply to /admin/<slug>/autocomplete
// and to transactional save validation.
func (s *Site) Autocomplete(slug string) *Autocomplete {
	return &Autocomplete{site: s, targetSlug: slug}
}

func (s *Site) lookupAutocomplete(slug string) autocompleteBackend {
	if m := s.sealedAC.Load(); m != nil {
		return (*m)[slug]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.models {
		if m.slug == slug {
			return m.autocomplete
		}
	}
	return nil
}

// ReservedSlugs cannot be registered: their paths belong to the site.
var ReservedSlugs = []string{"log"}

// NewSite validates config.
func NewSite(config SiteConfig) (*Site, error) {
	if config.DB == nil || config.Staff == nil || config.CSRFToken == nil {
		return nil, errors.New("admin site requires a database, Staff and CSRFToken")
	}
	if config.Title == "" {
		config.Title = "Administration"
	}
	config.Middleware = slices.Clone(config.Middleware)
	for _, m := range config.Middleware {
		if m == nil {
			return nil, errors.New("admin site middleware must not be nil")
		}
	}
	s := &Site{config: config}
	s.log = &Log{Actor: func(r *http.Request) (Member, bool) { return s.member(r) }}
	return s, nil
}

// Log returns the site's change log, for reading entries in application code.
func (s *Site) Log() *Log { return s.log }

// requestState caches the staff member and permission answers for one
// request, so a list page asks the Staff policy once per permission rather
// than once per row.
type requestState struct {
	mu          sync.Mutex
	resolved    bool
	member      Member
	ok          bool
	permissions map[string]bool
}

type stateKey struct{}

func (s *Site) state(r *http.Request) *requestState {
	if st, ok := r.Context().Value(stateKey{}).(*requestState); ok {
		return st
	}
	return nil
}

func (s *Site) member(r *http.Request) (Member, bool) {
	st := s.state(r)
	if st == nil {
		return s.config.Staff.Member(r)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.resolved {
		st.member, st.ok = s.config.Staff.Member(r)
		st.resolved = true
	}
	return st.member, st.ok
}

func (s *Site) allowed(r *http.Request, m Member, permission string) bool {
	st := s.state(r)
	if st != nil {
		st.mu.Lock()
		allowed, seen := st.permissions[permission]
		st.mu.Unlock()
		if seen {
			return allowed
		}
	}
	allowed, err := s.config.Staff.HasPermission(r.Context(), m, permission)
	if err != nil {
		slog.ErrorContext(r.Context(), "admin permission check failed", "permission", permission, "error", err)
		return false
	}
	if st != nil {
		st.mu.Lock()
		st.permissions[permission] = allowed
		st.mu.Unlock()
	}
	return allowed
}

// permitted reports whether the request's staff member may do action on slug.
func (s *Site) permitted(r *http.Request, slug, model string, action Action) bool {
	m, ok := s.member(r)
	if !ok {
		return false
	}
	if s.allowed(r, m, Permission(slug, action)) {
		return true
	}
	if (action == List || action == View) && s.allowed(r, m, Permission(slug, Update)) {
		return true
	}
	if model != "" {
		canonical := string(action)
		switch action {
		case List:
			canonical = "view"
		case Create:
			canonical = "add"
		case Update:
			canonical = "change"
		}
		if s.allowed(r, m, model+"."+canonical) {
			return true
		}
		if (action == List || action == View) && s.allowed(r, m, model+".change") {
			return true
		}
	}
	return false
}

// Register adds a model to the site. The site fills DB and CSRFToken when
// they are nil and always sets History and the index link. Every request must
// pass the Staff policy's Permission check; a Config.Authorize narrows that
// further (for example per object) but cannot widen it. Every change is
// recorded in the site log, then passed to Config.Record when set, in the
// same transaction. Register fails after App or Routes has been called.
func Register[T any](s *Site, c Config[T]) error {
	if s == nil {
		return errors.New("admin: nil site")
	}
	if slices.Contains(ReservedSlugs, c.Slug) {
		return fmt.Errorf("admin slug %q is reserved", c.Slug)
	}
	if c.PermissionModel != "" && !slugPattern.MatchString(c.PermissionModel) {
		return fmt.Errorf("admin permission model %q is invalid", c.PermissionModel)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return fmt.Errorf("admin: register %q before installing the site", c.Slug)
	}
	for _, m := range s.models {
		if m.slug == c.Slug {
			return fmt.Errorf("admin model %q is already registered", c.Slug)
		}
	}
	if c.DB == nil {
		c.DB = s.config.DB
	}
	if c.CSRFToken == nil {
		c.CSRFToken = s.config.CSRFToken
	}
	slug, modelPermission, authorize, record := c.Slug, c.PermissionModel, c.Authorize, c.Record
	c.Authorize = func(r *http.Request, action Action, obj *T) bool {
		if !s.permitted(r, slug, modelPermission, action) {
			return false
		}
		if authorize == nil {
			return modelPermission == "" || obj == nil
		}
		return authorize(r, action, obj)
	}
	c.Record = func(r *http.Request, tx *gorm.DB, change Change) error {
		if err := s.log.Record(r, tx, change); err != nil {
			return err
		}
		if record != nil {
			return record(r, tx, change)
		}
		return nil
	}
	c.recordBatch = func(r *http.Request, tx *gorm.DB, changes []Change) error {
		if err := s.log.recordBatch(r, tx, changes); err != nil {
			return err
		}
		if record != nil {
			for _, change := range changes {
				if err := record(r, tx, change); err != nil {
					return err
				}
			}
		}
		return nil
	}
	c.History = s.log
	c.index = "/admin/"
	c.site = s
	c.scriptURL = siteHTMXPath
	routes, modelAC, err := buildRoutes(c)
	if err != nil {
		return err
	}
	for _, f := range c.Fields {
		if f.Autocomplete != nil && f.Autocomplete.site == s {
			s.autocompletes = append(s.autocompletes, autocompleteTarget{
				ownerSlug:  slug,
				field:      f.Name,
				targetSlug: f.Autocomplete.targetSlug,
			})
		}
	}
	title := c.Title
	if title == "" {
		title = c.Slug
	}
	s.models = append(s.models, &registration{slug: slug, title: title, routes: routes, canList: func(r *http.Request) bool { return c.Authorize(r, List, nil) }, autocomplete: modelAC})
	return nil
}

// Models returns the registered slugs in registration order.
func (s *Site) Models() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.models))
	for i, m := range s.models {
		out[i] = m.slug
	}
	return out
}

type modelView struct{ Title, URL string }

type indexPage struct {
	Title, LogURL string
	Models        []modelView
	Recent        []entryView
}

// RecentActions is the number of the member's own entries on the index.
const RecentActions = 10

// Routes seals the site and returns its routes: the index, the log and every
// registered model's pages, each wrapped with the per-request policy cache.
// App installs them; use Routes directly only to mount the site yourself.
func (s *Site) Routes() []urls.Route {
	s.mu.Lock()
	s.sealed = true
	models := slices.Clone(s.models)
	acMap := make(map[string]autocompleteBackend, len(models))
	for _, m := range models {
		acMap[m.slug] = m.autocomplete
	}
	s.sealedAC.Store(&acMap)
	s.mu.Unlock()
	titles := map[string]string{}
	for _, m := range models {
		titles[m.slug] = m.title
	}
	listable := func(r *http.Request) []*registration {
		var out []*registration
		for _, m := range models {
			if m.canList(r) {
				out = append(out, m)
			}
		}
		return out
	}
	objectURL := func(e Entry) string {
		if e.Action == Delete {
			return ""
		}
		return "/admin/" + e.Slug + "/" + strconv.FormatInt(e.Key, 10)
	}
	index := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		m, ok := s.member(r)
		if !ok {
			response.Error(w, 403)
			return
		}
		p := indexPage{Title: s.config.Title, LogURL: "/admin/log/"}
		slugs := []string{}
		for _, reg := range listable(r) {
			p.Models = append(p.Models, modelView{Title: reg.title, URL: "/admin/" + reg.slug + "/"})
			slugs = append(slugs, reg.slug)
		}
		entries, err := s.log.Entries(r.Context(), s.config.DB, LogQuery{Slugs: slugs, ActorID: m.ID, Limit: RecentActions})
		if err != nil {
			response.Error(w, 500)
			return
		}
		p.Recent = views(entries, titles, objectURL)
		if err := (ui.Renderer{}).HTML(r.Context(), w, 200, ui.Fragment(adminIndex(p))); err != nil && !ui.Committed(err) {
			response.Error(w, 500)
		}
	}
	logHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := s.member(r); !ok {
			response.Error(w, 403)
			return
		}
		older, ok := before(r)
		if !ok {
			response.Error(w, 400)
			return
		}
		// Staff see the entries of the models they may list.
		slugs := []string{}
		for _, reg := range listable(r) {
			slugs = append(slugs, reg.slug)
		}
		entries, err := s.log.Entries(r.Context(), s.config.DB, LogQuery{Slugs: slugs, Before: older})
		if err != nil {
			response.Error(w, 500)
			return
		}
		renderLog(w, r, logPage{Title: "Change log", Index: "/admin/", Back: "/admin/", Older: olderURL(entries, LogPerPage), Entries: views(entries, titles, objectURL), Models: true})
	}
	htmxFiles := htmx.Handler()
	htmxHandler := func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.member(r); !ok {
			w.Header().Set("Cache-Control", "no-store")
			response.Error(w, 403)
			return
		}
		r2 := *r
		u := *r.URL
		u.Path = htmx.ScriptPath
		r2.URL = &u
		htmxFiles.ServeHTTP(w, &r2)
	}
	routes := []urls.Route{
		urls.Path("GET", "/admin/", "admin:index", index),
		urls.Path("GET", "/admin/log/", "admin:log", logHandler),
		urls.Path("GET", siteHTMXPath, "admin:htmx", htmxHandler),
	}
	for _, m := range models {
		routes = append(routes, m.routes...)
	}
	for i := range routes {
		next := routes[i].Handler
		routes[i].Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), stateKey{}, &requestState{permissions: map[string]bool{}})))
		})
	}
	return routes
}

// Descriptor is the admin app without a site: its name, manifest and the
// migration that creates admin_log. Offline tooling and migration builds use
// it; running applications install Site.App. It declares no Models or
// MigrationDirectory: the history is generated in this module, never in a host,
// and the log is read through Log, not generated queries.
func Descriptor() cicadel.App {
	m, _ := fs.Sub(migrations, "migrations")
	return cicadel.App{Name: "admin", Manifest: &cicadel.Manifest{Module: modulePath, Version: moduleVersion(), API: cicadel.AppAPIVersion, Providers: []string{"postgres", "sqlite"}}, Migrations: m}
}

// App seals the site and returns the installable admin app: the admin_log
// migration, the site routes behind SiteConfig.Middleware, and system checks.
func (s *Site) App() cicadel.App {
	app := Descriptor()
	app.Routes = s.Routes()
	app.Middleware = slices.Clone(s.config.Middleware)
	app.SystemChecks = map[string]cicadel.SystemCheck{"site": {Run: func(ctx context.Context) []cicadel.CheckMessage { return s.check() }}}
	return app
}

// check reports site configurations that cannot work as intended.
func (s *Site) check() []cicadel.CheckMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []cicadel.CheckMessage
	if len(s.models) == 0 {
		out = append(out, cicadel.CheckMessage{ID: "no_models", Severity: cicadel.Info, Message: "The admin site has no registered models.", Hint: "Register models with admin.Register before installing the site, or remove the admin app."})
	}
	if len(s.config.Middleware) == 0 {
		out = append(out, cicadel.CheckMessage{ID: "no_middleware", Severity: cicadel.Info, Message: "The admin site has no middleware of its own, so Staff.Member sees a signed-in user only if global middleware resolves one.", Hint: "Pass the session middleware that resolves users (and a login redirect) in SiteConfig.Middleware."})
	}
	bySlug := make(map[string]*registration, len(s.models))
	for _, m := range s.models {
		bySlug[m.slug] = m
	}
	var acProblems []string
	for _, ac := range s.autocompletes {
		target := bySlug[ac.targetSlug]
		if target == nil {
			acProblems = append(acProblems, fmt.Sprintf("Admin model %q field %s autocomplete references unregistered slug %q.", ac.ownerSlug, ac.field, ac.targetSlug))
			continue
		}
		if target.autocomplete == nil {
			acProblems = append(acProblems, fmt.Sprintf("Admin model %q field %s autocomplete target %q has no Search fields.", ac.ownerSlug, ac.field, ac.targetSlug))
		}
	}
	if len(acProblems) > 0 {
		out = append(out, cicadel.CheckMessage{
			ID:       "autocomplete",
			Severity: cicadel.Error,
			Message:  strings.Join(acProblems, " "),
			Hint:     "Register each autocomplete target model on the admin site with Search configured.",
		})
	}
	return out
}

// moduleVersion reports the version of the core module the build selected.
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "v0.0.0"
	}
	if info.Main.Path == modulePath && semver.IsValid(info.Main.Version) {
		return info.Main.Version
	}
	for _, dep := range info.Deps {
		if dep.Path == modulePath && semver.IsValid(dep.Version) {
			return dep.Version
		}
	}
	return "v0.0.0"
}
