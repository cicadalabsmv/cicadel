package formsets

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGeneratedConsumer(t *testing.T) {
	if os.Getenv("CICADEL_TEST_DATABASE_URL") == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	module, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(t.TempDir(), "host")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "DATABASE_URL="+os.Getenv("CICADEL_TEST_DATABASE_URL"), "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	run(root, "run", "./cmd/cicadel", "startproject", host, "example.com/formsetconsumer")
	if err := os.WriteFile(filepath.Join(host, "project", "apps.go"), []byte(`package project
import("github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/formsets";"gorm.io/gorm")
func InstalledApps(*gorm.DB)([]cicadel.App,error){return []cicadel.App{formsets.App()},nil}
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "formsets_test.go"), []byte(consumerTest), 0600); err != nil {
		t.Fatal(err)
	}
	run(host, "mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+module, "-require=github.com/cicadalabsmv/cicadel/contrib/formsets@v0.0.0")
	run(host, "mod", "tidy")
	run(host, "test", "-race", "-run", "TestFormsetHTTP", ".")
}

const consumerTest = `package main
import(
 "context"
 "errors"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
 "example.com/formsetconsumer/project"
 "github.com/cicadalabsmv/cicadel/pkg/forms"
 model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
 "github.com/cicadalabsmv/cicadel/contrib/formsets"
 "gorm.io/gorm"
)
type Parent struct{ID,OwnerID int64}
func(Parent)TableName()string{return "consumer_set_parents"}
type Item struct{ID,ParentID int64;Title string}
func(Item)TableName()string{return "consumer_set_items"}
func TestFormsetHTTP(t *testing.T){
 ctx:=context.Background();manager,close,err:=project.Build(ctx);if err!=nil{t.Fatal(err)};defer close()
 if err:=manager.App.Start(ctx);err!=nil{t.Fatal(err)};defer manager.App.Close(ctx)
 found:=false;for _,app:=range manager.App.InstalledApps(){if app.Name=="formsets"{found=true}};if !found{t.Fatal("missing installable")}
 db:=manager.DB
 if err:=db.Exec("CREATE TABLE consumer_set_parents(id bigint PRIMARY KEY,owner_id bigint NOT NULL);CREATE TABLE consumer_set_items(id bigserial PRIMARY KEY,parent_id bigint NOT NULL REFERENCES consumer_set_parents(id),title text NOT NULL,UNIQUE(parent_id,title));INSERT INTO consumer_set_parents VALUES(1,7),(2,8);INSERT INTO consumer_set_items(parent_id,title) VALUES(1,'one'),(2,'foreign')").Error;err!=nil{t.Fatal(err)}
 defer db.Exec("DROP TABLE consumer_set_items,consumer_set_parents")
 set,err:=formsets.New[Item](db,formsets.Config[Item]{Model:model.Config[Item]{Fields:[]model.Field{{Name:"Title",Required:true}}},AllowDelete:true,MaxForms:3,MaxItems:3});if err!=nil{t.Fatal(err)}
 collection:=formsets.Inline[Parent,Item](int64(1),"ParentID",func(db *gorm.DB)*gorm.DB{return db.Where("owner_id = ?",7)})
 handler:=http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){r.Body=http.MaxBytesReader(w,r.Body,2048);posted,err:=forms.Parse(r);if err!=nil{http.Error(w,"Invalid form",400);return};_,err=set.Bind(posted.Values).Save(r.Context(),collection);if err!=nil{var fields *formsets.Errors;if errors.As(err,&fields){http.Error(w,"Invalid rows",422);return};http.Error(w,"Save failed",500);return};w.WriteHeader(204)})
 submit:=func(body string,want int){t.Helper();req:=httptest.NewRequest("POST","http://localhost/",strings.NewReader(body));req.Header.Set("Content-Type","application/x-www-form-urlencoded");rec:=httptest.NewRecorder();handler.ServeHTTP(rec,req);if rec.Code!=want{t.Fatalf("%d %s",rec.Code,rec.Body.String())}}
 submit("rows-TOTAL_FORMS=2&rows-0-id=1&rows-0-title=edited&rows-1-title=added&rows-1-parent_id=2",204)
 submit("rows-TOTAL_FORMS=2&rows-0-id=1&rows-0-DELETE=on&rows-1-title=added",422)
 submit("rows-TOTAL_FORMS=1&rows-0-id=2&rows-0-DELETE=on",422)
 var items []Item;if err:=db.Where("parent_id = ?",1).Order("id").Find(&items).Error;err!=nil{t.Fatal(err)};if len(items)!=2||items[0].Title!="edited"||items[1].Title!="added"{t.Fatalf("atomic save: %+v",items)}
 submit("rows-TOTAL_FORMS=1&rows-0-id=1&rows-0-DELETE=on",204)
 // Removing registration does not own or delete application rows.
 if err:=manager.App.Close(ctx);err!=nil{t.Fatal(err)}
 var n int64;if err:=db.Model(&Item{}).Count(&n).Error;err!=nil||n!=2{t.Fatalf("data retention: %d %v",n,err)}
}
`
