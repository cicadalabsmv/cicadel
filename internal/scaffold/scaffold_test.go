package scaffold

import (
	"encoding/json"
	"errors"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedProject(t *testing.T) {
	parallelProject(t)
	fixture := postgres.New(t)
	dest := filepath.Join(t.TempDir(), "project")
	if e := Project(dest, "example.com/testproject"); e != nil {
		t.Fatal(e)
	}
	if e := Project(dest, "example.com/testproject"); e == nil {
		t.Fatal("overwrote existing project")
	}
	if e := App(filepath.Join(dest, "apps", "notes"), "notes"); e != nil {
		t.Fatal(e)
	}
	// DX-25: scaffolds emit gofmt-formatted Go.
	if out, e := exec.Command("gofmt", "-l", dest).CombinedOutput(); e != nil || len(out) != 0 {
		t.Fatalf("gofmt -l: %s %v", out, e)
	}
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}, {"test", "./..."}, {"run", "manage.go", "check"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = append(os.Environ(), "GOWORK=off", "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "DATABASE_URL="+fixture.URL)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s %v", args, b, e)
		}
	}
	binary := filepath.Join(t.TempDir(), "server")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = dest
	build.Env = append(os.Environ(), "GOWORK=off")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %s %v", b, err)
	}
	for _, test := range []struct {
		args []string
		code int
	}{
		{[]string{"help"}, 0}, {[]string{"help", "check"}, 0},
		{[]string{"check", "--json"}, 0}, {[]string{"check", "--deploy", "--json"}, 1},
		{[]string{"check", "--unknown"}, 2}, {[]string{"unknown"}, 2},
	} {
		command := exec.Command(binary, test.args...)
		command.Dir = t.TempDir()
		command.Env = append(os.Environ(), "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "DATABASE_URL="+fixture.URL)
		output, err := command.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != test.code {
			t.Fatalf("%v: status %d, output %s", test.args, code, output)
		}
	}
	// CIC-003: check --skip-db needs no database at all, and a database that
	// cannot be reached is one finding beside the others instead of an abort.
	unreachable := "DATABASE_URL=postgres://invalid@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	for _, test := range []struct {
		name string
		args []string
		env  []string
		code int
		want []string
		not  []string
	}{
		{"skip-db without DATABASE_URL", []string{"check", "--skip-db"}, []string{"DATABASE_URL="}, 0, []string{"System checks passed (database checks skipped)."}, []string{"database" + ":"}},
		{"skip-db with unreachable database", []string{"check", "--skip-db"}, []string{unreachable}, 0, []string{"System checks passed (database checks skipped)."}, nil},
		{"skip-db still runs deployment checks", []string{"check", "--skip-db", "--deploy"}, []string{unreachable}, 1, []string{"error settings:debug", "error settings:cookies", "error settings:hosts"}, []string{"database:connection"}},
		{"unreachable database reported beside other checks", []string{"check", "--deploy"}, []string{unreachable}, 1, []string{"error settings:debug", "error settings:cookies", "error database:connection", "check --skip-db"}, []string{"System checks passed"}},
		{"unreachable database alone", []string{"check"}, []string{unreachable}, 1, []string{"error database:connection: database alias \"default\""}, []string{"System checks passed"}},
		{"missing DATABASE_URL reported by check", []string{"check"}, []string{"DATABASE_URL="}, 1, []string{"error database:connection: DATABASE_URL is required"}, nil},
		{"other commands still need the database", []string{"migrate"}, []string{unreachable}, 1, []string{"database alias \"default\""}, []string{"database:connection"}},
	} {
		command := exec.Command(binary, test.args...)
		command.Dir = t.TempDir()
		command.Env = append(append(os.Environ(), "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false"), test.env...)
		output, err := command.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != test.code {
			t.Fatalf("%s: status %d, output %s", test.name, code, output)
		}
		for _, fragment := range test.want {
			if !strings.Contains(string(output), fragment) {
				t.Fatalf("%s: output lacks %q:\n%s", test.name, fragment, output)
			}
		}
		for _, fragment := range test.not {
			if strings.Contains(string(output), fragment) {
				t.Fatalf("%s: output contains %q:\n%s", test.name, fragment, output)
			}
		}
	}
	// CIC-004: migrate reports what it applied, then that nothing is left.
	// CIC-006: an unknown command gets a hint.
	migrateEnv := append(os.Environ(), "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "DATABASE_URL="+fixture.URL)
	for _, test := range []struct {
		args []string
		code int
		want []string
	}{
		{[]string{"migrate"}, 0, []string{"Applied accounts 001_accounts.sql\n", "Applied admin 00001_admin_log.sql\n", "Applied 11 migrations.\n"}},
		{[]string{"migrate"}, 0, []string{"No migrations to apply.\n"}},
		{[]string{"migrate", "--quiet"}, 0, nil},
		{[]string{"cleanup"}, 2, []string{`unknown management command "cleanup" (did you mean "accounts:cleanup"?)`}},
	} {
		command := exec.Command(binary, test.args...)
		command.Dir = t.TempDir()
		command.Env = migrateEnv
		output, err := command.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != test.code {
			t.Fatalf("%v: status %d, output %s", test.args, code, output)
		}
		for _, fragment := range test.want {
			if !strings.Contains(string(output), fragment) {
				t.Fatalf("%v: output lacks %q:\n%s", test.args, fragment, output)
			}
		}
		if test.want == nil && len(output) != 0 {
			t.Fatalf("%v printed %q", test.args, output)
		}
	}
	// DX-18: manage.go loads .env from the working directory, and real
	// environment variables win over it.
	ignore, err := os.ReadFile(filepath.Join(dest, ".gitignore"))
	if err != nil || !strings.Contains(string(ignore), ".env\n") || !strings.Contains(string(ignore), "!.env.example\n") {
		t.Fatalf(".gitignore must ignore .env and keep .env.example: %q %v", ignore, err)
	}
	// CIC-002: .env.example documents every variable the project needs.
	example, err := os.ReadFile(filepath.Join(dest, ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"DATABASE_URL=postgres://localhost:5432/testproject?sslmode=disable", "createdb testproject",
		"CICADEL_SECRET_KEY=\n", "32 to 1024 bytes", "go tool cicadel secretkey",
		"CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "CICADEL_ALLOWED_HOSTS=localhost,127.0.0.1", "cp .env.example .env",
	} {
		if !strings.Contains(string(example), fragment) {
			t.Fatalf(".env.example lacks %q:\n%s", fragment, example)
		}
	}
	// It parses as a dotenv file, and its active values are valid settings:
	// copied to .env with only DATABASE_URL changed, check passes.
	values, err := settings.ParseDotenv(example)
	if err != nil {
		t.Fatalf(".env.example is not a valid dotenv file: %v", err)
	}
	active := []string{"CICADEL_ALLOWED_HOSTS", "CICADEL_DEBUG", "CICADEL_SECRET_KEY", "CICADEL_SECURE_COOKIES", "DATABASE_URL"}
	if len(values) != len(active) {
		t.Fatalf(".env.example active keys: %v", values)
	}
	for _, key := range active {
		if _, ok := values[key]; !ok {
			t.Fatalf(".env.example does not set %s", key)
		}
	}
	// Every variable the project template reads appears in the example, set
	// or as a commented option.
	for _, key := range []string{"CICADEL_ADDRESS", "CICADEL_PUBLIC_URL", "CICADEL_SECRET_KEY_FALLBACKS", "CICADEL_CSRF_TRUSTED_ORIGINS", "CICADEL_TRUSTED_PROXIES", "CICADEL_LOG_LEVEL", "CICADEL_LOG_FORMAT", "CICADEL_MAIL_FROM", "CICADEL_SMTP_ADDRESS", "CICADEL_SMTP_USERNAME", "CICADEL_SMTP_PASSWORD", "CICADEL_BROWSER_SESSION_STORE", "CICADEL_CACHE_URL"} {
		if !strings.Contains(string(example), "# "+key+"=") {
			t.Fatalf(".env.example does not document %s", key)
		}
	}
	copied := t.TempDir()
	withDatabase := strings.Replace(string(example), values["DATABASE_URL"], fixture.URL, 1)
	if err := os.WriteFile(filepath.Join(copied, ".env"), []byte(withDatabase), 0o600); err != nil {
		t.Fatal(err)
	}
	var cleanEnv []string
	for _, item := range os.Environ() {
		if key, _, _ := strings.Cut(item, "="); !strings.HasPrefix(key, "CICADEL_") && key != "DATABASE_URL" {
			cleanEnv = append(cleanEnv, item)
		}
	}
	fromExample := exec.Command(binary, "check")
	fromExample.Dir = copied
	fromExample.Env = cleanEnv
	if output, err := fromExample.CombinedOutput(); err != nil || !strings.Contains(string(output), "System checks passed.") {
		t.Fatalf("check with .env copied from .env.example: %s %v", output, err)
	}
	// A generated key satisfies the documented length rule.
	if key := signing.GenerateKey(); len(key) < signing.MinKeyLength || len(key) > signing.MaxKeyLength {
		t.Fatalf("secretkey output is %d bytes", len(key))
	}
	envDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(envDir, ".env"), []byte("# development\nexport CICADEL_DEBUG=true\nCICADEL_SECURE_COOKIES=false\nDATABASE_URL='"+fixture.URL+"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var baseEnv []string
	for _, item := range os.Environ() {
		if key, _, _ := strings.Cut(item, "="); key != "CICADEL_DEBUG" && key != "CICADEL_SECURE_COOKIES" && key != "DATABASE_URL" && key != "CICADEL_ALLOWED_HOSTS" {
			baseEnv = append(baseEnv, item)
		}
	}
	for _, test := range []struct {
		env  []string
		code int
	}{{nil, 0}, {[]string{"CICADEL_DEBUG=false"}, 1}} {
		command := exec.Command(binary, "check", "--json")
		command.Dir = envDir
		command.Env = append(append([]string(nil), baseEnv...), test.env...)
		output, err := command.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != test.code {
			t.Fatalf(".env with %v: status %d, output %s", test.env, code, output)
		}
	}
	// collectstatic is offline: it must succeed without a reachable database and
	// publish the project and accounts stylesheets with a manifest.
	public := filepath.Join(t.TempDir(), "public")
	collect := exec.Command(binary, "collectstatic", public)
	collect.Dir = t.TempDir()
	collect.Env = append(os.Environ(), "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "DATABASE_URL=postgres://invalid@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if output, err := collect.CombinedOutput(); err != nil || !strings.Contains(string(output), "collected") {
		t.Fatalf("collectstatic: %s %v", output, err)
	}
	var manifest struct {
		Version int
		Files   map[string]string
	}
	data, err := os.ReadFile(filepath.Join(public, "manifest.json"))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Version != 1 {
		t.Fatalf("%s %v", data, err)
	}
	for _, name := range []string{"project/app.css", "accounts/app.css", "htmx/" + htmx.AssetName} {
		hashed := manifest.Files[name]
		ext := filepath.Ext(name)
		if !strings.HasPrefix(hashed, strings.TrimSuffix(name, ext)+".") {
			t.Fatalf("%s -> %q", name, hashed)
		}
		original, err := os.ReadFile(filepath.Join(public, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		copied, err := os.ReadFile(filepath.Join(public, filepath.FromSlash(hashed)))
		if err != nil || string(copied) != string(original) {
			t.Fatal(name, err)
		}
	}
}
func TestInvalidNames(t *testing.T) {
	for _, name := range []string{"../escape", "type", "BadName", "x/y", strings.Repeat("a", 41)} {
		if e := App(filepath.Join(t.TempDir(), "app"), name); e == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestInvalidProjectModules(t *testing.T) {
	for _, name := range []string{"example.com/a b", "example.com/x/../y", "../bad", "example.com/x/v1", "example.com/x@v2", "example.com/x/"} {
		if err := Project(filepath.Join(t.TempDir(), "project"), name); err == nil {
			t.Fatalf("accepted module %q", name)
		}
	}
}

func TestOfflineCommandsWithoutDotenv(t *testing.T) {
	parallelProject(t)
	dir := filepath.Join(t.TempDir(), "fresh")
	if err := Project(dir, "example.com/fresh"); err != nil {
		t.Fatal(err)
	}
	if err := App(filepath.Join(dir, "apps", "blog"), "blog"); err != nil {
		t.Fatal(err)
	}
	// Add a minimal model to apps/blog so makemigrations produces a real SQL file.
	blogModel := `package blog

import "github.com/cicadalabsmv/cicadel"

type Post struct {
	ID    int64  ` + "`gorm:\"primaryKey\"`" + `
	Title string ` + "`gorm:\"type:varchar(120);not null\"`" + `
}

func (Post) TableName() string { return "blog_posts" }

func Models() []cicadel.Model { return []cicadel.Model{cicadel.ModelOf[Post]("post", "blog_posts")} }
`
	if err := os.WriteFile(filepath.Join(dir, "apps", "blog", "models.go"), []byte(blogModel), 0o644); err != nil {
		t.Fatal(err)
	}
	blogAppBytes, err := os.ReadFile(filepath.Join(dir, "apps", "blog", "app.go"))
	if err != nil {
		t.Fatal(err)
	}
	updatedBlogApp := strings.Replace(string(blogAppBytes), "Migrations: m,", "Models: Models(), Migrations: m, MigrationDirectory: \"apps/blog/migrations\",", 1)
	if err := os.WriteFile(filepath.Join(dir, "apps", "blog", "app.go"), []byte(updatedBlogApp), 0o644); err != nil {
		t.Fatal(err)
	}
	appsGo := `package project

import (
	"example.com/fresh/apps/blog"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/formsets"
	"gorm.io/gorm"
)

var _ = registerAppsWithDeps(InstalledAppsWithDeps)

func InstalledApps(db *gorm.DB) ([]cicadel.App, error) { return InstalledAppsWithDeps(Deps{DB: db}) }
func InstalledAppsWithDeps(deps Deps) ([]cicadel.App, error) {
	return []cicadel.App{formsets.App(), blog.New()}, nil
}
`
	if err := os.WriteFile(filepath.Join(dir, "project", "apps.go"), []byte(appsGo), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{
			"mod", "edit",
			"-replace=github.com/cicadalabsmv/cicadel=" + root,
			"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts"),
		},
		{"mod", "tidy"},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %s %v", args, out, err)
		}
	}

	// Confirm no .env exists in dir.
	if _, err := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("unexpected .env in fresh project: %v", err)
	}

	// Build manage binary once to run commands quickly with a clean environment
	// (no CICADEL_* or DATABASE_URL).
	binary := buildManage(t, dir)

	var cleanEnv []string
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "CICADEL_") || key == "DATABASE_URL" {
			continue
		}
		cleanEnv = append(cleanEnv, item)
	}

	runManage := func(args ...string) (int, string) {
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		cmd.Env = cleanEnv
		out, err := cmd.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatalf("manage %v: %v", args, err)
		}
		return code, string(out)
	}

	// Offline schema and introspection commands must succeed without .env.
	for _, args := range [][]string{
		{"makemigrations", "blog", "--name", "initial"},
		{"sqlmigrate", "accounts", "001"},
		{"models"},
		{"apps"},
		{"routes"},
		{"describe"},
		{"findstatic", "project/app.css"},
		{"findstatic", "htmx/" + htmx.AssetName},
		{"check", "--skip-db"},
		{"openapi", "-"},
	} {
		code, out := runManage(args...)
		if code != 0 {
			t.Fatalf("offline command %v failed without .env (code %d): %s", args, code, out)
		}
	}

	// Online / deployment commands must still fail closed on production HTTP guards.
	for _, args := range [][]string{
		{"runserver"},
		{"migrate"},
		{"check"},
		{"check", "--skip-db", "--deploy"},
	} {
		code, out := runManage(args...)
		if code == 0 {
			t.Fatalf("online/deploy command %v unexpectedly succeeded without .env: %s", args, out)
		}
		if !strings.Contains(out, "production requires secure cookies and explicit allowed hosts") {
			t.Fatalf("online/deploy command %v unexpected error: %s", args, out)
		}
	}
}

