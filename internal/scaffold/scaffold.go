// Package scaffold creates ordinary Go projects without overwriting existing files.
package scaffold

import (
	"embed"
	"errors"
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"go/format"
	"go/token"
	"golang.org/x/mod/module"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

//go:embed starter/home.templ.txt
var starterHome string

//go:embed starter/errors.templ.txt
var starterErrors string

//go:embed starter/input.css
var starterInputCSS string

//go:embed starter/app.css
var starterCSS string

//go:embed starter/env.example.txt
var starterEnvExample string

//go:embed auth/*.txt
var authStarter embed.FS

// defaultModuleVersion pins the independently packaged core capabilities.
// Release updates keep these modules and their tested framework API together.
const defaultModuleVersion = "v0.1.2"

// defaultFrameworkVersion is the fallback when the CLI has no build information.
// It follows the release so the generated go.mod never names an older framework.
const defaultFrameworkVersion = defaultModuleVersion

func frameworkVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Path == "github.com/cicadalabsmv/cicadel" && info.Main.Version != "" && info.Main.Version != "(devel)" {
			// Drop build metadata such as "+dirty"; go.mod pins the module version.
			version, _, _ := strings.Cut(info.Main.Version, "+")
			return version
		}
		if info.Main.Path == "github.com/cicadalabsmv/cicadel" {
			var revision, stamp string
			modified := false
			for _, setting := range info.Settings {
				switch setting.Key {
				case "vcs.revision":
					revision = setting.Value
				case "vcs.time":
					stamp = setting.Value
				case "vcs.modified":
					modified = setting.Value == "true"
				}
			}
			if moment, err := time.Parse(time.RFC3339, stamp); err == nil && !modified && len(revision) >= 12 {
				return "v0.0.0-" + moment.UTC().Format("20060102150405") + "-" + revision[:12]
			}
		}
		for _, dep := range info.Deps {
			if dep.Path == "github.com/cicadalabsmv/cicadel" && dep.Version != "" && dep.Version != "(devel)" {
				return dep.Version
			}
		}
	}
	return defaultFrameworkVersion
}

func versionPinSummary() string {
	modVer := frameworkVersion()
	if modVer == defaultModuleVersion {
		return "current release " + defaultModuleVersion + " (`github.com/cicadalabsmv/cicadel@" + defaultModuleVersion + "`)"
	}
	return "current release " + defaultModuleVersion + " (module pin in `go.mod`: `" + modVer + "`)"
}

var modulePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

var databaseNameUnsafe = regexp.MustCompile(`[^a-z0-9_]+`)

// databaseName suggests a PostgreSQL database name for .env.example from the
// last element of the module path: example.com/my-app becomes my_app.
func databaseName(modulePath string) string {
	name := modulePath
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Trim(databaseNameUnsafe.ReplaceAllString(strings.ToLower(name), "_"), "_")
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		name = "app_" + name
	}
	return strings.TrimSuffix(name, "_")
}

