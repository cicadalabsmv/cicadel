package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

func TestGeneratedProjectAccountDatabaseAlias(t *testing.T) {
	parallelProject(t)
	primary, archive := postgres.New(t), postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "aliases")
	if err := Project(dest, "example.com/aliases"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dest, "project/settings/settings.go")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config := `s.Databases=map[string]settings.DatabaseAlias{"archive":{URL:os.Getenv("ARCHIVE_DATABASE_URL"),MaxOpenConns:2,MaxIdleConns:1,ConnMaxLifetime:time.Minute}};s.AccountsDatabaseAlias="archive";return s`
	updated := strings.Replace(string(data), "return s\n}", config+"\n}", 1)
	updated = strings.Replace(updated, `import "github.com/cicadalabsmv/cicadel/pkg/settings"`, `import("github.com/cicadalabsmv/cicadel/pkg/settings";"os";"time")`, 1)
	if updated == string(data) {
		t.Fatal("generated settings shape changed")
	}
	if err := os.WriteFile(path, []byte(updated), 0644); err != nil {
		t.Fatal(err)
	}
	run := func(program string, args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), program, args...)
		command.Dir = dest
		command.Env = commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": primary.URL, "ARCHIVE_DATABASE_URL": archive.URL, "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", program, args, err, output)
		}
		return string(output)
	}
	args := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, name := range []string{"accounts", "formsets", "migrations", "querygen"} {
		args = append(args, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+name+"="+filepath.Join(root, "contrib", name))
	}
	run("go", args...)
	run("go", "mod", "tidy")
	manage := buildManage(t, dest)
	run(manage, "migrate", "--database=archive")
	run(manage, "migrate")
	run(manage, "check")
	if !archive.DB.Migrator().HasTable("accounts_users") {
		t.Fatal("account migrations did not reach archive")
	}
	if primary.DB.Migrator().HasTable("accounts_users") {
		t.Fatal("account migrations reached default")
	}
	if result := run(manage, "dbshell", "--database=archive", "--dry-run"); !strings.Contains(result, archive.Name) {
		t.Fatal(result)
	}
}
