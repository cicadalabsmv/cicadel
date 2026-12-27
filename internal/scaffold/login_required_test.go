package scaffold

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/management"
)

func TestStartProjectLoginRequiredDefaultOptOutAndDisable(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "authdefault")
	if err := Project(dest, "example.com/authdefault"); err != nil {
		t.Fatal(err)
	}

	const defaultAndOptOutTest = `package project_test

import (
	"net/http"
	"testing"

	"example.com/authdefault/project"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

func TestStarterLoginRequiredDefaults(t *testing.T) {
	h := apptest.StartProject(t, project.Build)
	service := accountstest.NewService(t, h.DB)

	anon := h.NewClient()
	// Starter routes require authentication by default.
	anon.Get(t, "/").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login")
	anon.Get(t, "/api/v1/openapi.json").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Fapi%2Fv1%2Fopenapi.json")
	anon.Get(t, "/api/v1/docs/").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Fapi%2Fv1%2Fdocs%2F")
	anon.Get(t, "/admin/").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Fadmin%2F")
	anon.Get(t, "/accounts").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Faccounts")

	// Built-in anonymous account pages and static assets remain accessible.
	anon.Get(t, "/accounts/login").Status(t, http.StatusOK)
	anon.Get(t, "/accounts/recover").Status(t, http.StatusOK)
	cssURL, err := h.App.Static().URL("project", "app.css")
	if err != nil {
		t.Fatal(err)
	}
	anon.Get(t, cssURL).Status(t, http.StatusOK)

	// Unmatched paths and wrong API methods fall through to 404/405 handlers.
	anon.Get(t, "/missing-page").Status(t, http.StatusNotFound)
	anon.Get(t, "/api/v1/missing").Status(t, http.StatusNotFound).JSON(t, ` + "`" + `{"code":"not_found","message":"Not found"}` + "`" + `)
	anon.Delete(t, "/api/v1/openapi.json", nil).Status(t, http.StatusMethodNotAllowed).JSON(t, ` + "`" + `{"code":"method_not_allowed","message":"Method not allowed"}` + "`" + `)

	// Signed-in users can access starter routes.
	user := h.NewClient()
	accountstest.CreateAndLogin(t, user, service, "member@example.test", "strong-password-1")
	user.Get(t, "/").Status(t, http.StatusOK).Contains(t, "Application started.")
	user.Get(t, "/api/v1/openapi.json").Status(t, http.StatusOK)
	user.Get(t, "/api/v1/docs/").Status(t, http.StatusOK)
	user.Get(t, "/accounts").Status(t, http.StatusOK)
}
`
	if err := os.WriteFile(filepath.Join(dest, "project", "login_required_default_test.go"), []byte(defaultAndOptOutTest), 0o600); err != nil {
		t.Fatal(err)
	}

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

	baseEnv := map[string]string{
		"GOWORK":                 "off",
		"CICADEL_DEBUG":          "true",
		"CICADEL_SECURE_COOKIES": "false",
		"CICADEL_ALLOWED_HOSTS":  "localhost,127.0.0.1,testserver",
	}
	edits := []string{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, m := range []string{"accounts", "formsets", "migrations", "querygen"} {
		edits = append(edits, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+m+"="+filepath.Join(root, "contrib", m))
	}
	run(baseEnv, "go", edits...)
	run(baseEnv, "go", "mod", "tidy")
	run(baseEnv, "go", "test", "-race", "./project", "-run", "TestStarterLoginRequiredDefaults|TestHome")

	// Mark "/" with urls.LoginNotRequired and verify both HTTP behavior and
	// manage.go routes --json / describe --json report login_not_required.
	urlsPath := filepath.Join(dest, "project", "urls.go")
	urlsBytes, err := os.ReadFile(urlsPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedURLs := strings.Replace(string(urlsBytes), `urls.Path("GET", "/", "home",`, `urls.LoginNotRequired(urls.Path("GET", "/", "home",`, 1)
	updatedURLs = strings.Replace(updatedURLs, `response.Error(w, 500)
			}
		}),`, `response.Error(w, 500)
			}
		})),`, 1)
	if updatedURLs == string(urlsBytes) {
		t.Fatalf("failed to wrap home route with LoginNotRequired:\n%s", urlsBytes)
	}
	if err := os.WriteFile(urlsPath, []byte(updatedURLs), 0o600); err != nil {
		t.Fatal(err)
	}

	manage := buildManage(t, dest)
	offlineEnv := map[string]string{
		"GOWORK":                 "off",
		"DATABASE_URL":           "",
		"CICADEL_DEBUG":          "true",
		"CICADEL_SECURE_COOKIES": "false",
		"CICADEL_ALLOWED_HOSTS":  "localhost,127.0.0.1,testserver",
	}
	routesJSON := run(offlineEnv, manage, "routes", "--json")
	var routes []management.RouteReport
	if err := json.Unmarshal([]byte(routesJSON), &routes); err != nil {
		t.Fatalf("decode routes --json: %v\n%s", err, routesJSON)
	}
	var homePublic, openAPIProtected bool
	for _, r := range routes {
		if r.Name == "home" && r.LoginNotRequired {
			homePublic = true
		}
		if r.Name == "api:openapi" && !r.LoginNotRequired {
			openAPIProtected = true
		}
	}
	if !homePublic || !openAPIProtected {
		t.Fatalf("unexpected routes --json login_not_required flags: homePublic=%v openAPIProtected=%v\n%s", homePublic, openAPIProtected, routesJSON)
	}

	describeJSON := run(offlineEnv, manage, "describe", "--json")
	var manifest management.ProjectManifest
	if err := json.Unmarshal([]byte(describeJSON), &manifest); err != nil {
		t.Fatalf("decode describe --json: %v\n%s", err, describeJSON)
	}
	foundHomeInDescribe := false
	for _, r := range manifest.Routes {
		if r.Name == "home" && r.LoginNotRequired {
			foundHomeInDescribe = true
		}
	}
	if !foundHomeInDescribe {
		t.Fatalf("describe --json missing login_not_required on home:\n%s", describeJSON)
	}

	// Verify removing browser.LoginRequiredMiddleware("/accounts/login") cleanly
	// disables global login enforcement without breaking accounts, admin, or flash.
	appPath := filepath.Join(dest, "project", "application.go")
	appBytes, err := os.ReadFile(appPath)
	if err != nil {
		t.Fatal(err)
	}
	disabledApp := strings.Replace(string(appBytes), `, browser.LoginRequiredMiddleware("/accounts/login")`, "", 1)
	if disabledApp == string(appBytes) {
		t.Fatalf("project/application.go did not contain expected LoginRequiredMiddleware wiring:\n%s", appBytes)
	}
	if err := os.WriteFile(appPath, []byte(disabledApp), 0o600); err != nil {
		t.Fatal(err)
	}
	const disableTest = `package project_test

import (
	"net/http"
	"testing"

	"example.com/authdefault/project"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

func TestDisabledLoginRequiredMiddleware(t *testing.T) {
	h := apptest.StartProject(t, project.Build)
	service := accountstest.NewService(t, h.DB)

	anon := h.NewClient()
	// Without global LoginRequiredMiddleware, starter routes are accessible anonymously...
	anon.Get(t, "/").Status(t, http.StatusOK).Contains(t, "Application started.")
	anon.Get(t, "/api/v1/openapi.json").Status(t, http.StatusOK)
	// ...while accounts and admin retain their own protection.
	anon.Get(t, "/accounts").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Faccounts")
	anon.Get(t, "/admin/").Status(t, http.StatusSeeOther).Header(t, "Location", "/accounts/login?next=%2Fadmin%2F")

	super := h.NewClient()
	accountstest.LoginSuperuser(t, super, service, "admin@example.test", "strong-password-admin")
	super.Get(t, "/admin/").Status(t, http.StatusOK)
	super.Get(t, "/accounts").Status(t, http.StatusOK)
}
`
	if err := os.Remove(filepath.Join(dest, "project", "login_required_default_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "project", "login_required_disabled_test.go"), []byte(disableTest), 0o600); err != nil {
		t.Fatal(err)
	}
	run(baseEnv, "go", "test", "-race", "./project", "-run", "TestDisabledLoginRequiredMiddleware|TestHome")
}
