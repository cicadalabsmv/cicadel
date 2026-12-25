package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/internal/verify"
)

func TestCRUDAppValidation(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	if err := AppWithCRUD(filepath.Join(outside, "tasks"), "tasks", "Task"); err == nil {
		t.Fatal("expected error outside standard project")
	}

	proj := filepath.Join(t.TempDir(), "proj")
	if err := Project(proj, "example.com/validation"); err != nil {
		t.Fatal(err)
	}
	for _, badApp := range []string{"BadName", "type", "../escape", "1app"} {
		if err := AppWithCRUD(filepath.Join(proj, "apps", "bad"), badApp, "Task"); err == nil {
			t.Fatalf("accepted invalid app name %q", badApp)
		}
	}
	for _, badModel := range []string{"", "task", "type", "Task-Item", "1Task"} {
		if err := AppWithCRUD(filepath.Join(proj, "apps", "tasks"), "tasks", badModel); err == nil {
			t.Fatalf("accepted invalid model name %q", badModel)
		}
	}

	dest := filepath.Join(proj, "apps", "tasks")
	if err := AppWithCRUD(dest, "tasks", "Task"); err != nil {
		t.Fatalf("first AppWithCRUD: %v", err)
	}
	if err := AppWithCRUD(dest, "tasks", "Task"); err == nil {
		t.Fatal("expected non-overwrite error on duplicate AppWithCRUD")
	}
}

func TestCRUDAppGeneratedProject(t *testing.T) {
	isolatedProject(t, testCRUDAppGeneratedProject)
}

