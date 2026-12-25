package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestDB12GeneratedProject(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "db12project")
	if err := Project(dest, "example.com/db12project"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dest, "apps", "inventory"), "inventory"); err != nil {
		t.Fatal(err)
	}
	models := `package inventory
import "github.com/cicadalabsmv/cicadel"
type Parent struct{ID int64 ` + "`gorm:\"primaryKey;autoIncrement:false\"`" + `;Name string}
func(Parent)TableName()string{return "db12_generated_parent"}
type Child struct{ParentID int64 ` + "`gorm:\"primaryKey;autoIncrement:false\"`" + `;Parent Parent ` + "`gorm:\"foreignKey:ParentID;references:ID;constraint:OnDelete:CASCADE\"`" + `;Detail string}
func(Child)TableName()string{return "db12_generated_child"}
type Proxy struct{ID int64 ` + "`gorm:\"primaryKey\"`" + `;Name string}
func(Proxy)TableName()string{return "db12_generated_parent"}
func(p Proxy)Label()string{return "proxy:"+p.Name}
func Models()[]cicadel.Model{return []cicadel.Model{cicadel.ModelOf[Parent]("parent","db12_generated_parent"),cicadel.ModelOf[Child]("child","db12_generated_child")}}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "inventory", "models.go"), []byte(models), 0644); err != nil {
		t.Fatal(err)
	}
	appsFile := filepath.Join(dest, "project", "apps.go")
	data, err := os.ReadFile(appsFile)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), `"gorm.io/gorm"`, `"gorm.io/gorm"; "example.com/db12project/apps/inventory"`, 1)
	updated = strings.Replace(updated, `formsets.App()`, `formsets.App(), inventory.New()`, 1)
	if err := os.WriteFile(appsFile, []byte(updated), 0644); err != nil {
		t.Fatal(err)
	}
	consumer := `package inventory
import("os";"testing";"github.com/cicadalabsmv/cicadel/pkg/database";"github.com/cicadalabsmv/cicadel/pkg/settings";"gorm.io/gorm")
func TestSharedAndProxy(t *testing.T){s:=settings.Defaults();s.DatabaseURL=os.Getenv("DATABASE_URL");db,e:=database.Open(t.Context(),s);if e!=nil{t.Fatal(e)};pool,_:=db.DB();defer pool.Close()
e=db.Transaction(func(tx *gorm.DB)error{if e:=tx.Create(&Parent{ID:41,Name:"first"}).Error;e!=nil{return e};return tx.Create(&Child{ParentID:41,Detail:"detail"}).Error});if e!=nil{t.Fatal(e)}
var child Child;if e=db.Preload("Parent").First(&child,"parent_id = ?",41).Error;e!=nil||child.Parent.Name!="first"{t.Fatal(child,e)}
var proxy Proxy;if e=db.Where("name = ?","first").First(&proxy).Error;e!=nil||proxy.Label()!="proxy:first"{t.Fatal(proxy,e)}
if e=db.Model(&proxy).Update("name","second").Error;e!=nil{t.Fatal(e)}
var parent Parent;if e=db.First(&parent,41).Error;e!=nil||parent.Name!="second"{t.Fatal(parent,e)}
if e=db.Delete(&parent).Error;e!=nil{t.Fatal(e)};var n int64;if e=db.Model(&Child{}).Count(&n).Error;e!=nil||n!=0{t.Fatal(n,e)}
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "inventory", "db12_test.go"), []byte(consumer), 0644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = append(os.Environ(), "GOWORK=off", "DATABASE_URL="+fixture.URL, "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	run("mod", "edit", "-replace=github.com/cicadalabsmv/cicadel="+root, "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"))
	run("mod", "tidy")
	run("run", "manage.go", "makemigrations", "inventory", "--name", "initial")
	run("run", "manage.go", "makemigrations", "inventory", "--check")
	run("run", "manage.go", "migrate")
	run("test", "-timeout=5m", "./apps/inventory", "-run", "^TestSharedAndProxy$", "-count=1")
}
