package querygen_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	querygen "github.com/cicadalabsmv/cicadel/contrib/querygen"
	"github.com/cicadalabsmv/cicadel/contrib/querygen/example/models"
)

func TestDB12GeneratedConsumer(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod := "module example.com/db12consumer\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel/contrib/querygen v0.0.0\nreplace github.com/cicadalabsmv/cicadel/contrib/querygen => " + filepath.Join(root, "contrib/querygen") + "\nreplace github.com/cicadalabsmv/cicadel => " + root + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	if err := querygen.Generate(querygen.Config{Models: []any{models.CompositeDocument{}}, OutputDirectory: filepath.Join(dir, "query")}); err != nil {
		t.Fatal(err)
	}
	source := `package consumer
import("os";"testing";"context";"example.com/db12consumer/query";"github.com/cicadalabsmv/cicadel/contrib/querygen/example/models";"gorm.io/driver/postgres";"gorm.io/gorm")
func TestComposite(t *testing.T){
 dsn:=os.Getenv("CICADEL_TEST_DATABASE_URL");if dsn==""{t.Fatal("PostgreSQL required")}
 db,e:=gorm.Open(postgres.Open(dsn),&gorm.Config{});if e!=nil{t.Fatal(e)};pool,_:=db.DB();defer pool.Close()
 tx:=db.Begin();if tx.Error!=nil{t.Fatal(tx.Error)};defer tx.Rollback()
 if e=tx.Exec("CREATE TEMP TABLE db12_query_documents(tenant bigint NOT NULL,number text NOT NULL,audit_reference_code text,title text,PRIMARY KEY(tenant,number)) ON COMMIT DROP").Error;e!=nil{t.Fatal(e)}
 q:=query.Use(tx);ctx:=context.Background();row:=models.CompositeDocument{Tenant:7,Number:"A",AuditFields:models.AuditFields{Code:"ref"},Title:"original"}
 if e=q.CompositeDocument.WithContext(ctx).Create(&row);e!=nil{t.Fatal(e)}
 got,e:=q.CompositeDocument.WithContext(ctx).Where(q.CompositeDocument.Tenant.Eq(7),q.CompositeDocument.Number.Eq("A"),q.CompositeDocument.AuditFieldsCode.Eq("ref")).First();if e!=nil||got.Title!="original"{t.Fatal(got,e)}
 if _,e=q.CompositeDocument.WithContext(ctx).Where(q.CompositeDocument.Tenant.Eq(7),q.CompositeDocument.Number.Eq("A")).Update(q.CompositeDocument.Title,"changed");e!=nil{t.Fatal(e)}
 got,e=q.CompositeDocument.WithContext(ctx).Where(q.CompositeDocument.Tenant.Eq(7),q.CompositeDocument.Number.Eq("A")).First();if e!=nil||got.Title!="changed"{t.Fatal(got,e)}
}
`
	if err := os.WriteFile(filepath.Join(dir, "consumer_test.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"mod", "tidy"}, {"test", "-timeout=5m", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			generated, _ := os.ReadFile(filepath.Join(dir, "query", "db12_query_documents.gen.go"))
			t.Fatalf("consumer %v: %v\n%s\n%s", args, err, out, generated)
		}
	}
}