func testCRUDAppGeneratedProject(t *testing.T, cli string) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	fixture := apptest.NewDatabase(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "crudproj")
	if err := Project(dest, "example.com/crudproj"); err != nil {
		t.Fatal(err)
	}
	// Verify project.Deps is generated and gofmt-clean.
	for _, rel := range []string{"project/deps.go", "project/apps.go", "project/application.go", "project/admin.go", "project/api.go"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}

	startapp := exec.CommandContext(t.Context(), cli, "startapp", "tasks", "--crud", "Task")
	startapp.Dir = dest
	if out, err := startapp.CombinedOutput(); err != nil {
		t.Fatalf("startapp --crud: %v\n%s", err, out)
	}

	if out, err := exec.Command("gofmt", "-l", dest).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("gofmt -l: %s %v", out, err)
	}

	// Verify single-point registration in project/apps.go and absence of legacy urls.go.
	appsBytes, err := os.ReadFile(filepath.Join(dest, "project", "apps.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(appsBytes), "tasks.New(tasks.Deps{") {
		t.Fatalf("project/apps.go missing tasks.New(tasks.Deps{...}):\n%s", appsBytes)
	}
	if _, err := os.Stat(filepath.Join(dest, "apps", "tasks", "urls.go")); !os.IsNotExist(err) {
		t.Fatal("crud scaffold should not emit redundant apps/tasks/urls.go")
	}
	viewsBytes, err := os.ReadFile(filepath.Join(dest, "apps", "tasks", "views.go"))
	if err != nil {
		t.Fatal(err)
	}
	viewsSrc := string(viewsBytes)
	if !strings.Contains(viewsSrc, "views.NewResource(") || !strings.Contains(viewsSrc, "admin.RegisterResource(") {
		t.Fatalf("crud views.go must use views.NewResource and admin.RegisterResource:\n%s", viewsSrc)
	}
	if strings.Contains(viewsSrc, "admin.Register(") {
		t.Fatalf("crud views.go must not use manual admin.Register:\n%s", viewsSrc)
	}

	// Add a small admin integration check to confirm deps.Admin wired Task in /admin/tasks/.
	adminTest := `package tasks_test

import (
	"net/http"
	"testing"

	"example.com/crudproj/project"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
)

func TestTaskAdminWiredViaDeps(t *testing.T) {
	h := apptest.StartProject(t, project.Build)
	service := accountstest.NewService(t, h.DB)
	super := h.NewClient()
	accountstest.LoginSuperuser(t, super, service, "admin@example.test", "strong-password-admin")
	super.Get(t, "/admin/tasks/").Status(t, http.StatusOK).Contains(t, "Tasks")
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps", "tasks", "admin_integration_test.go"), []byte(adminTest), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GOWORK", "off")
	t.Setenv("DATABASE_URL", fixture.URL)
	t.Setenv("CICADEL_TEST_DATABASE_URL", dsn)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_ALLOWED_HOSTS", "localhost,127.0.0.1,testserver")

	run := func(envOverride map[string]string, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(envOverride)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return string(out)
	}

	edits := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		edits = append(edits, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(nil, "go", edits...)
	run(nil, "go", "mod", "tidy")
	manage := buildManage(t, dest)

	// Offline makemigrations, check --skip-db, routes --json, and describe --json work with Deps.DB == nil.
	run(map[string]string{"DATABASE_URL": ""}, manage, "makemigrations", "tasks", "--check")
	run(map[string]string{"DATABASE_URL": ""}, manage, "check", "--skip-db")
	offlineRoutes := run(map[string]string{"DATABASE_URL": ""}, manage, "routes", "--json")
	if !strings.Contains(offlineRoutes, `"/tasks/"`) || !strings.Contains(offlineRoutes, `"/tasks/{id}"`) {
		t.Fatalf("offline manage.go routes --json missing web CRUD routes:\n%s", offlineRoutes)
	}
	offlineDescribe := run(map[string]string{"DATABASE_URL": ""}, manage, "describe", "--json")
	if !strings.Contains(offlineDescribe, `"/tasks/"`) {
		t.Fatalf("offline manage.go describe --json missing web CRUD routes:\n%s", offlineDescribe)
	}

	// Apply migrations and run full test suite.
	run(nil, manage, "migrate")
	run(nil, "go", "test", "-race", "-count=1", "./...")

	// Closed-loop verify.Run --strict must pass all stages cleanly with zero skipped tests.
	report, err := verify.Run(t.Context(), verify.Options{Dir: dest, Strict: true})
	if err != nil {
		t.Fatalf("verify.Run: %v", err)
	}
	if !report.OK {
		t.Fatalf("verify.Run failed: %+v", report)
	}
	for _, st := range report.Stages {
		if st.Status != "ok" {
			t.Fatalf("verify stage %s status = %q, want ok (report=%+v)", st.Name, st.Status, report)
		}
	}
	verifyCmd := exec.CommandContext(t.Context(), cli, "verify", "--strict", "--json")
	verifyCmd.Dir = dest
	verifyCmd.Env = commandEnv(nil)
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		t.Fatalf("cicadel verify --strict --json failed: %v\n%s", err, out)
	}
}

func TestFullstackAppGeneratedProject(t *testing.T) {
	isolatedProject(t, testFullstackAppGeneratedProject)
}

func testFullstackAppGeneratedProject(t *testing.T, cli string) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	fixture := apptest.NewDatabase(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "fullstackproj")
	if err := Project(dest, "example.com/fullstackproj"); err != nil {
		t.Fatal(err)
	}

	startapp := exec.CommandContext(t.Context(), cli, "startapp", "items", "--fullstack", "Item")
	startapp.Dir = dest
	if out, err := startapp.CombinedOutput(); err != nil {
		t.Fatalf("startapp --fullstack: %v\n%s", err, out)
	}

	if out, err := exec.Command("gofmt", "-l", dest).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("gofmt -l: %s %v", out, err)
	}

	// Verify canonical bridge wiring: views.NewResource + admin.RegisterResource +
	// api.RegisterWebResource mounted on deps.API, with no duplicated project/api.go wiring.
	fsViewsBytes, err := os.ReadFile(filepath.Join(dest, "apps", "items", "views.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fsViewsBytes), "views.NewResource(") || !strings.Contains(string(fsViewsBytes), "admin.RegisterResource(") {
		t.Fatalf("fullstack views.go must use views.NewResource and admin.RegisterResource:\n%s", fsViewsBytes)
	}
	if strings.Contains(string(fsViewsBytes), "admin.Register(") {
		t.Fatalf("fullstack views.go must not use manual admin.Register:\n%s", fsViewsBytes)
	}
	fsAPIBytes, err := os.ReadFile(filepath.Join(dest, "apps", "items", "api.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fsAPIBytes), "api.RegisterWebResource(") || strings.Contains(string(fsAPIBytes), "api.RegisterResource(") {
		t.Fatalf("fullstack api.go must use api.RegisterWebResource instead of manual api.RegisterResource:\n%s", fsAPIBytes)
	}
	fsAppBytes, err := os.ReadFile(filepath.Join(dest, "apps", "items", "app.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fsAppBytes), "API      *api.Registry") || !strings.Contains(string(fsAppBytes), "RegisterItemAPI(deps.API, res)") {
		t.Fatalf("fullstack app.go must mount API bridge on deps.API:\n%s", fsAppBytes)
	}
	projAPIBytes, err := os.ReadFile(filepath.Join(dest, "project", "api.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(projAPIBytes), "items.APIRegistry") {
		t.Fatalf("fullstack must not duplicate wiring into project/api.go:\n%s", projAPIBytes)
	}

	t.Setenv("GOWORK", "off")
	t.Setenv("DATABASE_URL", fixture.URL)
	t.Setenv("CICADEL_TEST_DATABASE_URL", dsn)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_ALLOWED_HOSTS", "localhost,127.0.0.1,testserver")

	run := func(program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(nil)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", program, args, err, out)
		}
		return string(out)
	}

	edits := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		edits = append(edits, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run("go", edits...)
	run("go", "mod", "tidy")
	manage := buildManage(t, dest)
	run(manage, "makemigrations", "items", "--check")
	run(manage, "migrate")
	run("go", "test", "-race", "-count=1", "./...")

	// OpenAPI write & check must work offline (with DATABASE_URL empty) and include /api/v1/items/.
	runOffline := func(program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), program, args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"DATABASE_URL": ""})
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v (offline): %v\n%s", program, args, err, out)
		}
		return string(out)
	}
	runOffline(manage, "openapi", "docs/openapi.json")
	runOffline(manage, "openapi", "docs/openapi.json", "--check")
	doc, err := os.ReadFile(filepath.Join(dest, "docs", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "/api/v1/items/") {
		t.Fatalf("OpenAPI document missing /api/v1/items/:\n%s", doc)
	}
	offlineRoutes := runOffline(manage, "routes", "--json")
	if !strings.Contains(offlineRoutes, `"/items/"`) || !strings.Contains(offlineRoutes, `"/api/v1/items/"`) {
		t.Fatalf("offline routes --json missing web or API routes:\n%s", offlineRoutes)
	}
	offlineDescribe := runOffline(manage, "describe", "--json")
	if !strings.Contains(offlineDescribe, `"/items/"`) || !strings.Contains(offlineDescribe, `"/api/v1/items/"`) {
		t.Fatalf("offline describe --json missing web or API routes:\n%s", offlineDescribe)
	}

	report, err := verify.Run(t.Context(), verify.Options{Dir: dest, Strict: true})
	if err != nil {
		t.Fatalf("verify.Run: %v", err)
	}
	if !report.OK {
		t.Fatalf("verify.Run failed: %+v", report)
	}
	for _, st := range report.Stages {
		if st.Status != "ok" {
			t.Fatalf("verify stage %s status = %q, want ok (report=%+v)", st.Name, st.Status, report)
		}
	}
	verifyCmd := exec.CommandContext(t.Context(), cli, "verify", "--strict", "--json")
	verifyCmd.Dir = dest
	verifyCmd.Env = commandEnv(nil)
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		t.Fatalf("cicadel verify --strict --json failed: %v\n%s", err, out)
	}
}
