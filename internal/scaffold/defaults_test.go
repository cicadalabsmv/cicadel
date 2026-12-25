package scaffold

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestDefaultRecordedMigrationWorkflow(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "app")
	if err := Project(dest, "example.com/defaults"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dest, "domain/notes"), "notes"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, "project/apps.go"), `package project
import("github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/formsets";"gorm.io/gorm";"example.com/defaults/domain/notes")
func InstalledApps(*gorm.DB)([]cicadel.App,error){return []cicadel.App{formsets.App(),notes.New()},nil}
`)
	model := `package notes
import "github.com/cicadalabsmv/cicadel"
type Note struct { ID int64; Title string }
func (Note) TableName()string{return "default_notes"}
func Models()[]cicadel.Model{return []cicadel.Model{cicadel.ModelOf[Note]("note","default_notes")}}
`
	writeFile(t, filepath.Join(dest, "domain/notes/models.go"), model)
	dsn := "postgres://offline@127.0.0.1:1/unavailable?sslmode=disable"
	run := func(wantFailure bool, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": dsn, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantFailure {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return string(out)
	}
	args := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		args = append(args, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(false, "go", args...)
	run(false, "go", "mod", "tidy")
	manage := buildManage(t, dest)
	run(false, manage, "migrate", "--help")
	run(false, manage, "makemigrations", "notes", "--name", "initial")
	manage = buildManage(t, dest)
	run(false, manage, "makemigrations", "notes", "--check")
	run(false, manage, "generatequeries")
	run(false, "go", "test", "-timeout=5m", "./query")
	dsn = fixture.URL
	run(false, manage, "migrate", "plan")
	run(false, manage, "migrate")
	run(false, manage, "migrate", "verify")
	// Additive schema change must be detected offline, applied and reversible
	// through the same management command, while the first-party history stays put.
	writeFile(t, filepath.Join(dest, "domain/notes/models.go"), strings.Replace(model, "Title string", "Title string; Published bool", 1))
	dsn = "postgres://offline@127.0.0.1:1/unavailable?sslmode=disable"
	manage = buildManage(t, dest)
	run(true, manage, "makemigrations", "notes", "--check")
	run(false, manage, "makemigrations", "notes", "--name", "published")
	manage = buildManage(t, dest)
	preview := run(false, manage, "sqlmigrate", "notes", "published")
	if !strings.Contains(preview, "published") || !strings.Contains(preview, "ALTER TABLE") {
		t.Fatal(preview)
	}
	dsn = fixture.URL
	plan := run(false, manage, "migrate", "plan", "notes", "published")
	if !strings.Contains(plan, "notes:2 up") || strings.Contains(plan, "accounts:") {
		t.Fatal(plan)
	}
	run(false, manage, "migrate", "notes", "published")
	run(false, manage, "migrate", "verify")
	status := run(false, manage, "showmigrations")
	if !strings.Contains(status, "accounts") || !strings.Contains(status, "published.sql applied") {
		t.Fatal(status)
	}
	if scoped := run(false, manage, "showmigrations", "notes"); strings.Contains(scoped, "accounts") || !strings.Contains(scoped, "published.sql applied") {
		t.Fatal(scoped)
	}
	downSQL := run(false, manage, "sqlmigrate", "notes", "published", "--down")
	if !strings.Contains(downSQL, "DROP COLUMN") {
		t.Fatal(downSQL)
	}
	run(true, manage, "migrate", "apply", "--target", "notes=1")
	run(false, manage, "migrate", "notes", "initial", "--allow-data-loss")
	run(false, manage, "migrate", "verify")
	run(false, manage, "migrate")
	run(false, "go", "test", "-timeout=5m", "./query")
	// Data SQL is authored against the recorded schema and loaded by the same
	// generated manage.go path without constructing current Go model structs.
	writeFile(t, filepath.Join(dest, "seed.up.sql"), "INSERT INTO default_notes(id,title,published) VALUES(92001,'historical',false);")
	writeFile(t, filepath.Join(dest, "seed.down.sql"), "DELETE FROM default_notes WHERE id=92001;")
	dsn = "postgres://offline@127.0.0.1:1/unavailable?sslmode=disable"
	run(false, manage, "makemigrations", "notes", "--name", "seed", "--data-up-file", "seed.up.sql", "--data-down-file", "seed.down.sql")
	manage = buildManage(t, dest)
	if sql := run(false, manage, "sqlmigrate", "notes", "seed"); !strings.Contains(sql, "INSERT INTO default_notes") {
		t.Fatal(sql)
	}
	dsn = fixture.URL
	run(false, manage, "migrate", "notes", "seed")
	run(false, manage, "migrate", "verify")
	run(false, manage, "migrate", "notes", "published", "--allow-data-loss")
	run(false, manage, "migrate", "notes", "seed")
}
