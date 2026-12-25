package scaffold

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

// TestGeneratedPackageSettings installs a freshly generated package into a
// freshly generated project. The package's typed settings come from Go
// defaults and CICADEL_GREET_* overrides; manage.go apps shows the resolved
// value and manage.go check rejects an invalid one by key without printing it.
func TestGeneratedPackageSettings(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	plugin, consumer := filepath.Join(temp, "greet"), filepath.Join(temp, "consumer")
	const module = "example.com/greetsettings"
	if err := Package(plugin, module, "greet"); err != nil {
		t.Fatal(err)
	}
	if err := Project(consumer, "example.com/settingsconsumer"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(consumer, "project/apps.go"), `package project
import("github.com/cicadalabsmv/cicadel";"github.com/cicadalabsmv/cicadel/contrib/formsets";"gorm.io/gorm";greet "`+module+`")
func InstalledApps(db *gorm.DB)([]cicadel.App,error){return []cicadel.App{formsets.App(),greet.New(greet.Options{Greeting:"Hello from Go"})},nil}
`)
	env := map[string]string{"GOWORK": "off", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "DATABASE_URL": postgres.New(t).URL}
	run := func(dir string, wantErr bool, program string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = dir
		cmd.Env = commandEnv(env)
		out, err := cmd.CombinedOutput()
		if (err != nil) != wantErr {
			t.Fatalf("%s %v: error=%v\n%s", program, args, err, out)
		}
		return string(out)
	}
	replaces := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}
	run(plugin, false, "go", "mod", "edit", "-require=github.com/cicadalabsmv/cicadel@v0.0.0")
	run(plugin, false, "go", replaces...)
	run(plugin, false, "go", "mod", "tidy")
	run(plugin, false, "go", "test", "-race", "-count=1", "./...")
	run(consumer, false, "go", append(replaces, "-require="+module+"@v0.0.0", "-replace="+module+"="+plugin)...)
	run(consumer, false, "go", "mod", "tidy")
	manage := buildManage(t, consumer)

	if out := run(consumer, false, manage, "apps"); !strings.Contains(out, `CICADEL_GREET_GREETING="Hello from Go" (default)`) {
		t.Fatalf("Go default not listed:\n%s", out)
	}
	env["CICADEL_GREET_GREETING"] = "Hello from env"
	if out := run(consumer, false, manage, "apps"); !strings.Contains(out, `CICADEL_GREET_GREETING="Hello from env" (environment)`) {
		t.Fatalf("environment override not listed:\n%s", out)
	}
	if out := run(consumer, false, manage, "check"); !strings.Contains(out, "System checks passed.") {
		t.Fatalf("valid settings failed check:\n%s", out)
	}
	env["CICADEL_GREET_GREETING"] = "   "
	out := run(consumer, true, manage, "check", "--json")
	if !strings.Contains(out, `"id":"greet:settings:invalid"`) || !strings.Contains(out, "app greet settings: Greeting must not be blank") {
		t.Fatalf("invalid settings not reported:\n%s", out)
	}
	delete(env, "CICADEL_GREET_GREETING")

	// The standard accounts app uses the same contract: Go defaults from
	// AccountOptions, CICADEL_ACCOUNTS_* overrides and check diagnostics.
	env["CICADEL_ACCOUNTS_SESSION_LIFETIME"] = "2h"
	out = run(consumer, false, manage, "apps")
	for _, want := range []string{`CICADEL_ACCOUNTS_SESSION_LIFETIME="2h0m0s" (environment)`, `CICADEL_ACCOUNTS_BCRYPT_COST="12" (default)`} {
		if !strings.Contains(out, want) {
			t.Fatalf("accounts settings missing %s:\n%s", want, out)
		}
	}
	if out := run(consumer, false, manage, "check"); !strings.Contains(out, "System checks passed.") {
		t.Fatalf("valid accounts settings failed check:\n%s", out)
	}
	env["CICADEL_ACCOUNTS_SESSION_LIFETIME"] = "forever-and-ever"
	env["CICADEL_ACCOUNTS_BCRYPT_COST"] = "12"
	out = run(consumer, true, manage, "check", "--json")
	if !strings.Contains(out, `"id":"accounts:settings:invalid"`) || !strings.Contains(out, "CICADEL_ACCOUNTS_SESSION_LIFETIME must be a duration") || strings.Contains(out, "forever-and-ever") {
		t.Fatalf("invalid accounts settings not reported safely:\n%s", out)
	}
	env["CICADEL_ACCOUNTS_SESSION_LIFETIME"] = "2h"
	env["CICADEL_ACCOUNTS_BCRYPT_COST"] = "99"
	out = run(consumer, true, manage, "check", "--json")
	if !strings.Contains(out, "app accounts settings: bcrypt cost must be 10–16") || strings.Contains(out, "99") {
		t.Fatalf("invalid accounts cost not reported safely:\n%s", out)
	}
}
