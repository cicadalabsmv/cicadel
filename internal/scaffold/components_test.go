package scaffold

import (
	"crypto/sha256"
	"fmt"
	"github.com/cicadalabsmv/cicadel/internal/tailwind"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Installs a real versioned Go module through a local proxy into a fresh starter.
// The library has no consumer replace directive and the production executable is
// exercised outside its source tree. No browser or database is involved.
func TestExternalComponentLibrary(t *testing.T) {
	parallelProject(t)
	root, _ := filepath.Abs("../..")
	tmp := t.TempDir()
	plugin := filepath.Join(tmp, "library")
	consumer := filepath.Join(tmp, "consumer")
	proxy := filepath.Join(tmp, "proxy")
	digest := sha256.Sum256([]byte(tmp))
	module := fmt.Sprintf("example.com/cards-%x", digest[:6])
	source := filepath.Join(root, "examples/component-library")
	err := filepath.WalkDir(source, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(source, path)
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		writeFile(t, filepath.Join(plugin, rel), strings.ReplaceAll(string(b), "example.com/cicadel-cards", module))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(plugin, "go.mod"), "module "+module+"\n\ngo 1.26.12\nrequire github.com/cicadalabsmv/cicadel v0.0.0\n")
	// An installed library's class candidates are discovered only when explicitly
	// listed in the host CSS configuration, even from Go's external module cache.
	writeFile(t, filepath.Join(plugin, "tailwind_classes.go"), "package cards\nconst BadgeClass = \"text-amber-700\"\n")
	publishModule(t, proxy, plugin, module, "v0.1.0")
	if err = Project(consumer, "example.com/consumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(consumer, "ui.css.json"), fmt.Sprintf(`{"version":"v4.3.3","input":"project/styles/input.css","output":"project/static/app.css","packages":[%q]}`, module))
	writeFile(t, filepath.Join(consumer, "project/apps.go"), `package project
import("github.com/cicadalabsmv/cicadel";"gorm.io/gorm";cards "`+module+`")
func InstalledApps(_ *gorm.DB)([]cicadel.App,error){return []cicadel.App{cards.New()},nil}
`)
	writeFile(t, filepath.Join(consumer, "project/application.go"), `package project
import("context";"os";"net/http";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/management";"github.com/cicadalabsmv/cicadel/pkg/ui";"github.com/cicadalabsmv/cicadel/pkg/urls";"github.com/cicadalabsmv/cicadel/pkg/response";"example.com/consumer/project/settings";cards "`+module+`")
func Build(ctx context.Context, args ...string)(management.Manager,func(),error){
 close:=func(){};s,err:=settings.Load();if err!=nil{return management.Manager{},close,err}
 installed,err:=InstalledApps(nil);if err!=nil{return management.Manager{},close,err}
 override:=cards.Card;override.Body=customCard
 project:=cicadel.App{Name:"project",DependsOn:[]string{"cards"},Static:StaticFiles(),ComponentOverrides:[]ui.Export{override.Override(1)}}
 apps:=append(installed,project);registry,err:=cicadel.ComponentRegistry(apps);if err!=nil{return management.Manager{},close,err}
 card,err:=ui.Resolve(registry,cards.Card);if err!=nil{return management.Manager{},close,err}
 routes,err:=RootURLs();if err!=nil{return management.Manager{},close,err}
 routes=append(routes,urls.Path("GET","/library","library",func(w http.ResponseWriter,r *http.Request){text:=r.URL.Query().Get("text");if text==""{text="Welcome"};content:=card.Call(cards.Props{Title:text},cards.Slots{Children:ui.Text("child "+text),Footer:ui.Text("named footer")});if err:=(ui.Renderer{}).HTML(r.Context(),w,200,content);err!=nil{response.Error(w,500)}}))
 apps[len(apps)-1].Routes=routes;app,err:=cicadel.New(s,apps);if err!=nil{return management.Manager{},close,err};return management.Manager{App:app,Output:os.Stdout},close,nil
}
`)
	// This test replaces project/application.go with a minimal DB-less Build;
	// remove the starter browser E2E test so go test ./... exercises the
	// external component library without requiring a database or browser.
	if err := os.Remove(filepath.Join(consumer, "project/e2e_test.go")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(consumer, "project/library.templ"), `package project
import cards "`+module+`"

templ customCard(p cards.Props,s cards.Slots) {
 <article data-override="yes"><h1>{ p.Title }</h1>@s.Children<aside>@s.Footer</aside></article>
}
`)
	writeFile(t, filepath.Join(consumer, "project/library_test.go"), `package project
import("testing";"strings";"fmt";"sync";"net/url";"github.com/cicadalabsmv/cicadel/pkg/apptest";"github.com/cicadalabsmv/cicadel/pkg/ui";cards "`+module+`")
func TestInstalledComponents(t *testing.T){
 m,close,err:=Build(t.Context());if err!=nil{t.Fatal(err)};defer close();if err=m.App.Start(t.Context());err!=nil{t.Fatal(err)};defer m.App.Close(t.Context())
 client:=apptest.NewClient(m.App)
 client.Get(t,"/library").Status(t,200).Contains(t,"data-override=\"yes\"").Contains(t,"child Welcome").Contains(t,"<aside>named footer</aside>")
 for _,asset:=range [][2]string{{"cards","card.css"},{"project","app.css"}}{u,err:=m.App.Static().URL(asset[0],asset[1]);if err!=nil{t.Fatal(err)};client.Get(t,u).Status(t,200)}
 card,_:=m.App.Static().URL("cards","card.css");client.Get(t,card).Contains(t,"padding");css,_:=m.App.Static().URL("project","app.css");client.Get(t,css).Contains(t,".text-amber-700");client.Get(t,"/").Status(t,200).Contains(t,css)
 attack:="</h1><script>alert(1)</script>";res:=client.Get(t,"/library?text="+url.QueryEscape(attack));res.Status(t,200);if strings.Contains(string(res.Body),"<script>"){t.Fatal(string(res.Body))}
 var wg sync.WaitGroup;for i:=range 20{wg.Go(func(){text:=fmt.Sprintf("isolation-%d!",i);c:=apptest.NewClient(m.App);c.Get(t,"/library?text="+text).Status(t,200).Contains(t,"<h1>"+text+"</h1>")})};wg.Wait()
 d,err:=ui.Resolve(m.App.Components,cards.Card);if err!=nil{t.Fatal(err)};if _,err=(ui.Renderer{}).Render(t.Context(),d.Call(cards.Props{},cards.Slots{}));err==nil{t.Fatal("override lost validation")}
}
`)
	if err = uic.Generate(consumer, false); err != nil {
		t.Fatal(err)
	}
	env := commandEnv(map[string]string{"GOWORK": "off", "GOPROXY": "file://" + filepath.ToSlash(proxy) + ",https://proxy.golang.org", "GONOSUMDB": module, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "DATABASE_URL": "", "TEMPL_DEV_MODE": "true"})
	run := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command(args[0], args[1:]...)
		c.Dir = dir
		c.Env = env
		if b, e := c.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s %v", args, b, e)
		}
	}
	run(consumer, "go", "mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"))
	run(consumer, "go", "get", module+"@v0.1.0")
	run(consumer, "go", "mod", "tidy")
	if err := tailwind.Build(t.Context(), consumer, false); err != nil {
		t.Fatal(err)
	}
	css, err := os.ReadFile(filepath.Join(consumer, "project/static/app.css"))
	if err != nil || !strings.Contains(string(css), ".text-amber-700") {
		t.Fatalf("installed package CSS missing: %v", err)
	}
	run(consumer, "go", "run", "github.com/cicadalabsmv/cicadel/cmd/cicadel", "ui", "check", "--json")
	run(consumer, "go", "test", "-race", "./...")
	testBinary := filepath.Join(tmp, "production-test")
	server := filepath.Join(tmp, "server")
	run(consumer, "go", "test", "-c", "-o", testBinary, "./project")
	run(consumer, "go", "build", "-trimpath", "-o", server, ".")
	outside := t.TempDir()
	run(outside, testBinary, "-test.run=TestInstalledComponents")
	run(outside, server, "check")
}
