package scaffold

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

// TestGeneratedEvents installs a freshly generated package into a freshly
// generated project whose project/events.go subscribes to the package's typed
// Greeted event and to the accounts events. Against real PostgreSQL it signs
// in and out over HTTP, creates a user through the createuser command and
// greets through a route and a command, checking that every handler runs,
// that handlers writing through Tx commit with the account change and that a
// failing handler rolls it back.
func TestGeneratedEvents(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	plugin, consumer := filepath.Join(temp, "greet"), filepath.Join(temp, "consumer")
	const module = "example.com/greetevents"
	if err := Package(plugin, module, "greet"); err != nil {
		t.Fatal(err)
	}
	if err := Project(consumer, "example.com/eventconsumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(consumer, "project/apps.go"), `package project
import("github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/formsets";"gorm.io/gorm";greet "`+module+`")
func InstalledApps(db *gorm.DB)([]cicadel.App,error){return []cicadel.App{formsets.App(),greet.New(greet.Options{Greeting:"Hello events"})},nil}
`)
	writeFile(t, filepath.Join(consumer, "project/events.go"), eventsConsumerSubscriptions)
	writeFile(t, filepath.Join(consumer, "project/events_workflow_test.go"), eventsConsumerWorkflow)
	env := map[string]string{"GOWORK": "off", "DATABASE_URL": fixture.URL, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "127.0.0.1"}
	run := func(dir string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir = dir
		cmd.Env = commandEnv(env)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	replaces := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}
	run(plugin, "mod", "edit", "-require=github.com/cicadalabsmv/cicadel@v0.0.0")
	run(plugin, replaces...)
	run(plugin, "mod", "tidy")
	run(plugin, "test", "-race", "-count=1", "./...")
	run(consumer, append(replaces, "-require="+module+"@v0.0.0", "-replace="+module+"="+plugin)...)
	run(consumer, "mod", "tidy")
	out := run(consumer, "run", "manage.go", "apps")
	// First-party manifests report the module version the host selected.
	accountsVersion := strings.TrimSpace(run(consumer, "list", "-m", "-f", "{{.Version}}", "github.com/cicadalabsmv/cicadel/contrib/accounts"))
	formsetsVersion := strings.TrimSpace(run(consumer, "list", "-m", "-f", "{{.Version}}", "github.com/cicadalabsmv/cicadel/contrib/formsets"))
	for _, want := range []string{"project (local)\n  handles accounts.user_created\n", "  emits accounts.logged_in\n", "  emits greet.greeted\n", "  handles greet.greeted\n", "accounts github.com/cicadalabsmv/cicadel/contrib/accounts " + accountsVersion + " api=1\n", "formsets github.com/cicadalabsmv/cicadel/contrib/formsets " + formsetsVersion + " api=1\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("apps output lacks %q:\n%s", want, out)
		}
	}
	run(consumer, "test", "-race", "-count=1", "-run", "TestEventsWorkflow", "./project")
}

const eventsConsumerSubscriptions = `package project
import("context";"errors";"strings";"sync";"github.com/cicadalabsmv/cicadel/contrib/accounts";"github.com/cicadalabsmv/cicadel/pkg/events";"gorm.io/gorm";greet "example.com/greetevents")
var seen struct{sync.Mutex;entries []string}
func note(entry string){seen.Lock();defer seen.Unlock();seen.entries=append(seen.entries,entry)}
func Seen()string{seen.Lock();defer seen.Unlock();return strings.Join(seen.entries,",")}
func audit(tx *gorm.DB,entry string)error{note(entry);return tx.Exec("INSERT INTO audit(entry) VALUES (?)",entry).Error}
func Subscriptions()[]events.Subscription{return []events.Subscription{
 accounts.UserCreated.Handle(func(_ context.Context,e accounts.UserCreation)error{if strings.HasPrefix(e.User.Username,"blocked"){return errors.New("blocked domain")};return audit(e.Tx,"created:"+e.User.Username)}),
 accounts.LoggedIn.Handle(func(_ context.Context,e accounts.Login)error{return audit(e.Tx,"login:"+e.User.Username)}),
 accounts.LoginFailed.Handle(func(_ context.Context,e accounts.LoginFailure)error{note("failed:"+e.Username);return nil}),
 accounts.LoggedOut.Handle(func(_ context.Context,e accounts.Logout)error{return audit(e.Tx,"logout")}),
 greet.Greeted.Handle(func(_ context.Context,g greet.Greeting)error{note("greeted:"+g.Source);return nil}),
}}
`

const eventsConsumerWorkflow = `package project
import("github.com/cicadalabsmv/cicadel/pkg/security";"context";"io";"net/http";"net/http/cookiejar";"net/http/httptest";"net/url";"regexp";"strings";"testing")
func TestEventsWorkflow(t *testing.T){
 t.Cleanup(security.EnableFastTestPasswordHashing())
 // Each command runs on a freshly built application, as manage.go does.
 command:=func(args ...string)error{manager,close,err:=Build(t.Context(),args...);if err!=nil{return err};defer close();return manager.Run(t.Context(),args)}
 if err:=command("migrate");err!=nil{t.Fatal(err)}
 manager,close,err:=Build(t.Context());if err!=nil{t.Fatal(err)}
 if err:=manager.DB.Exec("CREATE TABLE audit (id BIGSERIAL PRIMARY KEY, entry TEXT NOT NULL)").Error;err!=nil{close();t.Fatal(err)}
 t.Setenv("CICADEL_USER_PASSWORD","starter-password")
 if err:=command("createuser","owner@example.com");err!=nil{close();t.Fatal(err)}
 if err:=command("createuser","blocked@example.com");err==nil||!strings.Contains(err.Error(),"blocked domain"){close();t.Fatal("refused creation",err)}
 var blocked int64;manager.DB.Table("accounts_users").Where("username=?","blocked@example.com").Count(&blocked);if blocked!=0{close();t.Fatal("handler error did not roll back the user")}
 close();manager,close,err=Build(t.Context());if err!=nil{t.Fatal(err)};defer close()
 if err:=manager.App.Start(t.Context());err!=nil{t.Fatal(err)};defer manager.App.Close(context.Background())
 server:=httptest.NewServer(manager.App);defer server.Close();client:=server.Client();jar,_:=cookiejar.New(nil);client.Jar=jar;client.CheckRedirect=func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}
 request:=func(method,path string,form url.Values)(int,string){t.Helper();var body io.Reader;if form!=nil{body=strings.NewReader(form.Encode())};r,_:=http.NewRequest(method,server.URL+path,body);if form!=nil{r.Header.Set("Content-Type","application/x-www-form-urlencoded")};res,err:=client.Do(r);if err!=nil{t.Fatal(err)};defer res.Body.Close();data,_:=io.ReadAll(res.Body);return res.StatusCode,string(data)}
 token:=func(path string)string{t.Helper();status,body:=request("GET",path,nil);if status!=200{t.Fatal(status,body)};found:=regexp.MustCompile(` + "`" + `name="csrf_token" value="([a-f0-9]+)"` + "`" + `).FindStringSubmatch(body);if len(found)!=2{t.Fatal(body)};return found[1]}
 if status,_:=request("POST","/accounts/login",url.Values{"csrf_token":{token("/accounts/login")},"username":{"owner@example.com"},"password":{"not-the-password"}});status==303{t.Fatal("wrong password accepted")}
 if status,_:=request("POST","/accounts/login",url.Values{"csrf_token":{token("/accounts/login")},"username":{"owner@example.com"},"password":{"starter-password"}});status!=303{t.Fatal("sign-in",status)}
 if status,_:=request("POST","/accounts/logout",url.Values{"csrf_token":{token("/accounts")}});status!=303{t.Fatal("sign-out",status)}
 if status,_:=request("GET","/greet/",nil);status!=200{t.Fatal("greet",status)}
 if err:=manager.Run(t.Context(),[]string{"greet:hello"});err!=nil{t.Fatal(err)}
 if got,want:=Seen(),"created:owner@example.com,failed:owner@example.com,login:owner@example.com,logout,greeted:http,greeted:command";got!=want{t.Fatalf("events %s, want %s",got,want)}
 var audited []string;manager.DB.Table("audit").Order("id").Pluck("entry",&audited)
 if strings.Join(audited,",")!="created:owner@example.com,login:owner@example.com,logout"{t.Fatalf("audit rows %v",audited)}
}
`
