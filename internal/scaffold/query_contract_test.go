package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestGeneratedProjectNativeQueries(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "db02project")
	if err := Project(dest, "example.com/db02project"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dest, "apps", "db02"), "db02"); err != nil {
		t.Fatal(err)
	}
	models := `package db02
import "github.com/cicadalabsmv/cicadel"
type Author struct { ID int64 ` + "`gorm:\"primaryKey\"`" + `; Name string ` + "`gorm:\"not null\"`" + ` }
func (Author) TableName() string { return "db02_generated_authors" }
type Book struct { ID int64 ` + "`gorm:\"primaryKey\"`" + `; AuthorID int64 ` + "`gorm:\"index\"`" + `; Author Author ` + "`gorm:\"foreignKey:AuthorID\"`" + `; Price int64 }
func (Book) TableName() string { return "db02_generated_books" }
func Models() []cicadel.Model { return []cicadel.Model{cicadel.ModelOf[Author]("author","db02_generated_authors"),cicadel.ModelOf[Book]("book","db02_generated_books")} }
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "db02", "models.go"), []byte(models), 0644); err != nil {
		t.Fatal(err)
	}
	appsFile := filepath.Join(dest, "project", "apps.go")
	data, err := os.ReadFile(appsFile)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), `"gorm.io/gorm"`, `"gorm.io/gorm"; "example.com/db02project/apps/db02"`, 1)
	updated = strings.Replace(updated, `formsets.App()`, `formsets.App(), db02.New()`, 1)
	if err := os.WriteFile(appsFile, []byte(updated), 0644); err != nil {
		t.Fatal(err)
	}
	consumerTest := `package db02
import("os";"testing";"context";"errors";"github.com/cicadalabsmv/cicadel/pkg/database";"github.com/cicadalabsmv/cicadel/pkg/settings";"gorm.io/gorm")
func TestNativeQueries(t *testing.T){
 s:=settings.Defaults();s.DatabaseURL=os.Getenv("DATABASE_URL");db,err:=database.Open(t.Context(),s);if err!=nil{t.Fatal(err)};pool,_:=db.DB();defer pool.Close()
 a:=Author{Name:"Ada"};if err:=db.Create(&a).Error;err!=nil{t.Fatal(err)}
 books:=[]Book{{AuthorID:a.ID,Price:10},{AuthorID:a.ID,Price:20}};if err:=db.CreateInBatches(&books,1).Error;err!=nil{t.Fatal(err)}
 var rows []Book;if err:=db.WithContext(t.Context()).Where("author_id = ?",a.ID).Order("id").Limit(1).Offset(1).Preload("Author").Find(&rows).Error;err!=nil||len(rows)!=1||rows[0].Price!=20||rows[0].Author.Name!="Ada"{t.Fatalf("page/preload: %+v %v",rows,err)}
 var total int64;if err:=db.Model(&Book{}).Select("SUM(price)").Scan(&total).Error;err!=nil||total!=30{t.Fatalf("aggregate %d %v",total,err)}
 result:=db.Model(&Book{}).Where("author_id = ?",a.ID).Update("price",gorm.Expr("price + ?",1));if result.Error!=nil||result.RowsAffected!=2{t.Fatalf("bulk %+v",result)}
 cancelled,cancel:=context.WithCancel(t.Context());cancel();if err:=db.WithContext(cancelled).Find(&rows).Error;!errors.Is(err,context.Canceled){t.Fatalf("cancel: %v",err)}
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "db02", "query_test.go"), []byte(consumerTest), 0644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = append(os.Environ(), "GOWORK=off", "DATABASE_URL="+fixture.URL, "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	run("mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"))
	run("mod", "tidy")
	run("run", "manage.go", "makemigrations", "db02", "--name", "initial")
	run("run", "manage.go", "migrate")
	run("test", "./apps/db02", "-run", "^TestNativeQueries$", "-count=1")
}
