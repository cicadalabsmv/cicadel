package scaffold

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte(body), 0644); e != nil {
		t.Fatal(e)
	}
}

// publishModule writes the Go proxy protocol locally. The consumer really runs
// go get/version selection; there is no replace directive for the plugin.
func publishModule(t *testing.T, proxy, source, module, version string) {
	t.Helper()
	base := filepath.Join(proxy, module, "@v")
	mod, e := os.ReadFile(filepath.Join(source, "go.mod"))
	if e != nil {
		t.Fatal(e)
	}
	writeFile(t, filepath.Join(base, version+".mod"), string(mod))
	info, _ := json.Marshal(map[string]string{"Version": version, "Time": "2026-10-29T00:00:00Z"})
	writeFile(t, filepath.Join(base, version+".info"), string(info))
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	e = filepath.WalkDir(source, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		rel, e := filepath.Rel(source, path)
		if e != nil {
			return e
		}
		w, e := z.Create(module + "@" + version + "/" + filepath.ToSlash(rel))
		if e != nil {
			return e
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		_, e = w.Write(b)
		return e
	})
	if e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	writeFile(t, filepath.Join(base, version+".zip"), archive.String())
	f, e := os.OpenFile(filepath.Join(base, "list"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if e != nil {
		t.Fatal(e)
	}
	fmt.Fprintln(f, version)
	f.Close()
}
func commandEnv(values map[string]string) []string {
	env := []string{}
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if _, replace := values[key]; !replace {
			env = append(env, item)
		}
	}
	for k, v := range values {
		env = append(env, k+"="+v)
	}
	return env
}
func TestInstallUpgradeRemoveExternalPackage(t *testing.T) {
	t.Run("commands", func(t *testing.T) { testExternalPackageLifecycle(t, false) })
	t.Run("components", func(t *testing.T) { testExternalPackageLifecycle(t, true) })
}

func testExternalPackageLifecycle(t *testing.T, components bool) {
	parallelProject(t)
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	temp := t.TempDir()
	plugin := filepath.Join(temp, "plugin")
	consumer := filepath.Join(temp, "consumer")
	proxy := filepath.Join(temp, "proxy")
	digest := sha256.Sum256([]byte(temp))
	module := fmt.Sprintf("example.com/cicadel-install-test-%x", digest[:6])
	if e = Package(plugin, module, "greetings"); e != nil {
		t.Fatal(e)
	}
	if e = Project(consumer, "example.com/consumer"); e != nil {
		t.Fatal(e)
	}
	// Add package-owned migrations as an independent app author would. Their
	// lifecycle must work through public APIs with no host-source patch beyond registration.
	source, e := os.ReadFile(filepath.Join(plugin, "app.go"))
	if e != nil {
		t.Fatal(e)
	}
	source = []byte(strings.Replace(string(source), "func New(options Options) cicadel.App {", "func baseApp(options Options) cicadel.App {", 1))
	writeFile(t, filepath.Join(plugin, "app.go"), string(source))
	writeFile(t, filepath.Join(plugin, "database.go"), `package greetings
import("io/fs";"github.com/cicadalabsmv/cicadel")
func New(options Options)cicadel.App{app:=baseApp(options);source,err:=fs.Sub(bundled,"assets/migrations");if err!=nil{panic(err)};app.Migrations=source;app.Manifest.Providers=[]string{"postgres"};return app}
`)
	if components {
		for _, name := range []string{"cards.go", "card.templ", "static/card.css"} {
			b, err := os.ReadFile(filepath.Join(root, "examples/component-library", name))
			if err != nil {
				t.Fatal(err)
			}
			body := strings.ReplaceAll(string(b), "package cards", "package greetings")
			body = strings.ReplaceAll(body, "func New()", "func componentApp()")
			body = strings.ReplaceAll(body, "cards:card", "greetings:card")
			writeFile(t, filepath.Join(plugin, name), body)
		}
		if err := uic.Generate(plugin, false); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"card.templ", "static/card.css"} {
			b, err := os.ReadFile(filepath.Join(plugin, name))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(plugin, "assets", name), string(b))
		}
		b, err := os.ReadFile(filepath.Join(plugin, "database.go"))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(plugin, "database.go"), strings.Replace(string(b), "return app}", "app.Components=componentApp().Components;app.ComponentAssets=componentApp().ComponentAssets;return app}", 1))
	}
	migrationDefinition := migrations.Definition{Name: "greetings", Directory: filepath.Join(plugin, "assets/migrations")}
	state := migrations.State{Tables: []migrations.Table{{Name: "package_greetings_data", Columns: []migrations.Column{{Name: "id", Type: "int32", Primary: true, NotNull: true}, {Name: "value", Type: "text", NotNull: true}}}}}
	initial := migrations.Operation{Kind: "create_table", Table: state.Tables[0].Name, Definition: &state.Tables[0]}
	if _, err := migrations.RecordOperations(migrationDefinition, state, []migrations.Operation{initial}, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(plugin, "go.mod"), "module "+module+"\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.0.0\n")
	publishModule(t, proxy, plugin, module, "v0.1.0")
	writeFile(t, filepath.Join(consumer, "project/apps.go"), `package project
import("os";"github.com/cicadalabsmv/cicadel";"gorm.io/gorm";greetings "`+module+`")
func InstalledApps(db *gorm.DB)([]cicadel.App,error){if os.Getenv("PACKAGE_DISABLED")=="true"{return nil,nil};app:=greetings.New(greetings.Options{Greeting:"Installed outside core",Output:os.Stdout});return []cicadel.App{app},nil}
`)
	writeFile(t, filepath.Join(consumer, "installed_test.go"), consumerPackageTest)
	if components {
		writeFile(t, filepath.Join(consumer, "components_test.go"), `package main
import("testing";"os";"strings";"github.com/cicadalabsmv/cicadel/pkg/ui";"example.com/consumer/project";greetings "`+module+`")
func TestComponentLifecycle(t *testing.T){m,close,err:=project.Build(t.Context());if err!=nil{t.Fatal(err)};defer close()
 d,err:=ui.Resolve(m.App.Components,greetings.Card)
 if os.Getenv("PACKAGE_REMOVED")=="true"{if err==nil{t.Fatal("disabled component retained")};return};if err!=nil{t.Fatal(err)}
 body,err:=(ui.Renderer{}).Render(t.Context(),d.Call(greetings.Props{Title:"<script>"},greetings.Slots{Children:ui.Text("child"),Footer:ui.Text("footer")}));if err!=nil{t.Fatal(err)};if !strings.Contains(string(body),"&lt;script&gt;")||!strings.Contains(string(body),"<footer>footer</footer>"){t.Fatal(string(body))}
 if _,err=(ui.Renderer{}).Render(t.Context(),d.Call(greetings.Props{},greetings.Slots{}));err==nil{t.Fatal("missing required props accepted")}
}
`)
	}

	envValues := map[string]string{"GOWORK": "off", "GOPROXY": "file://" + filepath.ToSlash(proxy) + ",https://proxy.golang.org", "GONOSUMDB": module, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "127.0.0.1", "DATABASE_URL": postgres.New(t).URL, "EXPECTED_APP_VERSION": "v0.1.0", "PACKAGE_REMOVED": "false", "PACKAGE_DISABLED": "false", "PACKAGE_COMPONENTS": strconv.FormatBool(components)}
	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 120000000000)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir = consumer
		cmd.Env = commandEnv(envValues)
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("go %v: %v\n%s", args, e, b)
		}
		return string(b)
	}
	if dsn := envValues["DATABASE_URL"]; dsn != "" {
		s := settings.Defaults()
		s.DatabaseURL = dsn
		db, e := database.Open(context.Background(), s)
		if e != nil {
			t.Fatal(e)
		}
		pool, _ := db.DB()
		_, e = pool.Exec("DROP TABLE IF EXISTS package_greetings_data,cicadel_greetings_versions CASCADE")
		if e != nil {
			t.Fatal(e)
		}
		defer func() {
			pool.Exec("DROP TABLE IF EXISTS package_greetings_data,cicadel_greetings_versions CASCADE")
			pool.Close()
		}()
	}
	run("mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"))
	run("get", module+"@v0.1.0")
	run("mod", "tidy")
	if got := run("list", "-m", "-f", "{{.Version}}", module); strings.TrimSpace(got) != "v0.1.0" {
		t.Fatal(got)
	}
	run("test", "-race", "./...")
	run("test", "-race", module)
	if envValues["DATABASE_URL"] != "" {
		if out := run("run", "manage.go", "greetings:hello"); !strings.Contains(out, "Installed outside core") {
			t.Fatal(out)
		}
	}
	appSource, e := os.ReadFile(filepath.Join(plugin, "app.go"))
	if e != nil {
		t.Fatal(e)
	}
	writeFile(t, filepath.Join(plugin, "app.go"), strings.ReplaceAll(string(appSource), "v0.1.0", "v0.2.0"))
	state.Tables[0].Columns = append(state.Tables[0].Columns, migrations.Column{Name: "note", Type: "text", NotNull: true, Default: &migrations.Literal{Kind: "string", Value: "upgraded"}})
	note := migrations.Operation{Kind: "add_column", Table: state.Tables[0].Name, Column: &state.Tables[0].Columns[len(state.Tables[0].Columns)-1]}
	if _, err := migrations.RecordOperations(migrationDefinition, state, []migrations.Operation{note}, migrations.Options{Name: "note"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(plugin, "assets/static/readme.txt"), "Upgraded asset\n")
	publishModule(t, proxy, plugin, module, "v0.2.0")
	envValues["EXPECTED_APP_VERSION"] = "v0.2.0"
	run("get", module+"@v0.2.0")
	run("mod", "tidy")
	if got := run("list", "-m", "-f", "{{.Version}}", module); strings.TrimSpace(got) != "v0.2.0" {
		t.Fatal(got)
	}
	run("test", "-race", "./...")
	// Disable without changing the selected module, then restore the same
	// registration. Applied history must survive and be accepted on restoration.
	envValues["PACKAGE_DISABLED"] = "true"
	envValues["PACKAGE_REMOVED"] = "true"
	run("test", "-race", "./...")
	if got := run("list", "-m", "-f", "{{.Version}}", module); strings.TrimSpace(got) != "v0.2.0" {
		t.Fatal("disablement changed the installed dependency", got)
	}
	envValues["PACKAGE_DISABLED"] = "false"
	envValues["PACKAGE_REMOVED"] = "false"
	run("test", "-race", "./...")
	// Removing registration does not execute uninstall code, migrations or drops.
	if components {
		if err := os.Remove(filepath.Join(consumer, "components_test.go")); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(consumer, "project/apps.go"), `package project
import("github.com/cicadalabsmv/cicadel";"gorm.io/gorm")
func InstalledApps(db *gorm.DB)([]cicadel.App,error){return nil,nil}
`)
	envValues["PACKAGE_REMOVED"] = "true"
	run("mod", "tidy")
	if got := run("list", "-m", "all"); strings.Contains(got, module) {
		t.Fatal("removed dependency retained", got)
	}
	run("test", "-race", "./...")
}

