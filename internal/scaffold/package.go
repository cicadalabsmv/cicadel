package scaffold

import (
	"fmt"
	"go/format"
	"go/token"
	"golang.org/x/mod/module"
	"strings"
)

// Package creates a separately distributable app module. It deliberately uses no
// UI engine: component contributions are explicit typed exports.
func Package(dest, modulePath, name string) error {
	if e := module.CheckPath(modulePath); e != nil {
		return fmt.Errorf("invalid package module: %w", e)
	}
	if !token.IsIdentifier(name) || token.Lookup(name).IsKeyword() || !appIdentifier(name) {
		return fmt.Errorf("package name must be a lowercase Go identifier of at most 40 characters")
	}
	files := map[string]string{
		"go.mod": "module " + modulePath + "\n\ngo 1.26.12\n",
		"app.go": `// Package APP is an installable Cicadel application.
package APP
import("context";"embed";"errors";"fmt";"io";"io/fs";"net/http";"strings";"sync/atomic";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/events";"github.com/cicadalabsmv/cicadel/pkg/response";"github.com/cicadalabsmv/cicadel/pkg/settings";"github.com/cicadalabsmv/cicadel/pkg/urls")
//go:embed all:assets
var bundled embed.FS
// Options is configured by the host project in Go; no global settings are
// mutated. Fields tagged setting:"NAME" may be overridden per deployment with
// CICADEL_ENVNAME_<NAME>; mark credentials setting:"NAME,secret" so they are
// never printed. Untagged fields such as Output are set only in Go.
type Options struct{Greeting string ` + "`setting:\"GREETING\"`" + `;Output io.Writer}
// Validate runs after environment overrides. Name the field, never the value.
func (o Options)Validate()error{if strings.TrimSpace(o.Greeting)==""{return errors.New("Greeting must not be blank")};return nil}
// Greeted is emitted after each greeting. Hosts and other apps subscribe with
// APP.Greeted.Handle(fn) in their App.Subscriptions; a handler error fails the
// request or command that emitted it.
var Greeted=events.New[Greeting]("APP","greeted")
// Greeting is the Greeted payload. Source is "http" or "command".
type Greeting struct{Source,Text string}
func New(options Options)cicadel.App{
 if options.Greeting==""{options.Greeting="Hello from APP"};if options.Output==nil{options.Output=io.Discard};resources,err:=fs.Sub(bundled,"assets");if err!=nil{panic(err)};public,err:=fs.Sub(bundled,"assets/static");if err!=nil{panic(err)}
 // The application resolves config before Start; read it with config.Value().
 config:=settings.NewPackage(options)
 var ready atomic.Bool
 return cicadel.App{
 Name:"APP",Manifest:&cicadel.Manifest{Module:"MODULE",Version:"v0.1.0",API:cicadel.AppAPIVersion},Resources:resources,Static:public,Settings:config,Events:[]events.Declaration{Greeted},
 Start:func(context.Context)(cicadel.Cleanup,error){ready.Store(true);return func(context.Context)error{ready.Store(false);return nil},nil},
 Commands:map[string]cicadel.Command{"hello":func(ctx context.Context,args []string)error{if !ready.Load(){return fmt.Errorf("app is not started")};if len(args)!=0{return fmt.Errorf("hello takes no arguments")};current:=config.Value();if _,err:=fmt.Fprintln(current.Output,current.Greeting);err!=nil{return err};return Greeted.Emit(ctx,Greeting{"command",current.Greeting})}},
 Routes:[]urls.Route{urls.Path("GET","/APP/","APP:index",func(w http.ResponseWriter,r *http.Request){if !ready.Load(){response.Error(w,503);return};greeting:=config.Value().Greeting;if err:=Greeted.Emit(r.Context(),Greeting{"http",greeting});err!=nil{response.Error(w,500);return};if err:=response.JSON(w,200,map[string]string{"greeting":greeting});err!=nil{response.Error(w,500)}})},
 }
}
`,
		"app_test.go": `package APP
import("context";"strings";"sync";"testing";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/apptest";"github.com/cicadalabsmv/cicadel/pkg/events";"github.com/cicadalabsmv/cicadel/pkg/settings")
func TestPackageLifecycle(t *testing.T){apptest.Check(t,func()[]cicadel.App{return []cicadel.App{New(Options{})}})}
func TestIndex(t *testing.T){t.Parallel();s:=apptest.Settings();app:=apptest.New(t,s,[]cicadel.App{New(Options{Greeting:"Hello test"})});apptest.NewClient(app).Get(t,"/APP/").Status(t,200).JSON(t,` + "`" + `{"greeting":"Hello test"}` + "`" + `)}
func TestGreetedEvent(t *testing.T){t.Parallel();var mu sync.Mutex;var got []string;listener:=cicadel.App{Name:"listener",Subscriptions:[]events.Subscription{Greeted.Handle(func(_ context.Context,g Greeting)error{mu.Lock();defer mu.Unlock();got=append(got,g.Source+":"+g.Text);return nil})}};app:=apptest.New(t,apptest.Settings(),[]cicadel.App{New(Options{Greeting:"Hi"}),listener});apptest.NewClient(app).Get(t,"/APP/").Status(t,200);mu.Lock();defer mu.Unlock();if strings.Join(got,",")!="http:Hi"{t.Fatalf("delivered %v",got)}}
func env(values map[string]string)func(string)(string,bool){return func(k string)(string,bool){v,ok:=values[k];return v,ok}}
func TestSettingsFromEnvironment(t *testing.T){t.Parallel();s,err:=settings.LoadWith(apptest.Settings(),env(map[string]string{"CICADEL_ENVNAME_GREETING":"Hello env"}));if err!=nil{t.Fatal(err)};app:=apptest.New(t,s,[]cicadel.App{New(Options{Greeting:"Hello test"})});apptest.NewClient(app).Get(t,"/APP/").Status(t,200).JSON(t,` + "`" + `{"greeting":"Hello env"}` + "`" + `)}
func TestInvalidSettingsFailCheck(t *testing.T){t.Parallel();s,err:=settings.LoadWith(apptest.Settings(),env(map[string]string{"CICADEL_ENVNAME_GREETING":"   "}));if err!=nil{t.Fatal(err)};app,err:=cicadel.New(s,[]cicadel.App{New(Options{})});if err!=nil{t.Fatal(err)};if err=app.Check(t.Context());err==nil||!strings.Contains(err.Error(),"Greeting must not be blank"){t.Fatal(err)}}
`,
		"TESTING.md":               testingGuide,
		"assets/static/readme.txt": "Files under assets/static are published at /static/APP/ with content-hashed URLs. Other files under assets are private.\n",
		"README.md": `# APP

Install with ` + "`go get MODULE@VERSION`" + ` after publishing the module to your repository.
Import it in the host's project/apps.go and append APP.New(APP.Options{Greeting:"Hello",Output:os.Stdout}) to InstalledApps.

Run manage.go check and manage.go apps. The command is APP:hello; the HTTP route is /APP/.
Both emit the typed APP.Greeted event, declared in App.Events. Other apps subscribe with APP.Greeted.Handle(fn) in their App.Subscriptions; manage.go apps lists emitted and handled events.
Options are typed package settings: the project passes defaults in Go, and a deployment may override tagged fields with CICADEL_ENVNAME_GREETING. manage.go apps lists the keys and current values (secrets redacted); manage.go check names an invalid key without printing its value.
Construct a fresh instance for each independent application. Startup/cleanup are owned by the host; constructors must not open resources or start goroutines.

This app uses Cicadel app API 1 and declares version v0.1.0. Update its manifest alongside releases. Dependency requirements are explicit half-open semantic-version ranges; Go modules select actual dependency versions.

For local development, add a host go.mod replace for MODULE and a require version. Commit normal module version pins before deployment. Disabling/removing this app never drops data automatically.

Public files under assets/static are App.Static: the host serves them at /static/APP/ (or its configured StaticURL) and resolves cache-busting URLs with static.URL(r.Context(), "APP", name). Other files under assets/ are private Resources. Declare Manifest.Providers and App.Migrations for package-owned recorded histories; use all:assets when embedding so historical metadata is included. PostgreSQL is the currently integrated provider; do not claim other providers without tests.

Add compiled .templ bodies and typed ui.Definition exports through App.Components. Declare required ComponentAssets within Static, then validate with cicadel ui generate/check and independent consumer tests. Project overrides must preserve the original props/slots contract. See docs/component-ui.md in the framework.
`,
	}
	for path, body := range files {
		body = strings.NewReplacer("MODULE", modulePath, "ENVNAME", strings.ToUpper(name), "APP", name).Replace(body)
		if strings.HasSuffix(path, ".go") {
			formatted, e := format.Source([]byte(body))
			if e != nil {
				return e
			}
			body = string(formatted)
		}
		files[path] = body
	}
	return writeTree(dest, files)
}
func appIdentifier(s string) bool {
	if len(s) > 40 || len(s) == 0 {
		return false
	}
	for i, c := range s {
		if c >= 'a' && c <= 'z' {
			continue
		}
		if i > 0 && (c == '_' || c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}
