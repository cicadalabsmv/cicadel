package scaffold

import (
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

// AppWithAPI creates an app with one model-backed /api/v1/ resource and wires
// its routes and OpenAPI metadata into a standard generated project.
func AppWithAPI(dest, name string) error {
	root, rel, module, err := findStandardProject(dest, "api")
	if err != nil {
		return err
	}
	appPath := module + "/" + filepath.ToSlash(rel)
	appsPath := filepath.Join(root, "project", "apps.go")
	apiPath := filepath.Join(root, "project", "api.go")
	appsSource, err := os.ReadFile(appsPath)
	if err != nil {
		return err
	}
	apiSource, err := os.ReadFile(apiPath)
	if err != nil {
		return err
	}
	if !strings.Contains(string(appsSource), "// API_RESOURCE_APPS") || !strings.Contains(string(apiSource), "// API_RESOURCE_REGISTRATIONS") {
		return fmt.Errorf("standard project API insertion points missing")
	}
	if err := App(dest, name); err != nil {
		return err
	}
	files := map[string]string{
		"models.go": `package APP
import "github.com/cicadalabsmv/cicadel"
type Record struct { ID int64 ` + "`gorm:\"primaryKey\"`" + `; Name string ` + "`gorm:\"not null\"`" + ` }
func (Record) TableName()string{return "APP_records"}
func Models()[]cicadel.Model{return []cicadel.Model{cicadel.ModelOf[Record]("record","APP_records")}}
`,
		"app.go": `package APP
import("embed";"io/fs";"github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/accounts";"gorm.io/gorm")
//go:embed all:migrations
var migrations embed.FS
//go:embed all:static
var public embed.FS
func New(db *gorm.DB,service *accounts.Service)(cicadel.App,error){source,err:=fs.Sub(migrations,"migrations");if err!=nil{return cicadel.App{},err};staticFiles,err:=fs.Sub(public,"static");if err!=nil{return cicadel.App{},err};registry,err:=APIRegistry(db,service);if err!=nil{return cicadel.App{},err};return cicadel.App{Name:"APP",Routes:append(URLs(),registry.AppRoutes()...),Migrations:source,MigrationDirectory:"apps/APP/migrations",Models:Models(),Static:staticFiles},nil}
`,
		"api.go": `package APP
import("net/http";"github.com/cicadalabsmv/cicadel/pkg/api";"github.com/cicadalabsmv/cicadel/contrib/accounts";"gorm.io/gorm")
type RecordInput struct {Name string ` + "`json:\"name\" api:\"required,min=2,max=120\"`" + `}
type RecordOutput struct {ID int64 ` + "`json:\"id\"`" + `;Name string ` + "`json:\"name\"`" + `}
func APIRegistry(db *gorm.DB,service *accounts.Service)(*api.Registry,error){registry:=api.NewRegistry();auth:=api.Authenticator{Scheme:"Bearer",Authenticate:func(*http.Request)(*api.Identity,error){return nil,nil}};if service!=nil{auth=service.APIBearer()};if err:=registry.SetAuthenticators(auth);err!=nil{return nil,err};resource:=api.Resource[Record,RecordInput,RecordOutput]{DB:db,Scope:func(_ *http.Request,q *gorm.DB)*gorm.DB{return q},Projection:api.Projection[Record,RecordOutput]{Map:func(m Record)RecordOutput{return RecordOutput{m.ID,m.Name}}},Apply:func(m *Record,in RecordInput,partial bool)error{if !partial||in.Name!=""{m.Name=in.Name};return nil},Prefix:"/api/v1/",Name:"APP-records",Permission:"APP_record.view",Permissions:map[string]string{"create":"APP_record.add","put":"APP_record.change","patch":"APP_record.change","delete":"APP_record.delete"},ObjectPolicy:func(_ *http.Request,_ *Record,_ string)(bool,error){return true,nil},ObjectScope:func(_ *http.Request,q *gorm.DB)*gorm.DB{return q},List:api.ListOptions{Filters:map[string]string{"name":"name"},Ordering:map[string]string{"name":"name"},PageSize:20,MaxPageSize:100}};if err:=api.RegisterResource(registry,resource);err!=nil{return nil,err};return registry,nil}
`,
		"app_test.go": `package APP_test
import("testing";"github.com/cicadalabsmv/cicadel/pkg/apptest";"github.com/cicadalabsmv/cicadel/contrib/accounts";"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest";"MODULE/apps/APP";"MODULE/project")
func TestAPIRecord(t *testing.T){fixture:=apptest.NewDatabase(t);t.Setenv("DATABASE_URL",fixture.URL);t.Setenv("CICADEL_DEBUG","true");t.Setenv("CICADEL_SECURE_COOKIES","false");t.Setenv("CICADEL_ALLOWED_HOSTS","testserver");manager,close,err:=project.Build(t.Context());if err!=nil{t.Fatal(err)};t.Cleanup(close);if err:=manager.Run(t.Context(),[]string{"migrate"});err!=nil{t.Fatal(err)};apptest.FromManager(t,manager);service,err:=accounts.New(accounts.Options{DB:manager.DB,Cost:10});if err!=nil{t.Fatal(err)};user,err:=service.Create(t.Context(),"api@example.test","strong-password-123");if err!=nil{t.Fatal(err)};if err:=service.SyncPermissions(t.Context(),"APP",[]string{"APP_record"},nil);err!=nil{t.Fatal(err)};accountstest.Grant(t,service,user.ID,"APP_record.view","APP_record.add");token:=accountstest.ScopedToken(t,service,user.ID,"APP_record.view","APP_record.add");client:=apptest.NewClient(manager.App);session:=accountstest.SessionBearer(t,service,"api@example.test","strong-password-123");accountstest.CookieLogin(t,client,"api@example.test","strong-password-123");client.Request(t,"GET","/api/v1/APP-records/",nil,session).Status(t,200);res:=apptest.JSONRequest[APP.RecordOutput](t,client,"POST","/api/v1/APP-records/",APP.RecordInput{Name:"first"},token);res.Status(t,201);doc,err:=project.APIRegistry().OpenAPI(project.APIOptions());if err!=nil{t.Fatal(err)};res.OpenAPISchema(t,doc,"POST","/api/v1/APP-records/");if res.Value.Name!="first"{t.Fatal(res.Value)};items:=apptest.WalkPages[APP.RecordOutput](t,client,"/api/v1/APP-records/",token);if len(items)!=1{t.Fatal(items)}
// Unknown API paths, rejected path parameters and wrong methods answer in JSON.
client.Get(t,"/api/v1/missing").Status(t,404).HeaderContains(t,"Content-Type","application/json").JSON(t,"{\"code\":\"not_found\",\"message\":\"Not found\"}")
client.Request(t,"GET","/api/v1/APP-records/not-a-number/",nil,token).Status(t,404).JSON(t,"{\"code\":\"not_found\",\"message\":\"Not found\"}")
client.Delete(t,"/api/v1/openapi.json",nil).Status(t,405).Header(t,"Allow","GET, HEAD").JSON(t,"{\"code\":\"method_not_allowed\",\"message\":\"Method not allowed\"}")
client.Get(t,"/missing").Status(t,404).NotContains(t,"not_found")}
`,
	}
	for file, source := range files {
		source = strings.ReplaceAll(source, "MODULE/apps/APP", appPath)
		source = strings.ReplaceAll(strings.ReplaceAll(source, "MODULE", module), "APP", name)
		if file == "app.go" {
			source = strings.Replace(source, "apps/"+name+"/migrations", filepath.ToSlash(filepath.Join(rel, "migrations")), 1)
		}
		formatted, err := format.Source([]byte(source))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dest, file), formatted, 0644); err != nil {
			return err
		}
	}
	usesDeps := strings.Contains(string(appsSource), "InstalledAppsWithDeps(deps Deps)")
	var appInsert string
	if usesDeps {
		appInsert = name + "App, err := " + name + ".New(deps.DB, deps.Accounts)\nif err != nil {\n\treturn nil, err\n}\napps = append(apps, " + name + "App)\n// API_RESOURCE_APPS"
	} else {
		appInsert = "app,err:=" + name + ".New(db,service);if err!=nil{return nil,err};apps=append(apps,app)\n// API_RESOURCE_APPS"
		if !strings.Contains(string(appsSource), "services ...*accounts.Service") {
			appInsert = "var service *accounts.Service;if len(services)>0{service=services[0]};_ = service\n" + appInsert
		}
	}
	apiInsert := "if included,err:=" + name + ".APIRegistry(handle,nil);err!=nil{panic(err)}else if err:=registry.Include(included);err!=nil{panic(err)}\n// API_RESOURCE_REGISTRATIONS"
	appsUpdated := strings.Replace(string(appsSource), "// API_RESOURCE_APPS", appInsert, 1)
	if !usesDeps && !strings.Contains(appsUpdated, "services ...*accounts.Service") {
		appsUpdated = strings.Replace(appsUpdated, "func InstalledApps(db *gorm.DB)", "func InstalledApps(db *gorm.DB, services ...*accounts.Service)", 1)
		appsUpdated = strings.Replace(appsUpdated, "import (", "import (\n\"github.com/cicadalabsmv/cicadel/contrib/accounts\"", 1)
	}
	appsUpdated = addImport(appsUpdated, appPath)
	apiUpdated := strings.Replace(string(apiSource), "// API_RESOURCE_REGISTRATIONS", apiInsert, 1)
	apiUpdated = addImport(apiUpdated, appPath)
	for path, source := range map[string]string{appsPath: appsUpdated, apiPath: apiUpdated} {
		formatted, err := format.Source([]byte(source))
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, formatted, 0644); err != nil {
			return err
		}
	}
	if !usesDeps {
		applicationPath := filepath.Join(root, "project", "application.go")
		applicationSource, err := os.ReadFile(applicationPath)
		if err != nil {
			return err
		}
		applicationUpdated := string(applicationSource)
		if !strings.Contains(applicationUpdated, "InstalledApps(db, service)") {
			at := strings.LastIndex(applicationUpdated, "InstalledApps(db)")
			if at < 0 {
				return fmt.Errorf("runtime InstalledApps call missing")
			}
			applicationUpdated = applicationUpdated[:at] + "InstalledApps(db, service)" + applicationUpdated[at+len("InstalledApps(db)"):]
			formatted, err := format.Source([]byte(applicationUpdated))
			if err != nil {
				return err
			}
			if err := os.WriteFile(applicationPath, formatted, 0644); err != nil {
				return err
			}
		}
	}
	if info, statErr := os.Stat(workflows.DefaultOutDir(root)); statErr == nil && info.IsDir() {
		if _, err := workflows.Generate(workflows.GenerateOptions{Dir: root}); err != nil {
			return err
		}
	}
	return nil
}
