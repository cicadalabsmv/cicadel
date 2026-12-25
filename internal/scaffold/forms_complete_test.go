package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGeneratedCompleteForms(t *testing.T) {
	parallelProject(t)
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	dest := filepath.Join(t.TempDir(), "host")
	if err := Project(dest, "example.com/completeforms"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, "forms_test.go"), completeFormsConsumer)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}, {"test", "-race", "-run", "TestCompleteForms", "."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": dsn, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
}

const completeFormsConsumer = `package main
import(
 "bytes"
 "context"
 "errors"
 "io"
 "mime/multipart"
 "net/http"
 "net/http/httptest"
 "os"
 "strings"
 "testing"
 "example.com/completeforms/project"
 "github.com/cicadalabsmv/cicadel/pkg/forms"
 model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
 "github.com/cicadalabsmv/cicadel/pkg/forms/upload"
 "github.com/cicadalabsmv/cicadel/pkg/storage"
 "github.com/cicadalabsmv/cicadel/pkg/ui"
 widget "github.com/cicadalabsmv/cicadel/pkg/ui/form"
 "gorm.io/gorm"
)
type Document struct{ID,Revision int64;Title,Attachment string}
func(Document)TableName()string{return "complete_form_documents"}
func TestCompleteForms(t *testing.T){
 ctx:=context.Background();manager,close,err:=project.Build(ctx);if err!=nil{t.Fatal(err)};defer close();db:=manager.DB
 if err:=db.Exec("CREATE TABLE complete_form_documents(id bigserial PRIMARY KEY,revision bigint NOT NULL,title text NOT NULL UNIQUE,attachment text NOT NULL);INSERT INTO complete_form_documents(revision,title,attachment)VALUES(1,'initial','old'),(1,'duplicate','')").Error;err!=nil{t.Fatal(err)};defer db.Exec("DROP TABLE complete_form_documents")
 dir:=t.TempDir();store,err:=storage.NewLocal(dir,2048);if err!=nil{t.Fatal(err)};defer store.Close();store.Put(ctx,"old",strings.NewReader("original"))
 definition,err:=forms.New([]forms.Field{forms.Text(forms.Options{Name:"title",Label:"Title",Required:true},forms.Length(1,100)),forms.Select(forms.Options{Name:"kind",Label:"Kind",Choices:[]forms.Choice{{Value:"document",Label:"Document"}}})});if err!=nil{t.Fatal(err)}
 var latest map[string]upload.Stored
 handler:=http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  var existing Document;if err:=db.First(&existing,1).Error;err!=nil{t.Fatal(err)}
  batch,err:=upload.Parse(w,r,upload.Config{MaxBytes:8192,Fields:[]upload.Field{{Name:"attachment",MaxBytes:1024,ExistingKey:existing.Attachment,AllowClear:true,MediaTypes:[]string{"text/plain"},Extensions:[]string{".txt"}}}});if err!=nil{http.Error(w,"Invalid upload",422);return};defer batch.Close()
  bound:=definition.Bind(batch.Values);if !bound.Valid(){for _,field:=range bound.Fields(){if err:=widget.Field.Call(widget.Bound(field,field.Name),ui.NoSlots{}).Render(ctx,w);err!=nil{t.Fatal(err)}};return}
  latest,err=batch.Save(r.Context(),store,func(files map[string]upload.Stored)error{
   f,err:=model.New[Document](db,model.Config[Document]{VersionField:"Revision",Fields:[]model.Field{{Name:"Title"}},BeforeSave:func(ctx context.Context,tx *gorm.DB,item *Document)error{item.Attachment=files["attachment"].Key;return nil}});if err!=nil{return err}
   _,err=f.Bind(batch.Values).Update(r.Context(),int64(1),func(tx *gorm.DB)*gorm.DB{return tx});return err
  })
  if errors.Is(err,model.ErrConflict){http.Error(w,"Reload before saving",409);return};if err!=nil{http.Error(w,"Save rejected",422);return};w.WriteHeader(204)
 })
 submit:=func(title,version,file string,want int){t.Helper();var body bytes.Buffer;mw:=multipart.NewWriter(&body);mw.WriteField("title",title);mw.WriteField("kind","document");mw.WriteField("_version",version);if file!=""{part,_:=mw.CreateFormFile("attachment","file.txt");io.WriteString(part,file)};mw.Close();r:=httptest.NewRequest("POST","/",&body);r.Header.Set("Content-Type",mw.FormDataContentType());w:=httptest.NewRecorder();handler.ServeHTTP(w,r);if w.Code!=want{t.Fatalf("HTTP %d: %s",w.Code,w.Body.String())}}
 submit("first","1","new content",204);saved:=latest["attachment"].Key
 if _,err:=store.Open(ctx,"old");!errors.Is(err,os.ErrNotExist){t.Fatal("old file remains")}
 submit("stale","1","stale file",409)
 submit("duplicate","2","bad save",422)
 entries,err:=os.ReadDir(dir);if err!=nil||len(entries)!=1||entries[0].Name()!=saved{t.Fatalf("orphaned upload: %v %v",entries,err)}
 var item Document;db.First(&item,1);if item.Title!="first"||item.Revision!=2||item.Attachment!=saved{t.Fatalf("failed save mutated record: %+v",item)}
}
`
