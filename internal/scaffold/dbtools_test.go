package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestGeneratedProjectDBShellInspectDBAndModels(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	ctx := t.Context()

	// Seed a legacy table in an unmigrated database to verify inspectdb and dbshell
	// work before any Cicadel migrations have run.
	if err := fixture.DB.WithContext(ctx).Exec(`
		CREATE TABLE legacy_widgets (
			id BIGSERIAL PRIMARY KEY,
			sku VARCHAR(64) NOT NULL UNIQUE,
			price NUMERIC(10,2) NOT NULL DEFAULT 0,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "legacyapp")
	if err := Project(dest, "example.com/legacyapp"); err != nil {
		t.Fatal(err)
	}
	dsn := fixture.URL
	run := func(wantFailure bool, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{
			"GOWORK":                 "off",
			"DATABASE_URL":           dsn,
			"CICADEL_DEBUG":          "true",
			"CICADEL_SECURE_COOKIES": "false",
		})
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantFailure {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return string(out)
	}
	modArgs := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		modArgs = append(modArgs, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(false, "go", modArgs...)
	run(false, "go", "mod", "tidy")
	manage := buildManage(t, dest)

	// Help documents the new database commands.
	helpOut := run(false, manage, "help")
	for _, cmdName := range []string{"dbshell", "inspectdb", "models"} {
		if !strings.Contains(helpOut, cmdName+"\n") {
			t.Fatalf("help missing %s:\n%s", cmdName, helpOut)
		}
	}

	// inspectdb works on the unmigrated database and emits compilable Go models.
	outPath := filepath.Join(dest, "apps", "legacy", "models.go")
	run(false, manage, "inspectdb", "--package", "legacy", "--registry", "--output", outPath, "legacy_widgets")
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "type LegacyWidget struct") || !strings.Contains(string(data), "fields.Decimal") {
		t.Fatalf("unexpected generated legacy models:\n%s", data)
	}
	// Compile the generated models package inside the generated project!
	run(false, "go", "build", "./apps/legacy")

	// models works offline (with an unreachable DSN) and live (before/after migrate).
	dsn = "postgres://offline@127.0.0.1:1/unavailable?sslmode=disable"
	offlineModels := run(false, manage, "models")
	if !strings.Contains(offlineModels, "No models registered.") {
		t.Fatalf("unexpected offline models output: %s", offlineModels)
	}

	dsn = fixture.URL
	if _, err := exec.LookPath("psql"); err == nil {
		dry := run(false, manage, "dbshell", "--dry-run")
		if !strings.Contains(dry, "database="+fixture.Name) {
			t.Fatalf("unexpected dbshell --dry-run output: %s", dry)
		}
		res := run(false, manage, "dbshell", "--read-only", "--command", "SELECT count(*) FROM legacy_widgets;")
		if !strings.Contains(res, "0") {
			t.Fatalf("unexpected dbshell --command output: %s", res)
		}
	}
}