func TestProjectExistingEmptyDirAndModuleHint(t *testing.T) {
	t.Parallel()

	// Existing empty directory should succeed.
	emptyDir := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Project(emptyDir, "example.com/emptydir"); err != nil {
		t.Fatalf("Project into existing empty dir failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(emptyDir, "go.mod")); err != nil {
		t.Fatalf("missing go.mod in scaffolded empty dir: %v", err)
	}

	// Non-empty directory should fail cleanly.
	nonEmpty := filepath.Join(t.TempDir(), "nonempty")
	if err := os.Mkdir(nonEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmpty, "keep.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Project(nonEmpty, "example.com/nonempty"); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("Project into non-empty dir: got %v, want not empty error", err)
	}

	// Regular file at destination should fail cleanly.
	regFile := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(regFile, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Project(regFile, "example.com/regfile"); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Project onto regular file: got %v, want not a directory error", err)
	}

	// Standard single-segment Go module names are valid.
	if err := Project(filepath.Join(t.TempDir(), "bm"), "bookmarks"); err != nil {
		t.Fatalf("Project with single-segment module: got %v, want nil", err)
	}

	// Genuinely invalid module paths must still fail with ErrInvalidModulePath.
	for _, bad := range []string{"../bad", "bad module", "BadMod", ""} {
		err := Project(filepath.Join(t.TempDir(), "invalid"), bad)
		if !errors.Is(err, ErrInvalidModulePath) {
			t.Fatalf("Project with invalid module %q: got %v, want ErrInvalidModulePath", bad, err)
		}
	}
}
