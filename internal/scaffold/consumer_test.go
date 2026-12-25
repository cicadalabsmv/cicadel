package scaffold

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Each consumer runs its own Go toolchain. Bound concurrent linkers even
// when the host has a large GOMAXPROCS or the caller sets -parallel.
var projects = make(chan struct{}, 4)

func parallelProject(t *testing.T) {
	t.Helper()
	t.Parallel()
	projects <- struct{}{}
	t.Cleanup(func() { <-projects })
}

var cliDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if cliDir != "" {
		if err := os.RemoveAll(cliDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	os.Exit(code)
}

var buildCLI = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "cicadel-scaffold-*")
	if err != nil {
		return "", err
	}
	cliDir = dir
	cli := filepath.Join(dir, "cicadel")
	cmd := exec.Command("go", "build", "-ldflags=-w", "-o", cli, "./cmd/cicadel")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build CLI: %w\n%s", err, out)
	}
	return cli, nil
})

func projectCLI(t *testing.T) string {
	t.Helper()
	cli, err := buildCLI()
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

var childCLI = flag.String("scaffold-cli", "", "CLI path for an isolated scaffold test")

// verify.Run inherits process settings. Run these tests
// in their own copy of the test binary so t.Setenv stays process-local.
func isolatedProject(t *testing.T, test func(*testing.T, string)) {
	t.Helper()
	// Keep instrumented calls in the process that writes the coverage profile.
	if testing.CoverMode() != "" || *childCLI != "" {
		cli := *childCLI
		if cli == "" {
			cli = projectCLI(t)
		}
		// The disposable verify binaries do not need DWARF debug sections.
		if _, ok := os.LookupEnv("GOFLAGS"); !ok {
			t.Setenv("GOFLAGS", "-ldflags=-w")
		}
		test(t, cli)
		return
	}
	parallelProject(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-scaffold-cli="+projectCLI(t))
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" (") {
		t.Fatalf("%s: %v\n%s", t.Name(), err, out)
	}
}

// Rebuild after edits to Go sources or embedded assets (including migrations).
func buildManage(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "manage")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-s -w", "-o", bin, "manage.go")
	cmd.Dir = dir
	cmd.Env = commandEnv(map[string]string{"GOWORK": "off"})
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build manage.go: %v\n%s", err, out)
	}
	return bin
}
