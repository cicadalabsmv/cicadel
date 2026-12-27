package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStartProjectWithGeneratedProject(t *testing.T) {
	parallelProject(t)
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "harnessconsumer")
	if err := Project(dest, "example.com/harnessconsumer"); err != nil {
		t.Fatal(err)
	}

	const harnessTest = `package project_test

import (
	"net/http"
	"testing"

	"example.com/harnessconsumer/project"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
)

func TestGeneratedProjectWithStartProjectAndSmoke(t *testing.T) {
	h := apptest.StartProject(t, project.Build)
	service := accountstest.NewService(t, h.DB)

	// Default LoginRequiredMiddleware protects "/" while allowing "/accounts/login".
	anonClient := h.NewClient()
	anonClient.Get(t, "/").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login")
	anonClient.Get(t, "/accounts/login").Status(t, http.StatusOK)

	userClient := h.NewClient()
	accountstest.CreateAndLogin(t, userClient, service, "reader@example.com", "strong-password-1")
	userClient.Get(t, "/").Status(t, http.StatusOK).Contains(t, "Application started.")
	userClient.Get(t, "/admin/").Status(t, http.StatusForbidden)

	superClient := h.NewClient()
	accountstest.LoginSuperuser(t, superClient, service, "admin@example.com", "strong-password-2")
	superClient.Get(t, "/admin/").Status(t, http.StatusOK)

	opts := apptest.DefaultSmokeOptions()
	opts.MaxDepth = 1
	opts.MaxPages = 20
	opts.IgnorePrefixes = []string{"/api/", "/accounts/logout"}
	apptest.AssertSiteSmokeWithOptions(t, superClient, opts, "/", "/accounts", "/admin/")
}
`
	if err := os.WriteFile(filepath.Join(dest, "project", "harness_integration_test.go"), []byte(harnessTest), 0644); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{
			"GOWORK":                    "off",
			"CICADEL_TEST_DATABASE_URL": dsn,
		})
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}

	edits := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, name := range []string{"accounts", "formsets", "migrations", "querygen"} {
		edits = append(edits, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+name+"="+filepath.Join(root, "contrib", name))
	}
	run(edits...)
	run("mod", "tidy")
	run("test", "-race", "-v", "./project", "-run", "TestGeneratedProjectWithStartProjectAndSmoke")
}
