package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

// A generated consumer compiles its session store selection and validates the
// browser policy without starting an HTTP server or requiring migrations.
func TestGeneratedSessionPolicy(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "sessionapp")
	if err := Project(destination, "example.com/sessionapp"); err != nil {
		t.Fatal(err)
	}
	source := `package project
import(
 "crypto/tls"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
 "time"
 "github.com/cicadalabsmv/cicadel"
 "github.com/cicadalabsmv/cicadel/pkg/htmx"
 "github.com/cicadalabsmv/cicadel/pkg/urls"
)
func TestBrowserSessionPolicy(t *testing.T){
 t.Setenv("CICADEL_BROWSER_SESSION_LIFETIME","2h")
 t.Setenv("CICADEL_BROWSER_SESSION_IDLE_TIMEOUT","20m")
 options,err:=BrowserSessionOptions(true);if err!=nil||options.Lifetime!=2*time.Hour||options.IdleTimeout!=20*time.Minute||!options.Secure{t.Fatal(options,err)}
 t.Setenv("CICADEL_BROWSER_SESSION_IDLE_TIMEOUT","3h")
 if _,err:=BrowserSessionOptions(true);err==nil{t.Fatal("idle timeout longer than lifetime accepted")}
 t.Setenv("CICADEL_BROWSER_SESSION_IDLE_TIMEOUT","bogus")
 if _,err:=BrowserSessionOptions(true);err==nil{t.Fatal("bad duration accepted")}
 t.Setenv("CICADEL_BROWSER_SESSION_IDLE_TIMEOUT","20m")
 t.Setenv("CICADEL_BROWSER_SESSION_STORE","memory")
 _,close,err:=Build(t.Context());if err!=nil{t.Fatal("memory store build",err)};close()
 t.Setenv("CICADEL_BROWSER_SESSION_STORE","invalid")
 if _,_,err:=Build(t.Context());err==nil{t.Fatal("invalid store accepted")}
}

func TestBuildWiresCSRFTrustedOriginsAndHTMXStatic(t *testing.T){
 t.Setenv("CICADEL_BROWSER_SESSION_STORE","memory")
 t.Setenv("CICADEL_CSRF_TRUSTED_ORIGINS","https://portal.example.com")
 origApps:=appsWithDeps
 defer func(){appsWithDeps=origApps}()
 var csrfToken string
 registerAppsWithDeps(func(deps Deps)([]cicadel.App,error){
  base,err:=InstalledAppsWithDeps(deps);if err!=nil{return nil,err}
  if deps.Sessions==nil{return base,nil}
  probe:=cicadel.App{
   Name:"probe",
   Middleware:[]cicadel.Middleware{deps.Sessions.CSRF},
   Routes:[]urls.Route{
    urls.LoginNotRequired(urls.Path("GET","/probe/token","probe:token",func(w http.ResponseWriter,r *http.Request){
     csrfToken=deps.Sessions.CSRFToken(r.Context())
     w.WriteHeader(http.StatusOK)
    })),
    urls.LoginNotRequired(urls.Path("POST","/probe/act","probe:act",func(w http.ResponseWriter,r *http.Request){
     w.WriteHeader(http.StatusNoContent)
    })),
   },
  }
  return append(base,probe),nil
 })
 manager,closeFn,err:=Build(t.Context());if err!=nil{t.Fatal(err)}
 defer closeFn()
 if err:=manager.App.Start(t.Context());err!=nil{t.Fatal(err)}
 defer func(){_ = manager.App.Close(t.Context())}()

 // Verify htmx.Static() is registered in the application static manifest.
 htmxURL,err:=manager.App.Static().URL("htmx",htmx.AssetName)
 if err!=nil||!strings.HasPrefix(htmxURL,"/static/htmx/htmx-"){t.Fatalf("unexpected htmx static URL: %q %v",htmxURL,err)}
 if scriptURL:=htmx.ScriptURL(manager.App.Context(t.Context()));scriptURL!=htmxURL{t.Fatalf("htmx.ScriptURL=%q want %q",scriptURL,htmxURL)}

 // Verify CICADEL_CSRF_TRUSTED_ORIGINS flows into Sessions.CSRF automatically.
 getReq:=httptest.NewRequest(http.MethodGet,"https://app.example.com/probe/token",nil)
 getReq.TLS=&tls.ConnectionState{HandshakeComplete:true}
 getRec:=httptest.NewRecorder()
 manager.App.ServeHTTP(getRec,getReq)
 cookies:=getRec.Result().Cookies()
 if getRec.Code!=http.StatusOK||len(cookies)==0||len(csrfToken)!=64{t.Fatalf("bootstrap failed: code=%d cookies=%d tokLen=%d",getRec.Code,len(cookies),len(csrfToken))}

 post:=func(origin string)int{
  req:=httptest.NewRequest(http.MethodPost,"https://app.example.com/probe/act",strings.NewReader("a=1"))
  req.TLS=&tls.ConnectionState{HandshakeComplete:true}
  req.Header.Set("Content-Type","application/x-www-form-urlencoded")
  req.Header.Set("X-CSRF-Token",csrfToken)
  req.Header.Set("Origin",origin)
  req.Header.Set("Sec-Fetch-Site","cross-site")
  for _,c:=range cookies{req.AddCookie(c)}
  rec:=httptest.NewRecorder()
  manager.App.ServeHTTP(rec,req)
  return rec.Code
 }
 if code:=post("https://portal.example.com");code!=http.StatusNoContent{t.Fatalf("trusted origin got %d, want 204",code)}
 if code:=post("https://evil.example.com");code!=http.StatusForbidden{t.Fatalf("untrusted origin got %d, want 403",code)}
}
`
	if err := os.WriteFile(filepath.Join(destination, "project", "session_policy_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets")},
		{"mod", "tidy"}, {"test", "-timeout=5m", "./project", "-run", "TestBrowserSessionPolicy|TestBuildWiresCSRFTrustedOriginsAndHTMXStatic"},
	} {
		command := exec.CommandContext(t.Context(), "go", args...)
		command.Dir = destination
		command.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": fixture.URL, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
}
