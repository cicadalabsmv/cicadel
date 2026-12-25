package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Verify the public contract from a freshly generated consumer, not only from
// package-internal tests. This does not alter the testing framework or migrations.
func TestGeneratedModelFormWorkflow(t *testing.T) {
	parallelProject(t)
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	dest := filepath.Join(t.TempDir(), "consumer")
	if err := Project(dest, "example.com/formconsumer"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "model_form_test.go"), []byte(modelFormConsumerTest), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}, {"test", "-race", "-run", "TestModelFormHTTP", "."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": dsn, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

const modelFormConsumerTest = `package main
import (
 "context"
 "errors"
 "net/http"
 "net/http/httptest"
 "strings"
 "testing"
 "example.com/formconsumer/project"
 "github.com/cicadalabsmv/cicadel/pkg/forms"
 modelform "github.com/cicadalabsmv/cicadel/pkg/forms/model"
 "gorm.io/gorm"
)
type Entry struct { ID int64; OwnerID int64; Title string; Count int }
func (Entry) TableName() string { return "generated_form_entries" }
func TestModelFormHTTP(t *testing.T) {
 manager,close,err:=project.Build(context.Background());if err!=nil{t.Fatal(err)};defer close()
 db:=manager.DB;if db==nil{t.Fatal("database unavailable")}
 if err:=db.Exec("CREATE TABLE generated_form_entries(id bigserial PRIMARY KEY, owner_id bigint NOT NULL, title text NOT NULL UNIQUE, count bigint NOT NULL)").Error;err!=nil{t.Fatal(err)}
 defer db.Exec("DROP TABLE generated_form_entries")
 form,err:=modelform.New[Entry](db,modelform.Config[Entry]{Fields:[]modelform.Field{{Name:"Title",Required:true},{Name:"Count"}}});if err!=nil{t.Fatal(err)}
 var id int64
 handler:=http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  r.Body=http.MaxBytesReader(w,r.Body,1024)
  posted,err:=forms.Parse(r);if err!=nil{http.Error(w,"Invalid form",400);return}
  bound:=form.Bind(posted.Values)
  var saved *Entry
  if r.Method==http.MethodPost{saved,err=bound.Create(r.Context(),Entry{OwnerID:7})}else{saved,err=bound.Update(r.Context(),id,func(tx *gorm.DB)*gorm.DB{return tx.Where("owner_id = ?",7)})}
  if err!=nil{var validation modelform.Errors;if errors.As(err,&validation){http.Error(w,"Invalid fields",422);return};http.Error(w,"Save failed",500);return}
  id=saved.ID;w.WriteHeader(204)
 })
 submit:=func(method,body string,want int){t.Helper();req:=httptest.NewRequest(method,"http://localhost/?owner_id=99&title=query",strings.NewReader(body));req.Header.Set("Content-Type","application/x-www-form-urlencoded");rec:=httptest.NewRecorder();handler.ServeHTTP(rec,req);if rec.Code!=want{t.Fatalf("HTTP %d: %s",rec.Code,rec.Body.String())}}
 submit("POST","title=First&count=3&owner_id=99",204)
 submit("POST","title=First&count=3",422)
 submit("PUT","title=Changed&count=0&owner_id=99",204)
 submit("PUT","title=bad&title=duplicate&count=1",422)
 var row Entry;if err:=db.First(&row,id).Error;err!=nil{t.Fatal(err)}
 if row.Title!="Changed"||row.Count!=0||row.OwnerID!=7{t.Fatalf("unsafe binding: %+v",row)}
}
`
