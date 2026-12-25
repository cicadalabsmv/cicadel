package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

// A new consumer must be able to record and apply relation SQL through the
// standard management commands, then use GORM against that schema.
func TestGeneratedProjectModelContract(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "db01project")
	if err := Project(dest, "example.com/db01project"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dest, "apps", "db01"), "db01"); err != nil {
		t.Fatal(err)
	}
	models := `package db01
import "github.com/cicadalabsmv/cicadel"
type Parent struct { ID int64 ` + "`gorm:\"primaryKey\"`" + `; Name string ` + "`gorm:\"not null;uniqueIndex\"`" + ` }
func (Parent) TableName() string { return "db01_generated_parents" }
type Child struct { ID int64 ` + "`gorm:\"primaryKey\"`" + `; ParentID *int64 ` + "`gorm:\"index\"`" + `; Parent *Parent ` + "`gorm:\"foreignKey:ParentID;constraint:OnDelete:SET NULL\"`" + `; Name string }
func (Child) TableName() string { return "db01_generated_children" }
func Models() []cicadel.Model { return []cicadel.Model{cicadel.ModelOf[Parent]("parent","db01_generated_parents"),cicadel.ModelOf[Child]("child","db01_generated_children")} }
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "db01", "models.go"), []byte(models), 0o644); err != nil {
		t.Fatal(err)
	}
	appsFile := filepath.Join(dest, "project", "apps.go")
	data, err := os.ReadFile(appsFile)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), `"gorm.io/gorm"`, `"gorm.io/gorm"; "example.com/db01project/apps/db01"`, 1)
	updated = strings.Replace(updated, `formsets.App()`, `formsets.App(), db01.New()`, 1)
	if err := os.WriteFile(appsFile, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	consumerTest := `package db01
import("os"; "testing"; "github.com/cicadalabsmv/cicadel/pkg/database"; "github.com/cicadalabsmv/cicadel/pkg/settings")
func TestRecordedRuntime(t *testing.T) {
 s:=settings.Defaults(); s.DatabaseURL=os.Getenv("DATABASE_URL"); db,err:=database.Open(t.Context(),s); if err!=nil{t.Fatal(err)}; pool,_:=db.DB(); defer pool.Close()
 p:=Parent{Name:"parent"}; if err:=db.Create(&p).Error;err!=nil{t.Fatal(err)}
 c:=Child{ParentID:&p.ID,Name:"child"};if err:=db.Create(&c).Error;err!=nil{t.Fatal(err)}
 var loaded Child; if err:=db.Preload("Parent").First(&loaded,c.ID).Error;err!=nil||loaded.Parent==nil||loaded.Parent.Name!="parent"{t.Fatalf("preload: %+v %v",loaded,err)}
 if err:=db.Delete(&p).Error;err!=nil{t.Fatal(err)}
 loaded=Child{};if err:=db.First(&loaded,c.ID).Error;err!=nil||loaded.ParentID!=nil{t.Fatalf("SET NULL: %+v %v",loaded,err)}
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "db01", "contract_test.go"), []byte(consumerTest), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = append(os.Environ(), "GOWORK=off", "DATABASE_URL="+fixture.URL, "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"))
	run("mod", "tidy")
	run("run", "manage.go", "makemigrations", "db01", "--name", "initial")
	files, err := filepath.Glob(filepath.Join(dest, "apps", "db01", "migrations", "*_initial.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("generated history: %v, %v", files, err)
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`CREATE TABLE "db01_generated_parents"`, `CREATE TABLE "db01_generated_children"`, `ON DELETE SET NULL`, `CREATE INDEX`, `CREATE UNIQUE INDEX`} {
		if !strings.Contains(string(sql), fragment) {
			t.Fatalf("generated SQL missing %q:\n%s", fragment, sql)
		}
	}
	run("run", "manage.go", "migrate")
	run("test", "./apps/db01", "-run", "^TestRecordedRuntime$", "-count=1")
}