func writeTree(dest string, files map[string]string) error {
	info, e := os.Lstat(dest)
	if e == nil {
		if !info.IsDir() {
			return fmt.Errorf("destination already exists and is not a directory: %s", dest)
		}
		entries, err := os.ReadDir(dest)
		if err != nil {
			return fmt.Errorf("destination cannot be inspected: %s: %w", dest, err)
		}
		if len(entries) > 0 {
			return fmt.Errorf("destination already exists and is not empty: %s", dest)
		}
		tmp, err := os.MkdirTemp(dest, ".cicadel-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		for name, body := range files {
			path := filepath.Join(tmp, name)
			if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err = os.WriteFile(path, []byte(body), 0644); err != nil {
				return err
			}
		}
		topEntries, err := os.ReadDir(tmp)
		if err != nil {
			return err
		}
		for _, entry := range topEntries {
			if err := os.Rename(filepath.Join(tmp, entry.Name()), filepath.Join(dest, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !os.IsNotExist(e) {
		return fmt.Errorf("destination cannot be inspected: %s: %w", dest, e)
	}
	parent := filepath.Dir(dest)
	if e := os.MkdirAll(parent, 0755); e != nil {
		return e
	}
	tmp, e := os.MkdirTemp(parent, ".cicadel-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	for name, body := range files {
		path := filepath.Join(tmp, name)
		if e = os.MkdirAll(filepath.Dir(path), 0755); e != nil {
			return e
		}
		if e = os.WriteFile(path, []byte(body), 0644); e != nil {
			return e
		}
	}
	return os.Rename(tmp, dest)
}

// ErrInvalidModulePath reports an invalid Go module path passed to Project.
var ErrInvalidModulePath = errors.New("invalid module path")

func Project(dest, module string) error { return project(dest, module) }

// ProjectWithAccounts is a compatibility alias for the standard project starter.
func ProjectWithAccounts(dest, module string) error { return Project(dest, module) }

var singleSegmentModulePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

func project(dest, modulePath string) error {
	moduleName := modulePath
	if !modulePattern.MatchString(moduleName) || strings.Contains(moduleName, "..") || strings.Contains(moduleName, "//") || strings.HasSuffix(moduleName, "/") {
		return fmt.Errorf("%w %q", ErrInvalidModulePath, modulePath)
	}
	if strings.Contains(moduleName, "/") {
		if err := module.CheckPath(moduleName); err != nil {
			return fmt.Errorf("%w %q", ErrInvalidModulePath, modulePath)
		}
	} else {
		if !singleSegmentModulePattern.MatchString(moduleName) || module.CheckImportPath(moduleName) != nil {
			return fmt.Errorf("%w %q", ErrInvalidModulePath, modulePath)
		}
	}
	module := moduleName
	files := map[string]string{
		"go.mod": "module " + module + "\n\ngo 1.26.12\n\ntool github.com/cicadalabsmv/cicadel/cmd/cicadel\n",
		// .env holds real local values and stays out of Git; .env.example is
		// the committed template listing every variable the project reads.
		".gitignore":   ".env\n.env.*\n!.env.example\n/bin/\n/test-results.json\n/test-events.jsonl\n/coverage.out\n.cicadel/e2e/\nvideos/\n",
		".env.example": strings.ReplaceAll(starterEnvExample, "DATABASE_NAME", databaseName(module)),
		"manage.go": `package main
import("context";"fmt";"os";"os/signal";"syscall";"github.com/cicadalabsmv/cicadel/pkg/management";"github.com/cicadalabsmv/cicadel/pkg/settings";"MODULE/project")
func main(){ctx,cancel:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM);defer cancel();if err:=run(ctx);err!=nil{fmt.Fprintln(os.Stderr,err);os.Exit(management.ExitCode(err))}}
// run loads a development .env first; variables already in the environment win.
func run(ctx context.Context)error{if err:=settings.LoadDotenv(".env");err!=nil{return err};manager,close,err:=project.Build(ctx,os.Args[1:]...);if err!=nil{return err};defer close();return manager.Run(ctx,os.Args[1:])}
`,
		"project/settings/settings.go": `package settings
import "github.com/cicadalabsmv/cicadel/pkg/settings"
// Defaults are the project's settings before environment overrides: secure
// cookies, HSTS on HTTPS responses and a same-origin content security policy.
func Defaults()settings.Settings{s:=settings.Defaults();s.HSTSSeconds=settings.HSTSYear;s.ContentSecurityPolicy=settings.DefaultContentSecurityPolicy;return s}
func Load()(settings.Settings,error){return settings.Load(Defaults())}
func LoadOffline()(settings.Settings,error){return settings.LoadOffline(Defaults())}
`,
		"project/migrations.go": `package project
import "github.com/cicadalabsmv/cicadel/pkg/management"
// Pin cross-app historical references and custom type mappings here when needed.
func MigrationOptions() map[string]management.ModelMigrationOptions { return nil }
`,
		"project/events.go": `package project
import "github.com/cicadalabsmv/cicadel/pkg/events"
// Subscriptions handles events declared by installed apps, for example
// accounts.UserCreated.Handle(fn) or accounts.LoggedIn.Handle(fn). Handlers
// run synchronously in the request or command that emits the event; an error
// is returned to the emitter. See the events guide in the framework docs.
func Subscriptions() []events.Subscription { return nil }
`,
		"project/deps.go": `package project

import (
	"log/slog"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"gorm.io/gorm"
)

// Deps bundles typed project services and configuration passed to installed apps.
// In offline commands (such as makemigrations or check --skip-db), DB and
// runtime services are nil; apps still return their Name, Models, Migrations,
// Static assets, and Commands.
type Deps struct {
	Settings settings.Settings
	DB       *gorm.DB
	Aliases  *database.Aliases
	Accounts *accounts.Service
	Browser  *accounts.Browser
	Sessions *security.Sessions
	Admin    *admin.Site
	API      *api.Registry
	Shell    kit.ShellConfig
	Logger   *slog.Logger
}

// DefaultShell returns the project's default ui/kit shell chrome configuration.
func DefaultShell(s settings.Settings) kit.ShellConfig {
	shell := kit.ShellConfig{
		Brand:     "Cicadel",
		BrandHref: "/",
		AccountNav: []kit.NavItem{
			{Label: "Account", Href: "/accounts"},
		},
	}
	if m, err := static.NewManifest(s.StaticURL, []static.Source{{App: "project", Files: StaticFiles()}}); err == nil {
		if css, err := m.URL("project", "app.css"); err == nil {
			shell.Stylesheet = css
		}
	}
	return shell
}

var appsWithDeps func(Deps) ([]cicadel.App, error)

func registerAppsWithDeps(fn func(Deps) ([]cicadel.App, error)) bool {
	appsWithDeps = fn
	return true
}

func installedAppsForDeps(deps Deps) ([]cicadel.App, error) {
	if appsWithDeps != nil {
		return appsWithDeps(deps)
	}
	return InstalledApps(deps.DB)
}
`,
		"project/apps.go": `package project
import("github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/formsets";"gorm.io/gorm")
var _ = registerAppsWithDeps(InstalledAppsWithDeps)
// InstalledApps registers local and third-party apps with only a database handle.
// Prefer InstalledAppsWithDeps when an app needs project.Deps.
func InstalledApps(db *gorm.DB)([]cicadel.App,error){return InstalledAppsWithDeps(Deps{DB:db})}
// InstalledAppsWithDeps registers local and third-party apps explicitly.
// Install modules with go get, import their packages here, and pass typed config.
func InstalledAppsWithDeps(deps Deps)([]cicadel.App,error){apps:=[]cicadel.App{formsets.App()}
// CICADEL_APPS
// API_RESOURCE_APPS
return apps,nil}
`,
		"project/urls.go": `package project
import("embed";"io/fs";"net/http";"github.com/cicadalabsmv/cicadel/pkg/api";"github.com/cicadalabsmv/cicadel/pkg/flash";"github.com/cicadalabsmv/cicadel/pkg/static";"github.com/cicadalabsmv/cicadel/pkg/urls";"github.com/cicadalabsmv/cicadel/pkg/ui";"github.com/cicadalabsmv/cicadel/pkg/response")
//go:embed static
var staticFiles embed.FS
// StaticFiles returns project/static, published with hashed URLs under /static/project/.
func StaticFiles()fs.FS{files,err:=fs.Sub(staticFiles,"static");if err!=nil{panic(err)};return files}
func RootURLs()([]urls.Route,error){return RootURLsWithDeps(Deps{})}
func RootURLsWithAPI(registry *api.Registry)([]urls.Route,error){return RootURLsWithDeps(Deps{API:registry})}
// homeHandler renders the starter home page.
//
// cicadel:workflow HOME-01 role=member cadence=daily
// As a member, I want to view the workspace home page so that I can confirm the application is ready and navigate to my account.
// cicadel:deny Anonymous visitors redirect to /accounts/login via LoginRequiredMiddleware.
func homeHandler(w http.ResponseWriter,r *http.Request){w.Header().Set("Cache-Control","no-store");stylesheet,err:=static.URL(r.Context(),"project","app.css");if err!=nil{response.Error(w,500);return};messages,err:=flash.From(r.Context()).Pop(r.Context());if err!=nil{response.Error(w,500);return};if err:=(ui.Renderer{}).HTML(r.Context(),w,200,ui.Fragment(home(stylesheet,messages)));err!=nil&&!ui.Committed(err){response.Error(w,500)}}
// RootURLsWithDeps declares top-level routes. Every route requires
// authentication by default via LoginRequiredMiddleware (project/application.go);
// wrap intentionally public routes (e.g. a landing page or health check) with
// urls.LoginNotRequired(...).
func RootURLsWithDeps(deps Deps)([]urls.Route,error){registry:=deps.API;if registry==nil{registry=APIRegistry()};apiHandler,err:=registry.OpenAPIHandler(APIOptions());if err!=nil{return nil,err};routes:=[]urls.Route{
// Protected by default; wrap with urls.LoginNotRequired(...) to expose OpenAPI publicly.
urls.InternalRoute(urls.Path("GET","/api/v1/openapi.json","api:openapi",apiHandler.ServeHTTP),"OpenAPI schema endpoint"),
urls.InternalRoute(urls.Path("GET","/api/v1/docs/","api:docs",apiHandler.ServeHTTP),"OpenAPI interactive documentation"),
// Protected by default; wrap with urls.LoginNotRequired(...) for a public landing page.
urls.Path("GET","/","home",homeHandler),
}
// Unknown paths, rejected path parameters and wrong methods under /api/v1/
// answer with the JSON error envelope instead of the HTML or plain-text pages.
return append(routes,api.ErrorRoutes(APIOptions().Prefix,"api")...),nil}
`,
		"project/api.go": `package project
import("os";"github.com/cicadalabsmv/cicadel/pkg/api";"gorm.io/gorm")
// APIRegistry is the single source for HTTP routes and the OpenAPI document.
// Register application resources and custom actions here.
func APIRegistry(db ...*gorm.DB) *api.Registry { registry:=api.NewRegistry();var handle *gorm.DB;if len(db)>0{handle=db[0]};_ = handle
// API_RESOURCE_REGISTRATIONS
return registry }
func APIOptions() api.OpenAPIOptions {
 options:=api.OpenAPIOptions{Title:"Application API",Version:"v1",Prefix:"/api/v1/",EnableUI:true}
 if server:=os.Getenv("CICADEL_PUBLIC_URL");server!=""{options.Servers=[]string{server}}
 return options
}
`,
		"project/home.templ":   starterHome,
		"project/errors.templ": starterErrors,
		"project/errors.go": `package project

import (
	"log/slog"
	"net/http"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/middleware/errorpages"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/static"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

// GlobalMiddleware wraps every route, outermost first: request IDs and
// request logs, then HTML error pages and panic recovery. Handlers report
// errors with http.Error or response.Error; browsers get ErrorPage.
func GlobalMiddleware(s settings.Settings, logs *slog.Logger) []cicadel.Middleware {
	return []cicadel.Middleware{
		observability.Middleware(logs, nil),
		errorpages.Middleware(errorpages.Options{Debug: s.Debug, Page: ErrorPage, Logger: logs}),
	}
}

// ErrorPage renders 4xx and 5xx pages with the project stylesheet. Edit
// project/errors.templ to change them; e carries standard copy for the status,
// never the handler's error message.
func ErrorPage(r *http.Request, e errorpages.Error) ui.Content {
	stylesheet, err := static.URL(r.Context(), "project", "app.css")
	if err != nil {
		stylesheet = ""
	}
	return ui.Fragment(errorPage(stylesheet, e))
}
`,
		"project/styles/input.css": starterInputCSS,
		"project/static/app.css":   starterCSS,
		"ui.css.json": `{
  "version": "v4.3.3",
  "input": "project/styles/input.css",
  "output": "project/static/app.css",
  "packages": [
    "github.com/cicadalabsmv/cicadel/pkg/ui/kit"
  ]
}
`,
		"project/application_test.go": `package project
import("log/slog";"net/http";"testing";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/apptest";"github.com/cicadalabsmv/cicadel/pkg/settings";projectsettings "MODULE/project/settings")
// TestHome tests the root routes. Add integration tests with fresh InstalledApps
// and apptest.NewDatabase fixtures when database-backed apps are registered.
func TestHome(t *testing.T){t.Parallel();routes,err:=RootURLs();if err!=nil{t.Fatal(err)};s:=apptest.Settings();d:=projectsettings.Defaults();s.ContentSecurityPolicy,s.HSTSSeconds=d.ContentSecurityPolicy,d.HSTSSeconds;app:=apptest.New(t,s,[]cicadel.App{{Name:"project",Routes:routes,Static:StaticFiles()}},GlobalMiddleware(s, slog.New(slog.DiscardHandler))...);stylesheet,err:=app.Static().URL("project","app.css");if err!=nil{t.Fatal(err)};client:=apptest.NewClient(app);client.Get(t,"/").Status(t,200).Header(t,"Content-Security-Policy",settings.DefaultContentSecurityPolicy).Contains(t,"Application started.").Contains(t,` + "`" + `href="` + "`" + `+stylesheet+` + "`" + `"` + "`" + `);client.Get(t,stylesheet).Status(t,200).Contains(t,"tailwindcss").Contains(t,".account-shell");client.Request(t,"GET","/missing",nil,http.Header{"Accept":{"text/html"}}).Status(t,404).Contains(t,"Page not found").Contains(t,` + "`" + `href="` + "`" + `+stylesheet+` + "`" + `"` + "`" + `)}
`,
		"project/e2e_test.go": `package project_test

import (
	"testing"

	"MODULE/project"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e"
)

// seedE2EUsers provisions synthetic personas from e2e.DefaultTenants() into the
// isolated test database so multi-role browser workflows run against fresh,
// zero-PII accounts.
func seedE2EUsers(t testing.TB, suite *e2e.Suite, personas map[string]e2e.Persona) {
	t.Helper()
	service := accountstest.NewService(t, suite.Project().DB)
	for _, persona := range personas {
		if _, err := service.Create(t.Context(), persona.Email, persona.Password); err != nil {
			t.Fatalf("seed E2E persona %q (%s): %v", persona.Role, persona.Email, err)
		}
	}
}

func TestHomeE2E(t *testing.T) {
	chromePath, err := e2e.FindChrome("")
	if err != nil {
		t.Skipf("skipping browser E2E test (Chrome not found: %v); run ` + "`go tool cicadel e2e install`" + ` to enable headless browser E2E", err)
	}

	primary, _ := e2e.DefaultTenants()
	suite := e2e.NewSuite(t, e2e.Options{
		BuildFunc:  project.Build,
		Personas:   primary.Personas,
		ChromePath: chromePath,
	})
	seedE2EUsers(t, suite, primary.Personas)

	// Verify anonymous requests to the protected home page redirect to login.
	e2e.AssertAnonymousRedirects(t, suite.BaseURL(), "/", "/accounts/login")

	suite.Workflow(e2e.WorkflowMeta{
		ID:     "HOME-01",
		Role:   "member",
		Title:  "Workspace Home",
		Story:  "As a member, I want to view the workspace home page so that I can confirm the application is ready and navigate to my account.",
		Module: "project",
	})

	suite.WithRoleContext("member", func(page *e2e.Page) {
		page.Goto("/")
		e2e.AssertPrivateNoStore(t, page)
		page.Step("Verify starter home page loads after login")
		if err := page.ByText("Application started.").ExpectVisible(); err != nil {
			t.Fatalf("expected starter home text to be visible: %v", err)
		}
	})
}
`,
		"TESTING.md":    testingGuide,
		"apps/.gitkeep": "",
	}
	files["project/logging.go"] = starterLogging
	{
		for _, name := range []string{"application.go", "accounts.go", "admin.go"} {
			data, err := authStarter.ReadFile("auth/" + name + ".txt")
			if err != nil {
				return err
			}
			files["project/"+name] = string(data)
		}
		data, err := authStarter.ReadFile("auth/README.md.txt")
		if err != nil {
			return err
		}
		files["README.md"] = string(data)
		for _, doc := range []string{"AGENTS.md", "CLAUDE.md", "DESIGN.md"} {
			docData, err := authStarter.ReadFile("auth/" + doc + ".txt")
			if err != nil {
				return err
			}
			files[doc] = strings.ReplaceAll(string(docData), "CICADEL_VERSION_PIN", versionPinSummary())
		}
		agentDocsReadme, err := authStarter.ReadFile("auth/agentdocs-README.md.txt")
		if err != nil {
			return err
		}
		files["agentdocs/README.md"] = string(agentDocsReadme)
		files["go.mod"] += "\nrequire (\n github.com/cicadalabsmv/cicadel " + frameworkVersion() + "\n"
		for _, name := range []string{"accounts", "formsets", "migrations", "querygen"} {
			files["go.mod"] += " github.com/cicadalabsmv/cicadel/contrib/" + name + " " + defaultModuleVersion + "\n"
		}
		files["go.mod"] += ")\n"
		files["project/home.templ"] = strings.ReplaceAll(starterHome, "HOME_LINKS", `<a href="/accounts/login">Sign in<span aria-hidden="true">↗</span></a><a href="/accounts">Account<span aria-hidden="true">↗</span></a>`)
	}
	for k, v := range files {
		files[k] = strings.ReplaceAll(v, "MODULE", module)
	}
	for name, source := range files {
		if strings.HasSuffix(name, ".templ") {
			generated, err := uic.Compile(name, []byte(source))
			if err != nil {
				return err
			}
			files[strings.TrimSuffix(name, ".templ")+"_templ.go"] = string(generated)
		}
	}
	if err := formatGo(files); err != nil {
		return err
	}
	if err := writeTree(dest, files); err != nil {
		return err
	}
	if _, err := workflows.Generate(workflows.GenerateOptions{Dir: dest}); err != nil {
		return err
	}
	return nil
}

// formatGo gofmt-formats every Go source in files, so generated projects
// pass a gofmt -l gate. Component output (_templ.go) is formatted by uic.
func formatGo(files map[string]string) error {
	for name, source := range files {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_templ.go") {
			continue
		}
		formatted, err := format.Source([]byte(source))
		if err != nil {
			return fmt.Errorf("format %s: %w", name, err)
		}
		files[name] = string(formatted)
	}
	return nil
}
func App(dest, name string) error {
	if !token.IsIdentifier(name) || token.Lookup(name).IsKeyword() || !appIdentifier(name) {
		return fmt.Errorf("app name must be a lowercase Go identifier")
	}
	files := map[string]string{
		"app.go": `package APP
import("embed";"io/fs";"github.com/cicadalabsmv/cicadel")
//go:embed all:migrations
var migrations embed.FS
// Files in static/ are published at /static/APP/ with content-hashed URLs.
// Resolve them in handlers with static.URL(r.Context(), "APP", name).
//go:embed all:static
var public embed.FS
func New()cicadel.App{source,err:=fs.Sub(migrations,"migrations");if err!=nil{panic(err)};files,err:=fs.Sub(public,"static");if err!=nil{panic(err)};return cicadel.App{Name:"APP",Routes:URLs(),Migrations:source,MigrationDirectory:MIGRATION_DIRECTORY,Models:Models(),Static:files}}
`,
		"app_test.go": `package APP
import("testing";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/apptest")
func TestIndex(t *testing.T){t.Parallel();app:=apptest.New(t,apptest.Settings(),[]cicadel.App{New()});apptest.NewClient(app).Get(t,"/APP/").Status(t,200).JSON(t,` + "`" + `{"app":"APP"}` + "`" + `)}
`,
		"models.go": "package APP\n\nimport \"github.com/cicadalabsmv/cicadel\"\n\n// Register owned GORM models with cicadel.ModelOf[YourModel](\"name\", \"table\").\n// Then run go run manage.go makemigrations APP --name initial.\nfunc Models() []cicadel.Model { return nil }\n",
		"views.go": `package APP
import("net/http";"github.com/cicadalabsmv/cicadel/pkg/response")
func Index(w http.ResponseWriter,r *http.Request){if err:=response.JSON(w,200,map[string]string{"app":"APP"});err!=nil{response.Error(w,500)}}
`,
		"urls.go": `package APP
import "github.com/cicadalabsmv/cicadel/pkg/urls"
func URLs()[]urls.Route{return urls.Include("/APP","APP",urls.Path("GET","/","index",Index))}
`,
		"migrations/README.md": "Register this app in project/apps.go and its models in Models(). Run go run manage.go makemigrations APP --name initial, review and commit SQL, then go run manage.go migrate. Keep all: in the embed pattern so recorded metadata is included.\n",
		"static/.gitkeep":      "",
	}
	migrationDirectory := filepath.Join("apps", name, "migrations")
	absolute, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	var projectRoot string
	for parent := filepath.Dir(absolute); ; parent = filepath.Dir(parent) {
		if info, err := os.Stat(filepath.Join(parent, "go.mod")); err == nil && !info.IsDir() {
			projectRoot = parent
			relative, err := filepath.Rel(parent, filepath.Join(absolute, "migrations"))
			if err != nil {
				return err
			}
			migrationDirectory = relative
			break
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	out := map[string]string{}
	for k, v := range files {
		out[strings.ReplaceAll(k, "APP", name)] = strings.ReplaceAll(strings.ReplaceAll(v, "APP", name), "MIGRATION_DIRECTORY", strconv.Quote(filepath.ToSlash(migrationDirectory)))
	}
	if err := formatGo(out); err != nil {
		return err
	}
	if err := writeTree(dest, out); err != nil {
		return err
	}
	if projectRoot != "" {
		if info, statErr := os.Stat(workflows.DefaultOutDir(projectRoot)); statErr == nil && info.IsDir() {
			if _, err := workflows.Generate(workflows.GenerateOptions{Dir: projectRoot}); err != nil {
				return err
			}
		}
	}
	return nil
}
