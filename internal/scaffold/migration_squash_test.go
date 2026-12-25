package scaffold

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
)

func TestGeneratedProjectAndPackageSquashUpgrade(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "app")
	if err := Project(dest, "example.com/mig05"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dest, "domain", "notes"), "notes"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dest, "project", "apps.go"), `package project
import("github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/formsets";"gorm.io/gorm";"example.com/mig05/domain/notes")
func InstalledApps(*gorm.DB)([]cicadel.App,error){return []cicadel.App{formsets.App(),notes.New()},nil}
`)
	accountDir := filepath.Join(dest, "account_history")
	if err := os.MkdirAll(accountDir, 0755); err != nil {
		t.Fatal(err)
	}
	original := accounts.Descriptor()
	entries, err := fs.ReadDir(original.Migrations, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := fs.ReadFile(original.Migrations, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(accountDir, entry.Name()), string(data))
	}
	application := filepath.Join(dest, "project", "application.go")
	data, err := os.ReadFile(application)
	if err != nil {
		t.Fatal(err)
	}
	patched := strings.ReplaceAll(string(data), "descriptor := accounts.Descriptor()", `descriptor := accounts.Descriptor(); if os.Getenv("MIG05_SQUASHED_ACCOUNTS")!="" { descriptor.Migrations=os.DirFS("account_history") }`)
	if patched == string(data) {
		t.Fatal("generated accounts descriptor missing")
	}
	writeFile(t, application, patched)
	localDir := filepath.Join(dest, "domain", "notes", "migrations")
	run := func(dsn string, squashed bool, program string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir = dest
		value := ""
		if squashed {
			value = "1"
		}
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": dsn, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "MIG05_SQUASHED_ACCOUNTS": value})
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", program, args, err, output)
		}
	}
	args := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, module := range []string{"accounts", "formsets", "migrations", "querygen"} {
		args = append(args, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+module+"="+filepath.Join(root, "contrib", module))
	}
	run("", false, "go", args...)
	run("", false, "go", "mod", "tidy")
	manage := buildManage(t, dest)
	for _, name := range []string{"one", "two"} {
		run("", false, manage, "makemigrations", "notes", "--empty", "--name", name)
		manage = buildManage(t, dest)
	}
	for _, prefix := range []int64{0, 2, 4} {
		fixture := postgres.New(t)
		if prefix > 0 {
			run(fixture.URL, false, manage, "migrate", "accounts", map[int64]string{2: "2", 4: "4"}[prefix])
			run(fixture.URL, false, manage, "migrate", "notes", "1")
		}
		if prefix == 0 {
			if _, err := migrations.Squash([]migrations.Definition{{Name: "accounts", Directory: accountDir}}, "accounts", 4, "package"); err != nil {
				t.Fatal(err)
			}
			if _, err := migrations.Squash([]migrations.Definition{{Name: "notes", Directory: localDir}}, "notes", 2, "project"); err != nil {
				t.Fatal(err)
			}
			manage = buildManage(t, dest)
		}
		run(fixture.URL, true, manage, "migrate")
		run(fixture.URL, true, manage, "migrate", "verify")
	}
}
