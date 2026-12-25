package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedAPIResourceConsumer(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "consumer")
	if err := Project(dest, "example.com/apiconsumer"); err != nil {
		t.Fatal(err)
	}
	cli := projectCLI(t)
	command := exec.CommandContext(t.Context(), cli, "startapp", "notes", "--api")
	command.Dir = dest
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("startapp --api: %v\n%s", err, out)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "localhost", "DATABASE_URL": ""})
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	edits := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, name := range []string{"accounts", "formsets", "migrations", "querygen"} {
		edits = append(edits, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+name+"="+filepath.Join(root, "contrib", name))
	}
	run(edits...)
	run("mod", "tidy")
	run("run", "manage.go", "makemigrations", "notes", "--name", "initial")
	run("test", "-timeout=5m", "./apps/notes", "-run", "TestAPIRecord")
	run("run", "manage.go", "openapi", "docs/openapi.json")
	run("run", "manage.go", "openapi", "docs/openapi.json", "--check")
	document, err := os.ReadFile(filepath.Join(dest, "docs", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(document), "/api/v1/notes-records/") {
		t.Fatal("resource missing from generated OpenAPI document")
	}
}
