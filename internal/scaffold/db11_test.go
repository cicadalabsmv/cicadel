package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestGeneratedProjectCustomField(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "db11project")
	if err := Project(dest, "example.com/db11project"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dest, "apps", "inventory"), "inventory"); err != nil {
		t.Fatal(err)
	}
	models := `package inventory
import("database/sql/driver";"fmt";"github.com/cicadalabsmv/cicadel")
type Code string
func(Code) GormDataType() string{return "inventory_code"}
func(c Code) Value()(driver.Value,error){if c==""{return nil,fmt.Errorf("empty code")};return string(c),nil}
func(c *Code) Scan(v any)error{switch x:=v.(type){case string:*c=Code(x);case []byte:*c=Code(x);default:return fmt.Errorf("invalid code %T",v)};return nil}
type Item struct{ID int64 ` + "`gorm:\"primaryKey\"`" + `; Code Code ` + "`gorm:\"not null\"`" + `}
func(Item) TableName()string{return "db11_generated_items"}
func Models()[]cicadel.Model{return []cicadel.Model{cicadel.ModelOf[Item]("item","db11_generated_items")}}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "inventory", "models.go"), []byte(models), 0644); err != nil {
		t.Fatal(err)
	}
	appsFile := filepath.Join(dest, "project", "apps.go")
	data, err := os.ReadFile(appsFile)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), `"gorm.io/gorm"`, `"gorm.io/gorm"; "example.com/db11project/apps/inventory"`, 1)
	updated = strings.Replace(updated, `formsets.App()`, `formsets.App(), inventory.New()`, 1)
	if err := os.WriteFile(appsFile, []byte(updated), 0644); err != nil {
		t.Fatal(err)
	}
	options := `package project
import("github.com/cicadalabsmv/cicadel/pkg/management";"github.com/cicadalabsmv/cicadel/contrib/migrations")
func MigrationOptions()map[string]management.ModelMigrationOptions{return map[string]management.ModelMigrationOptions{"inventory":{CustomTypes:map[string]migrations.CustomType{"inventory_code":{Name:"inventory_code",Version:1,SQL:"text"}}}}}
`
	if err := os.WriteFile(filepath.Join(dest, "project", "migrations.go"), []byte(options), 0644); err != nil {
		t.Fatal(err)
	}
	consumer := `package inventory
import("os";"testing";"github.com/cicadalabsmv/cicadel/pkg/database";"github.com/cicadalabsmv/cicadel/pkg/settings")
func TestCustomField(t *testing.T){s:=settings.Defaults();s.DatabaseURL=os.Getenv("DATABASE_URL");db,err:=database.Open(t.Context(),s);if err!=nil{t.Fatal(err)};pool,_:=db.DB();defer pool.Close();row:=Item{Code:"SKU-1"};if err:=db.Create(&row).Error;err!=nil{t.Fatal(err)};var got Item;if err:=db.Where("code = ?",Code("SKU-1")).First(&got).Error;err!=nil||got.Code!=row.Code{t.Fatal(got,err)}}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "inventory", "db11_test.go"), []byte(consumer), 0644); err != nil {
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
	run("test", "-timeout=5m", "./apps/inventory", "-run", "^TestCustomField$", "-count=1")
}
