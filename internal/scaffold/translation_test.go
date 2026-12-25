package scaffold

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This fixture is deliberately external: only public contracts can be imported.
// Its two-language lookup is a contract probe, not a localization product.
func TestExternalTranslationExtension(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	plugin, consumer, proxy := filepath.Join(tmp, "plugin"), filepath.Join(tmp, "consumer"), filepath.Join(tmp, "proxy")
	digest := sha256.Sum256([]byte(tmp))
	module := fmt.Sprintf("example.com/translation-%x", digest[:6])
	writeFile(t, filepath.Join(plugin, "go.mod"), "module "+module+"\n\ngo 1.26.12\nrequire github.com/cicadalabsmv/cicadel v0.0.0\n")
	writeFile(t, filepath.Join(plugin, "translation.go"), `package translation
import("context";"net/http";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/ui";"github.com/cicadalabsmv/cicadel/pkg/urls")
type languageKey struct{}
var Greeting = ui.NewHelper[string,string]("translation","text")
// Text returns plain text for escaped rendering; unknown languages and keys have explicit fallbacks.
func Text(ctx context.Context,key string) string {
 if key!="greeting" { return key };if ctx.Value(languageKey{})=="dv" {return "މަރުޙަބާ"};return "Hello"
}
func New() cicadel.App {return cicadel.App{Name:"translation",Manifest:&cicadel.Manifest{Module:"`+module+`",Version:"v0.1.0",API:cicadel.AppAPIVersion},RenderHelpers:[]ui.HelperExport{Greeting.Export(func(ctx context.Context,key string)(string,error){return Text(ctx,key),nil})},Middleware:[]cicadel.Middleware{func(next http.Handler)http.Handler{return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){lang:=r.URL.Query().Get("lang");if lang!="dv"{lang="en"};next.ServeHTTP(w,r.WithContext(context.WithValue(r.Context(),languageKey{},lang)))})}},Routes:[]urls.Route{urls.Path("GET","/translated","translation:index",func(w http.ResponseWriter,r *http.Request){key:=r.URL.Query().Get("key");if key==""{key="greeting"};value,err:=Greeting.Call(r.Context(),key);if err!=nil{http.Error(w,"helper failed",500);return};if err:=(ui.Renderer{}).HTML(r.Context(),w,200,ui.Text(value));err!=nil{http.Error(w,"render failed",500)}})}}}
`)
	publishModule(t, proxy, plugin, module, "v0.1.0")
	if err := Project(consumer, "example.com/consumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(consumer, "extension_test.go"), `package main
import("context";"fmt";"net/http";"net/url";"sync";"testing";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/pkg/apptest";"github.com/cicadalabsmv/cicadel/pkg/urls";translation "`+module+`")
func TestExtension(t *testing.T){
 host:=cicadel.App{Name:"host",Routes:[]urls.Route{urls.Path("GET","/host","host:index",func(w http.ResponseWriter,r *http.Request){fmt.Fprint(w,translation.Text(r.Context(),"greeting"))})}}
 app:=apptest.New(t,apptest.Settings(),[]cicadel.App{translation.New(),host})
 c:=apptest.NewClient(app)
 c.Get(t,"/translated").Status(t,200).Contains(t,"Hello")
 c.Get(t,"/translated?lang=dv").Status(t,200).Contains(t,"މަރުޙަބާ")
 c.Get(t,"/translated?lang=unknown").Status(t,200).Contains(t,"Hello")
 c.Get(t,"/host?lang=dv").Status(t,200).Contains(t,"Hello")
 attack:="<script>alert(1)</script>";c.Get(t,"/translated?key="+url.QueryEscape(attack)).Status(t,200).Contains(t,"&lt;script&gt;")
 var wg sync.WaitGroup;for i:=0;i<40;i++{wg.Go(func(){client:=apptest.NewClient(app);if i%2==0{client.Get(t,"/translated?lang=dv").Status(t,200).Contains(t,"މަރުޙަބާ")}else{client.Get(t,"/translated").Status(t,200).Contains(t,"Hello")}})};wg.Wait()
 if translation.Text(context.Background(),"greeting")!="Hello"{t.Fatal("request state leaked")}
 disabled:=apptest.New(t,apptest.Settings(),[]cicadel.App{host});apptest.NewClient(disabled).Get(t,"/translated").Status(t,404);if _,err:=translation.Greeting.Call(disabled.Context(context.Background()),"greeting");err==nil{t.Fatal("disabled helper remained registered")}
}
`)
	env := commandEnv(map[string]string{"GOWORK": "off", "GOPROXY": "file://" + filepath.ToSlash(proxy) + ",https://proxy.golang.org", "GONOSUMDB": module})
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir = consumer
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	run("mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"))
	run("get", module+"@v0.1.0")
	run("mod", "tidy")
	run("test", "-race", "-run", "TestExtension", ".")
	// Removing the only import lets Go remove the module without a resolver or
	// framework uninstall hook. The standard generated application still builds.
	if err := os.Remove(filepath.Join(consumer, "extension_test.go")); err != nil {
		t.Fatal(err)
	}
	run("mod", "tidy")
	mod, err := os.ReadFile(filepath.Join(consumer, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mod), module) {
		t.Fatal("removed extension remains in go.mod")
	}
	run("build", "./...")
}