const consumerPackageTest = `package main
import("context";"io";"io/fs";"net/http";"net/http/httptest";"os";"strings";"testing";"example.com/consumer/project";"github.com/cicadalabsmv/cicadel/contrib/accounts";"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest";"github.com/cicadalabsmv/cicadel/pkg/apptest")
func TestInstalledApp(t *testing.T){ctx:=context.Background();manager,close,err:=project.Build(ctx);if err!=nil{t.Fatal(err)};defer close();removed:=os.Getenv("PACKAGE_REMOVED")=="true";expected:=os.Getenv("EXPECTED_APP_VERSION");app:=manager.App
 if manager.DB!=nil{err=manager.Run(ctx,[]string{"migrate"});if removed{if err==nil||!strings.Contains(err.Error(),"missing applied migration"){t.Fatalf("incomplete catalog accepted: %v",err)}}else if err!=nil{t.Fatal(err)};pool,_:=manager.DB.DB();if !removed{if _,err=pool.Exec("INSERT INTO package_greetings_data(id,value) VALUES(1,'preserve me') ON CONFLICT DO NOTHING");err!=nil{t.Fatal(err)}};var value string;if err=pool.QueryRow("SELECT value FROM package_greetings_data WHERE id=1").Scan(&value);err!=nil||value!="preserve me"{t.Fatal(value,err)};if expected=="v0.2.0"{var note string;if err=pool.QueryRow("SELECT note FROM package_greetings_data WHERE id=1").Scan(&note);err!=nil||note!="upgraded"{t.Fatal(note,err)}}}else{t.Log("database migration/retention checks skipped: set CICADEL_TEST_DATABASE_URL")}
 if err=app.Start(ctx);err!=nil{t.Fatal(err)};defer app.Close(ctx)
 server:=httptest.NewServer(app);defer server.Close();anon:=server.Client();anon.CheckRedirect=func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse};res,err:=anon.Get(server.URL+"/greetings/");if err!=nil{t.Fatal(err)};res.Body.Close()
 if removed{if _,err:=app.Router.Reverse("greetings:index",nil);err==nil{t.Fatal("disabled route name retained")};for _,installed:=range app.InstalledApps(){if installed.Name=="greetings"{t.Fatal("disabled manifest retained")}};if res.StatusCode!=404{t.Fatal(res.StatusCode)};if _,ok:=app.Command("greetings:hello");ok{t.Fatal("removed command retained")};if _,ok:=app.Resources("greetings");ok{t.Fatal("removed assets retained")};if _,err:=app.Static().URL("greetings","readme.txt");err==nil{t.Fatal("removed static files retained")};return}
 if res.StatusCode!=http.StatusSeeOther{t.Fatalf("anonymous /greetings/ got %d, want 303",res.StatusCode)}
 svc,err:=accounts.New(accounts.Options{DB:manager.DB,Cost:10});if err!=nil{t.Fatal(err)};_,_=svc.Create(ctx,"pkguser@example.test","strong-password-123");authed:=apptest.NewClient(app);accountstest.CookieLogin(t,authed,"pkguser@example.test","strong-password-123");authed.Get(t,"/greetings/").Status(t,200).Contains(t,"Installed outside core")
 path,err:=app.Router.Reverse("greetings:index",nil);if err!=nil||path!="/greetings/"{t.Fatal(path,err)};resources,ok:=app.Resources("greetings");if !ok{t.Fatal("missing resources")};asset,err:=fs.ReadFile(resources,"static/readme.txt");if err!=nil{t.Fatal(err)};if expected=="v0.2.0"&&!strings.Contains(string(asset),"Upgraded asset"){t.Fatal(string(asset))};publicURL,err:=app.Static().URL("greetings","readme.txt");if err!=nil||!strings.HasPrefix(publicURL,"/static/greetings/readme."){t.Fatal(publicURL,err)};published,err:=http.Get(server.URL+publicURL);if err!=nil{t.Fatal(err)};publishedBody,_:=io.ReadAll(published.Body);published.Body.Close();if published.StatusCode!=200||string(publishedBody)!=string(asset)||published.Header.Get("Cache-Control")!="public, max-age=31536000, immutable"{t.Fatal(published.StatusCode,string(publishedBody))};if os.Getenv("PACKAGE_COMPONENTS")=="true"{cardURL,err:=app.Static().URL("greetings","card.css");if err!=nil{t.Fatal(err)};card,err:=http.Get(server.URL+cardURL);if err!=nil{t.Fatal(err)};card.Body.Close();if card.StatusCode!=200{t.Fatal(card.StatusCode)}};found:=false;for _,installed:=range app.InstalledApps(){if installed.Name=="greetings"{found=true;if installed.Manifest.Version!=expected{t.Fatal(installed.Manifest.Version)}}};if !found{t.Fatal("missing installed manifest")}
}
`
