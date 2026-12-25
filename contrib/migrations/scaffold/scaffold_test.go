package scaffold

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeparateConsumerInstallationDiscoveryGenerationAndApplication(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off", "DATABASE_URL=postgres://offline:offline@127.0.0.1:1/no_database")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("consumer go %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	write("go.mod", "module example.com/migrationconsumer\n\ngo 1.26.12\n\nreplace github.com/cicadalabsmv/cicadel => "+root+"\nreplace github.com/cicadalabsmv/cicadel/contrib/migrations => "+filepath.Join(root, "contrib/migrations")+"\nreplace github.com/cicadalabsmv/cicadel/contrib/querygen => "+filepath.Join(root, "contrib/querygen")+"\n")
	write("apps/demo/models.go", "package demo\n//cicadel:model\ntype Account struct {ID int64; Name string}\ntype Helper struct {ID int64}\n")
	write("apps/demo/models/note.go", "package models\nimport \"example.com/migrationconsumer/apps/demo\"\n//cicadel:model\ntype Note struct {ID int64; Body *string; AccountID *int64; Account *demo.Account}\n")
	// The replace directives point every version at this checkout. Request the
	// version the framework itself requires so Go never sees a downgrade.
	version := requiredVersion(t, filepath.Join(root, "go.mod"), "github.com/cicadalabsmv/cicadel/contrib/migrations")
	run("get", "github.com/cicadalabsmv/cicadel/contrib/migrations@"+version)
	run("get", "-tool", "github.com/cicadalabsmv/cicadel/contrib/migrations/cmd/cicadel-models@"+version, "github.com/cicadalabsmv/cicadel/contrib/migrations/cmd/cicadel-migrations-init@"+version, "github.com/cicadalabsmv/cicadel/contrib/migrations/cmd/cicadel-migrate@"+version)
	config := Config{Directory: dir, Apps: []App{{Name: "demo", Package: "./apps/demo"}}}
	if err := Create(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if err := Create(context.Background(), config); err == nil {
		t.Fatal("overwrote existing entrypoint")
	}
	run("mod", "tidy")
	run("run", "./cmd/migrations", "demo", "--name", "initial")
	if output := run("run", "./cmd/migrations", "demo", "--check"); !strings.Contains(output, "No model changes") {
		t.Fatal(output)
	}
	run("tool", "cicadel-models", "--package", "models", "--check", "--out", "internal/migrationmodels/demo/models.gen.go", "./apps/demo", "./apps/demo/models")
	write("apps/demo/models/note.go", "package models\nimport \"example.com/migrationconsumer/apps/demo\"\n//cicadel:model\ntype Note struct {ID int64; Text string `gorm:\"not null\"`; AccountID *int64; Account *demo.Account}\n")
	write("changes.json", `[{"kind":"rename_column","table":"notes","name":"body","to":"text"},{"kind":"alter_column","table":"notes","name":"text","column":{"name":"text","type":"text","not_null":true},"backfill":"'filled'","reason":"fill existing null notes"}]`)
	run("run", "./cmd/migrations", "demo", "--name", "rename_backfill", "--changes", "changes.json")
	run("run", "./cmd/migrations", "demo", "--check")
	// An implicit many-to-many relation records its join table.
	write("apps/demo/models/tag.go", "package models\n//cicadel:model\ntype Tag struct {ID int64; Name string; Notes []Note `gorm:\"many2many:note_tags;constraint:OnDelete:CASCADE\"`}\n")
	run("tool", "cicadel-models", "--package", "models", "--out", "internal/migrationmodels/demo/models.gen.go", "./apps/demo", "./apps/demo/models")
	if output := run("run", "./cmd/migrations", "demo", "--name", "tags"); !strings.Contains(output, "00003_tags.sql") {
		t.Fatal(output)
	}
	run("run", "./cmd/migrations", "demo", "--check")
	write("consumer_test.go", `package consumer
import(
 "context"
 "database/sql"
 "embed"
 "io/fs"
 "os"
 "testing"
 migrations "github.com/cicadalabsmv/cicadel/contrib/migrations"
 _ "github.com/jackc/pgx/v5/stdlib"
)
//go:embed all:apps/demo/migrations
var embedded embed.FS
func TestGeneratedHistory(t *testing.T){
 dsn:=os.Getenv("CICADEL_TEST_DATABASE_URL");if dsn==""{t.Skip("requires disposable PostgreSQL database")}
 db,err:=sql.Open("pgx",dsn);if err!=nil{t.Fatal(err)};defer db.Close();db.SetMaxOpenConns(1)
 if _,err:=db.Exec("DROP SCHEMA IF EXISTS ym_external_consumer CASCADE; CREATE SCHEMA ym_external_consumer; SET search_path TO ym_external_consumer");err!=nil{t.Fatal(err)}
 defer db.Exec("SET search_path TO public; DROP SCHEMA ym_external_consumer CASCADE")
 source,err:=fs.Sub(embedded,"apps/demo/migrations");if err!=nil{t.Fatal(err)}
 c,err:=migrations.Load(migrations.Definition{Name:"demo",Source:source});if err!=nil{t.Fatal(err)}
 r:=migrations.Runner{DB:db,Catalog:c};if err:=r.Apply(context.Background(),migrations.ApplyOptions{Targets:map[string]int64{"demo":1}});err!=nil{t.Fatal(err)}
 status,err:=r.Status(context.Background());if err!=nil||len(status)!=3||!status[0].Applied||status[1].Applied{t.Fatal(status,err)}
 if _,err:=db.Exec("INSERT INTO notes(body) VALUES('consumer')");err!=nil{t.Fatal(err)}
 if _,err:=db.Exec("INSERT INTO notes(body) VALUES(NULL)");err!=nil{t.Fatal(err)}
 if err:=r.Apply(context.Background(),migrations.ApplyOptions{});err!=nil{t.Fatal(err)}
 var count int
 if err:=db.QueryRow("SELECT count(*) FROM notes WHERE text IN ('consumer','filled')").Scan(&count);err!=nil||count!=2{t.Fatal(count,err)}
 if _,err:=db.Exec("INSERT INTO tags(name) VALUES('go'); INSERT INTO note_tags(tag_id,note_id) SELECT 1,id FROM notes");err!=nil{t.Fatal(err)}
 if _,err:=db.Exec("INSERT INTO note_tags(tag_id,note_id) VALUES(1,999)");err==nil{t.Fatal("join row accepted an unknown note")}
 if _,err:=db.Exec("DELETE FROM tags");err!=nil{t.Fatal(err)}
 if err:=db.QueryRow("SELECT count(*) FROM note_tags").Scan(&count);err!=nil||count!=0{t.Fatal(count,err)}
 if err:=r.Verify(context.Background());err!=nil{t.Fatal(err)}
 status,err=r.Status(context.Background());if err!=nil||len(status)!=3||!status[0].Applied||!status[1].Applied||!status[2].Applied{t.Fatal(status,err)}
 // Removing package registration does not execute Down or remove its data.
 if _,err:=migrations.Load();err!=nil{t.Fatal(err)}
 if err:=db.QueryRow("SELECT count(*) FROM notes").Scan(&count);err!=nil||count!=2{t.Fatal(count,err)}
}
`)
	run("mod", "tidy")
	run("test", "-race", "./...")
}

// requiredVersion reads the version of module required by the go.mod at path.
func requiredVersion(t *testing.T, path, module string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == module {
			return fields[1]
		}
	}
	t.Fatalf("%s does not require %s", path, module)
	return ""
}
