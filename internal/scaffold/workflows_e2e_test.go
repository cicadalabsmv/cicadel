package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

func TestStartProjectAndCRUDWorkflowsCheckClean(t *testing.T) {
	t.Parallel()

	t.Run("startproject", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "starter")
		if err := Project(dest, "example.com/starter"); err != nil {
			t.Fatal(err)
		}

		// .gitignore ignores generated E2E artifacts and video reels.
		gitignore, err := os.ReadFile(filepath.Join(dest, ".gitignore"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{".cicadel/e2e/\n", "videos/\n"} {
			if !strings.Contains(string(gitignore), want) {
				t.Errorf(".gitignore missing %q:\n%s", want, gitignore)
			}
		}

		// AGENTS.md stays within 75-115 lines and documents workflow + E2E commands.
		agentsBytes, err := os.ReadFile(filepath.Join(dest, "AGENTS.md"))
		if err != nil {
			t.Fatal(err)
		}
		agents := string(agentsBytes)
		lines := strings.Count(strings.TrimSpace(agents), "\n") + 1
		if lines < 75 || lines > 115 {
			t.Fatalf("generated AGENTS.md has %d lines; want 75-115 lines", lines)
		}
		for _, want := range []string{
			"cicadel workflows generate",
			"cicadel workflows check",
			"cicadel e2e test",
			"// cicadel:workflow",
		} {
			if !strings.Contains(agents, want) {
				t.Errorf("generated AGENTS.md missing %q", want)
			}
		}

		// Starter E2E harness is emitted and gofmt-clean.
		e2eBytes, err := os.ReadFile(filepath.Join(dest, "project", "e2e_test.go"))
		if err != nil {
			t.Fatalf("missing project/e2e_test.go: %v", err)
		}
		e2eSrc := string(e2eBytes)
		for _, want := range []string{"func TestE2EHome(", "e2e.FindChrome", "e2e.DefaultTenants()", "e2e.NewSuite", "e2e.WorkflowMeta{", `"HOME-01"`} {
			if !strings.Contains(e2eSrc, want) {
				t.Errorf("project/e2e_test.go missing %q", want)
			}
		}
		if strings.Contains(e2eSrc, "TestHomeE2E") {
			t.Errorf("project/e2e_test.go must not emit legacy TestHomeE2E name")
		}
		if strings.HasPrefix("TestE2EHome", "TestHome") {
			t.Fatal("TestE2EHome must not be prefix-matched by TestHome")
		}

		if out, err := exec.Command("gofmt", "-l", dest).CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("gofmt -l: %s %v", out, err)
		}

		rep, err := workflows.Check(workflows.CheckOptions{
			Dir:       dest,
			Strict:    true,
			CheckDocs: true,
		})
		if err != nil {
			t.Fatalf("workflows.Check(startproject): %v", err)
		}
		if !rep.OK || rep.Summary.Errors != 0 || rep.Summary.Warnings != 0 {
			t.Fatalf("startproject workflows.Check failed: ok=%v summary=%+v findings=%+v", rep.OK, rep.Summary, rep.Findings)
		}
		if rep.Summary.Workflows != 1 || rep.Summary.Internal != 2 || rep.Summary.CoverageFull != 1 {
			t.Fatalf("unexpected startproject workflow summary: %+v", rep.Summary)
		}
	})

	for _, tc := range []struct {
		name      string
		fullstack bool
		appName   string
		model     string
		wantID    string
	}{
		{name: "startapp_crud", fullstack: false, appName: "tasks", model: "Task", wantID: "TASKS-01"},
		{name: "startapp_fullstack", fullstack: true, appName: "items", model: "Item", wantID: "ITEMS-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dest := filepath.Join(t.TempDir(), tc.name)
			if err := Project(dest, "example.com/"+tc.name); err != nil {
				t.Fatal(err)
			}
			appDest := filepath.Join(dest, "apps", tc.appName)
			var err error
			if tc.fullstack {
				err = AppWithFullstack(appDest, tc.appName, tc.model)
			} else {
				err = AppWithCRUD(appDest, tc.appName, tc.model)
			}
			if err != nil {
				t.Fatal(err)
			}

			if out, err := exec.Command("gofmt", "-l", dest).CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("gofmt -l: %s %v", out, err)
			}

			viewsSrc, err := os.ReadFile(filepath.Join(appDest, "views.go"))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"// cicadel:workflow " + tc.wantID, "Workflow: &workflows.Spec{", `ID:                 "` + tc.wantID + `"`} {
				if !strings.Contains(string(viewsSrc), want) {
					t.Errorf("views.go missing %q:\n%s", want, viewsSrc)
				}
			}

			rep, err := workflows.Check(workflows.CheckOptions{
				Dir:       dest,
				Strict:    true,
				CheckDocs: true,
			})
			if err != nil {
				t.Fatalf("workflows.Check(%s): %v", tc.name, err)
			}
			if !rep.OK || rep.Summary.Errors != 0 || rep.Summary.Warnings != 0 {
				t.Fatalf("%s workflows.Check failed: ok=%v summary=%+v findings=%+v", tc.name, rep.OK, rep.Summary, rep.Findings)
			}
			if rep.Summary.Workflows != 2 || rep.Summary.CoverageFull != 2 {
				t.Fatalf("unexpected %s workflow summary: %+v", tc.name, rep.Summary)
			}
		})
	}

	for _, tc := range []struct {
		name string
		api  bool
	}{
		{name: "startapp_bare", api: false},
		{name: "startapp_api", api: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dest := filepath.Join(t.TempDir(), tc.name)
			if err := Project(dest, "example.com/"+tc.name); err != nil {
				t.Fatal(err)
			}
			appDest := filepath.Join(dest, "apps", "items")
			var err error
			if tc.api {
				err = AppWithAPI(appDest, "items")
			} else {
				err = App(appDest, "items")
			}
			if err != nil {
				t.Fatal(err)
			}
			rep, err := workflows.Check(workflows.CheckOptions{
				Dir:       dest,
				Strict:    false,
				CheckDocs: true,
			})
			if err != nil {
				t.Fatalf("workflows.Check(%s): %v", tc.name, err)
			}
			if !rep.OK || rep.Summary.Errors != 0 {
				t.Fatalf("%s workflows.Check failed with stale docs or errors: ok=%v summary=%+v findings=%+v", tc.name, rep.OK, rep.Summary, rep.Findings)
			}
		})
	}
}

func TestStartProjectE2ESkipsCleanlyWithoutChrome(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "e2eskip")
	if err := Project(dest, "example.com/e2eskip"); err != nil {
		t.Fatal(err)
	}

	run := func(envOverride map[string]string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(envOverride)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
		return string(out)
	}

	baseEnv := map[string]string{"GOWORK": "off"}
	edits := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		edits = append(edits, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(baseEnv, edits...)
	run(baseEnv, "mod", "tidy")

	// Simulate headless CI without Chrome: go test ./... must still pass and skip TestE2EHome with an actionable hint.
	out := run(map[string]string{
		"GOWORK":              "off",
		"CICADEL_CHROME_PATH": filepath.Join(t.TempDir(), "missing-chrome"),
	}, "test", "-v", "./...")
	if !strings.Contains(out, "--- SKIP: TestE2EHome") || !strings.Contains(out, "cicadel e2e install") {
		t.Fatalf("expected TestE2EHome to skip with install hint when Chrome is absent:\n%s", out)
	}
}
