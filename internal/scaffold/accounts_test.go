package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
)

func TestGeneratedAccountsStarter(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "application")
	if err := Project(destination, "example.com/authstarter"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "project", "accounts_workflow_test.go"), []byte(accountsStarterWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	testKey := signing.GenerateKey()
	for _, args := range [][]string{
		{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")},
		{"mod", "tidy"}, {"tool", "cicadel", "ui", "build"}, {"tool", "cicadel", "ui", "check", "--json"}, {"test", "-race", "./..."}, {"run", "manage.go", "check"}, {"build", "-trimpath", "-o", "server", "."},
	} {
		command := exec.CommandContext(t.Context(), "go", args...)
		command.Dir = destination
		command.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": fixture.URL, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "127.0.0.1", "CICADEL_LOG_FORMAT": "json", "CICADEL_SECRET_KEY": testKey, "CICADEL_ACCOUNTS_REGISTRATION_ENABLED": "true", "CICADEL_PUBLIC_URL": "https://example.test", "CICADEL_MAIL_FROM": "accounts@example.test"})
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

const accountsStarterWorkflow = `package project
import("github.com/cicadalabsmv/cicadel/pkg/security";"context";"io";"net/http";"net/http/cookiejar";"net/http/httptest";"net/url";"regexp";"strings";"testing";"github.com/cicadalabsmv/cicadel/contrib/accounts";ymail "github.com/cicadalabsmv/cicadel/pkg/mail")
type captureMail struct{messages []ymail.Message}
func(c *captureMail)Send(_ context.Context,m ymail.Message)error{c.messages=append(c.messages,m);return nil}
func TestAccountsStarterWorkflow(t *testing.T){
 t.Cleanup(security.EnableFastTestPasswordHashing())
 capture:=&captureMail{};AccountMailTransport=capture
 // help runs in the offline build and still lists and describes project commands.
 offline,closeOffline,err:=Build(t.Context(),"help");if err!=nil{t.Fatal(err)};var listed strings.Builder;offline.Output=&listed
 if err:=offline.Run(t.Context(),[]string{"help"});err!=nil||!strings.Contains(listed.String(),"\ncreateuser\n")||!strings.Contains(listed.String(),"\ncreatesuperuser\n"){t.Fatal(err,listed.String())}
 listed.Reset();if err:=offline.Run(t.Context(),[]string{"help","createuser"});err!=nil||!strings.Contains(listed.String(),"CICADEL_USER_PASSWORD"){t.Fatal(err,listed.String())}
 closeOffline()
 manager,close,err:=Build(t.Context());if err!=nil{t.Fatal(err)}
 if err:=manager.Run(t.Context(),[]string{"migrate"});err!=nil{t.Fatal(err)}
 t.Setenv("CICADEL_USER_PASSWORD","starter-password")
 if err:=manager.Run(t.Context(),[]string{"createuser","owner@example.com"});err!=nil{close();t.Fatal(err)}
 close();manager,close,err=Build(t.Context());if err!=nil{t.Fatal(err)}
 if err:=manager.Run(t.Context(),[]string{"createsuperuser","admin@example.com"});err!=nil{close();t.Fatal(err)}
 close();manager,close,err=Build(t.Context());if err!=nil{t.Fatal(err)};defer close()
 if err:=manager.App.Start(t.Context());err!=nil{t.Fatal(err)};defer manager.App.Close(context.Background())
 server:=httptest.NewServer(manager.App);defer server.Close();client:=server.Client();jar,_:=cookiejar.New(nil);client.Jar=jar;client.CheckRedirect=func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}
 request:=func(method,path string,form url.Values)(int,string,http.Header){t.Helper();var body io.Reader;if form!=nil{body=strings.NewReader(form.Encode())};r,_:=http.NewRequest(method,server.URL+path,body);if form!=nil{r.Header.Set("Content-Type","application/x-www-form-urlencoded")};res,err:=client.Do(r);if err!=nil{t.Fatal(err)};defer res.Body.Close();data,_:=io.ReadAll(res.Body);return res.StatusCode,string(data),res.Header}
 token:=func(path string)string{t.Helper();status,body,_:=request("GET",path,nil);if status!=200{t.Fatal(status,body)};found:=regexp.MustCompile(` + "`" + `name="csrf_token" value="([a-f0-9]+)"` + "`" + `).FindStringSubmatch(body);if len(found)!=2{t.Fatal(body)};return found[1]}
 csrf:=token("/accounts/login")
 status,_,login:=request("POST","/accounts/login",url.Values{"csrf_token":{csrf},"username":{"owner@example.com"},"password":{"starter-password"}});if status!=303{t.Fatal(status)}
 // The project-wide session middleware wraps the account pages' own: the
 // session is saved and its cookie written once.
 if cookies:=login.Values("Set-Cookie");len(cookies)!=1{t.Fatal("login session cookies",cookies)}
 status,home,homeHeaders:=request("GET","/",nil);if status!=200||!strings.Contains(home,"Application started.")||strings.Contains(home,"aria-label=\"Messages\"")||homeHeaders.Get("Vary")!="Cookie"{t.Fatal(status,homeHeaders,home)}
 status,body,_:=request("GET","/accounts",nil);if status!=200||!strings.Contains(body,"owner@example.com"){t.Fatal(status,body)}
 // The admin site and starter root are protected by default: plain users are refused admin, anonymous visitors sign in first.
 if status,_,_:=request("GET","/admin/",nil);status!=403{t.Fatal("non-staff admin",status)}
 anonymous:=&http.Client{Transport:client.Transport,CheckRedirect:client.CheckRedirect};res,err:=anonymous.Get(server.URL+"/");if err!=nil{t.Fatal(err)};res.Body.Close();if res.StatusCode!=303||res.Header.Get("Location")!="/accounts/login"{t.Fatal("anonymous home",res.StatusCode,res.Header.Get("Location"))}
 res,err=anonymous.Get(server.URL+"/admin/");if err!=nil{t.Fatal(err)};res.Body.Close();if res.StatusCode!=303||res.Header.Get("Location")!="/accounts/login?next=%2Fadmin%2F"{t.Fatal("anonymous admin",res.StatusCode,res.Header.Get("Location"))}
 staffJar,_:=cookiejar.New(nil);staff:=&http.Client{Transport:client.Transport,Jar:staffJar,CheckRedirect:client.CheckRedirect}
 staffGet:=func(path string)(int,string){t.Helper();res,err:=staff.Get(server.URL+path);if err!=nil{t.Fatal(err)};defer res.Body.Close();data,_:=io.ReadAll(res.Body);return res.StatusCode,string(data)}
 _,loginPage:=staffGet("/accounts/login");staffToken:=regexp.MustCompile(` + "`" + `name="csrf_token" value="([a-f0-9]+)"` + "`" + `).FindStringSubmatch(loginPage)
 res,err=staff.PostForm(server.URL+"/accounts/login",url.Values{"csrf_token":{staffToken[1]},"username":{"admin@example.com"},"password":{"starter-password"}});if err!=nil{t.Fatal(err)};res.Body.Close();if res.StatusCode!=303{t.Fatal("superuser login",res.StatusCode)}
 if status,page:=staffGet("/admin/");status!=200||!strings.Contains(page,"<h1>Administration</h1>")||!strings.Contains(page,` + "`" + `href="/admin/users/"` + "`" + `)||!strings.Contains(page,` + "`" + `href="/admin/groups/"` + "`" + `){t.Fatal("superuser admin",status,page)}
 if status,page:=staffGet("/admin/users/");status!=200||!strings.Contains(page,"owner@example.com")||!strings.Contains(page,"admin@example.com"){t.Fatal("users admin",status,page)}
 if status,page:=staffGet("/admin/groups/");status!=200||!strings.Contains(page,"<h1>Groups</h1>"){t.Fatal("groups admin",status,page)}
 if status,page:=staffGet("/admin/log/");status!=200||!strings.Contains(page,"No changes have been recorded."){t.Fatal("admin log",status,page)}
 stylesheet,err:=manager.App.Static().URL("accounts","app.css");if err!=nil||!strings.Contains(body,stylesheet){t.Fatal(stylesheet,err)};status,css,headers:=request("GET",stylesheet,nil);if status!=200||!strings.Contains(css,".light-column")||headers.Get("Cache-Control")!="public, max-age=31536000, immutable"{t.Fatal(status)};if status,_,_:=request("GET","/accounts/style.css",nil);status!=404{t.Fatal("legacy stylesheet route",status)}
 service,_:=accounts.New(accounts.Options{DB:manager.DB,Cost:10,PreferredHasher:"argon2id"});var user accounts.User;if err:=manager.DB.Where("username=?","owner@example.com").First(&user).Error;err!=nil{t.Fatal(err)}
 csrf=token("/accounts/change-password");status,_,changeHeaders:=request("POST","/accounts/change-password",url.Values{"csrf_token":{csrf},"old_password":{"starter-password"},"password":{"replacement-password"},"confirm_password":{"replacement-password"}});if status!=303||changeHeaders.Get("Location")!="/accounts"{t.Fatal(status,changeHeaders.Get("Location"))}
 if _,err:=service.Login(t.Context(),user.Username,"replacement-password");err!=nil{t.Fatal(err)}
 status,_,_=request("GET","/accounts",nil);if status!=200{t.Fatal("password change lost current cookie login",status)}
 csrf=token("/accounts/register");status,_,_=request("POST","/accounts/register",url.Values{"csrf_token":{csrf},"email":{"new@example.com"},"password":{"another-strong-password"},"confirm_password":{"another-strong-password"}});if status!=200||len(capture.messages)!=1{t.Fatal("registration delivery",status,len(capture.messages))}
 message:=capture.messages[0];if len(message.To)!=1||message.To[0]!="new@example.com"||message.Subject!="Verify your email"{t.Fatal(message)}
 found:=regexp.MustCompile(` + "`" + `https://example.test/accounts/verify\?token=[^\s]+` + "`" + `).FindString(message.Text);link,err:=url.Parse(found);if err!=nil||link.Query().Get("token")==""{t.Fatal("verification email",err,message.Text)}
 csrf=token("/accounts/verify?token="+url.QueryEscape(link.Query().Get("token")));status,_,_=request("POST","/accounts/verify",url.Values{"csrf_token":{csrf},"token":{link.Query().Get("token")},"password":{"another-strong-password"}});if status!=303{t.Fatal("verify",status)}
 if _,err:=service.Login(t.Context(),"new@example.com","another-strong-password");err!=nil{t.Fatal("verified account",err)}
 syncManager,syncClose,err:=Build(t.Context());if err!=nil{t.Fatal(err)};defer syncClose()
 if err:=syncManager.Run(t.Context(),[]string{"syncpermissions"});err!=nil{t.Fatal(err)}
}
`
