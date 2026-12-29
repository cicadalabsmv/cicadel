package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

func TestCLIVerifyAndUIListFlags(t *testing.T) {
	if err := run([]string{"help"}); err != nil {
		t.Fatalf("help: %v", err)
	}
	if err := run([]string{"verify", "--help"}); err != nil {
		t.Fatalf("verify --help: %v", err)
	}
	if err := run([]string{"verify", "--unknown"}); management.ExitCode(err) != 2 {
		t.Fatalf("verify --unknown exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := run([]string{"verify", "extra"}); management.ExitCode(err) != 2 {
		t.Fatalf("verify extra exit code = %d (%v), want 2", management.ExitCode(err), err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/cli\n\ngo 1.26.12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	t.Chdir(dir)

	// Capture stdout for `ui list --json` and `verify --fast --json`.
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := run([]string{"ui", "list", "--json"})
	_ = w.Close()
	os.Stdout = origStdout
	if runErr != nil {
		t.Fatalf("ui list --json: %v", runErr)
	}
	var comps []uic.ComponentInfo
	if err := json.NewDecoder(r).Decode(&comps); err != nil || len(comps) != 0 {
		t.Fatalf("ui list decode: %v comps=%+v", err, comps)
	}
	_ = r.Close()

	r2, w2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w2
	verifyErr := run([]string{"verify", "--fast", "--json"})
	_ = w2.Close()
	os.Stdout = origStdout
	if verifyErr != nil {
		t.Fatalf("verify --fast --json: %v", verifyErr)
	}
	var report verify.Report
	if err := json.NewDecoder(r2).Decode(&report); err != nil || !report.OK {
		t.Fatalf("verify decode: %v report=%+v", err, report)
	}
	_ = r2.Close()
}

func TestDocsCommandDispatch(t *testing.T) {
	if err := run([]string{"docs", "--list"}); err != nil {
		t.Fatalf("run docs --list: %v", err)
	}
	if err := run([]string{"docs", "--search", "Scope"}); err != nil {
		t.Fatalf("run docs --search: %v", err)
	}

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	codegenErr := run([]string{"docs", "codegen", "--json"})
	_ = w.Close()
	os.Stdout = origStdout
	if codegenErr != nil {
		t.Fatalf("run docs codegen --json: %v", codegenErr)
	}
	var payload struct {
		Slug    string `json:"slug"`
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r).Decode(&payload); err != nil {
		t.Fatalf("decode docs codegen --json: %v", err)
	}
	_ = r.Close()
	if payload.Slug != "codegen-cookbook" || payload.Path != "docs/codegen-cookbook.md" {
		t.Fatalf("unexpected docs codegen payload: slug=%q path=%q", payload.Slug, payload.Path)
	}
	if len(payload.Content) == 0 || !containsAll(payload.Content, "views.NewResource", "api.RegisterWebResource", "admin.RegisterResource", "AdminScope") {
		t.Fatalf("docs codegen content missing expected sections")
	}

	err = run([]string{"docs", "missing-topic-xyz"})
	var usage management.UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("expected UsageError for unknown topic, got %v", err)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

func TestMCPCommandDispatch(t *testing.T) {
	if err := run([]string{"mcp", "--help"}); err != nil {
		t.Fatalf("run mcp --help: %v", err)
	}
	if err := run([]string{"mcp", "--unknown"}); management.ExitCode(err) != 2 {
		t.Fatalf("mcp --unknown exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
	if err := run([]string{"mcp", "extra"}); management.ExitCode(err) != 2 {
		t.Fatalf("mcp extra exit code = %d (%v), want 2", management.ExitCode(err), err)
	}
}

func TestStartAppCLIFlags(t *testing.T) {
	for _, args := range [][]string{
		{"startapp"},
		{"startapp", "tasks", "--crud"},
		{"startapp", "tasks", "--crud", ""},
		{"startapp", "tasks", "--fullstack", ""},
		{"startapp", "tasks", "--crud", "Task", "--api"},
		{"startapp", "tasks", "--crud", "Task", "--fullstack", "Task"},
		{"startapp", "tasks", "apps/tasks", "extra"},
	} {
		if err := run(args); management.ExitCode(err) != 2 {
			t.Fatalf("run(%v): exit code = %d (%v), want 2", args, management.ExitCode(err), err)
		}
	}

	dir := t.TempDir()
	proj := filepath.Join(dir, "app")
	if err := run([]string{"startproject", proj, "example.com/clistartapp"}); err != nil {
		t.Fatalf("startproject: %v", err)
	}
	t.Chdir(proj)

	if err := run([]string{"startapp", "tasks", "--crud", "Task"}); err != nil {
		t.Fatalf("startapp --crud: %v", err)
	}
	if err := run([]string{"startapp", "items", filepath.Join("domain", "items"), "--fullstack", "Item"}); err != nil {
		t.Fatalf("startapp --fullstack with directory: %v", err)
	}
	for _, rel := range []string{
		"apps/tasks/models.go",
		"apps/tasks/views.go",
		"apps/tasks/app.go",
		"apps/tasks/app_test.go",
		"domain/items/models.go",
		"domain/items/views.go",
		"domain/items/api.go",
		"domain/items/app.go",
		"domain/items/app_test.go",
	} {
		if _, err := os.Stat(filepath.Join(proj, rel)); err != nil {
			t.Fatalf("missing generated file %s: %v", rel, err)
		}
	}
}

func TestSubcommandHelpExitsZero(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"startproject --help", []string{"startproject", "--help"}},
		{"startproject -h", []string{"startproject", "-h"}},
		{"startpackage --help", []string{"startpackage", "--help"}},
		{"startpackage -h", []string{"startpackage", "-h"}},
		{"startapp --help", []string{"startapp", "--help"}},
		{"startapp -h", []string{"startapp", "-h"}},
		{"secretkey --help", []string{"secretkey", "--help"}},
		{"secretkey -h", []string{"secretkey", "-h"}},
		{"generate --help", []string{"generate", "--help"}},
		{"generate -h", []string{"generate", "-h"}},
		{"workflows --help", []string{"workflows", "--help"}},
		{"workflows -h", []string{"workflows", "-h"}},
		{"workflows generate --help", []string{"workflows", "generate", "--help"}},
		{"workflows check --help", []string{"workflows", "check", "--help"}},
		{"workflows backfill --help", []string{"workflows", "backfill", "--help"}},
		{"e2e --help", []string{"e2e", "--help"}},
		{"e2e -h", []string{"e2e", "-h"}},
		{"e2e install --help", []string{"e2e", "install", "--help"}},
		{"e2e test --help", []string{"e2e", "test", "--help"}},
		{"e2e record --help", []string{"e2e", "record", "--help"}},
		{"e2e gallery --help", []string{"e2e", "gallery", "--help"}},
		{"verify --help", []string{"verify", "--help"}},
		{"verify -h", []string{"verify", "-h"}},
		{"mcp --help", []string{"mcp", "--help"}},
		{"mcp -h", []string{"mcp", "-h"}},
	}
	for _, tc := range cases {
		if err := run(tc.args); err != nil {
			t.Fatalf("%s: expected nil error (exit 0), got %v (exit %d)", tc.name, err, management.ExitCode(err))
		}
	}
}

func TestStartProjectInvalidArgsUsageHint(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{
			name:    "swapped directory and module path",
			args:    []string{"startproject", "example.com/myapp", "./myapp"},
			wantSub: "invalid module path",
		},
		{
			name:    "absolute path in module position",
			args:    []string{"startproject", "example.com/myapp", "/abs/myapp"},
			wantSub: "invalid module path",
		},
		{
			name:    "parent traversal in module position",
			args:    []string{"startproject", "example.com/myapp", "../myapp"},
			wantSub: "invalid module path",
		},
		{
			name:    "trailing slash in module position",
			args:    []string{"startproject", "example.com/myapp", "myapp/"},
			wantSub: "invalid module path",
		},
		{
			name:    "whitespace in module path",
			args:    []string{"startproject", filepath.Join(t.TempDir(), "bm"), "bad module"},
			wantSub: "invalid module path",
		},
		{
			name:    "empty directory argument",
			args:    []string{"startproject", "", "example.com/myapp"},
			wantSub: "directory must not be empty",
		},
		{
			name:    "missing module argument",
			args:    []string{"startproject", "myapp"},
			wantSub: "usage: cicadel startproject DIRECTORY MODULE",
		},
	}

	const wantUsage = "usage: cicadel startproject DIRECTORY MODULE"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := run(tc.args)
			if err == nil {
				t.Fatalf("run(%v): expected error, got nil", tc.args)
			}
			if code := management.ExitCode(err); code != 2 {
				t.Fatalf("run(%v): exit code = %d (%v), want 2", tc.args, code, err)
			}
			if !strings.Contains(err.Error(), wantUsage) {
				t.Fatalf("run(%v): error %q missing %q", tc.args, err.Error(), wantUsage)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("run(%v): error %q missing %q", tc.args, err.Error(), tc.wantSub)
			}
		})
	}
}
