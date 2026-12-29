package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGeneratedOpenAPICommandAndRoutes(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "application")
	if err := Project(dest, "example.com/openapistarter"); err != nil {
		t.Fatal(err)
	}
	replacements := []string{"-replace=github.com/cicadalabsmv/cicadel=" + root}
	for _, name := range []string{"accounts", "formsets", "migrations", "querygen"} {
		replacements = append(replacements, "-replace=github.com/cicadalabsmv/cicadel/contrib/"+name+"="+filepath.Join(root, "contrib", name))
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dest
		cmd.Env = commandEnv(map[string]string{"GOWORK": "off", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false", "CICADEL_ALLOWED_HOSTS": "localhost", "DATABASE_URL": "postgres://cicadel:cicadel@localhost:5432/cicadel_test?sslmode=disable"})
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("go %v: %v\n%s", args, e, out)
		}
		return string(out)
	}
	run(append([]string{"mod", "edit"}, replacements...)...)
	run("mod", "tidy")
	run("run", "manage.go", "openapi", "docs/openapi.json")
	run("run", "manage.go", "openapi", "docs/openapi.json", "--check")
	data, err := os.ReadFile(filepath.Join(dest, "docs", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"openapi": "3.1.0"`) {
		t.Fatal(string(data))
	}
	source, err := os.ReadFile(filepath.Join(dest, "project", "urls.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "/api/v1/openapi.json") || !strings.Contains(string(source), "/api/v1/docs/") {
		t.Fatal("document routes absent")
	}
	consumerTest := `package project
import("bytes";"net/http";"net/http/httptest";"os";"strings";"testing";"github.com/cicadalabsmv/cicadel/pkg/urls")
func TestOpenAPIRoutes(t *testing.T){routes,err:=RootURLs();if err!=nil{t.Fatal(err)};router,err:=urls.New(routes...);if err!=nil{t.Fatal(err)};record:=httptest.NewRecorder();router.ServeHTTP(record,httptest.NewRequest(http.MethodGet,"/api/v1/openapi.json",nil));committed,err:=os.ReadFile("../docs/openapi.json");if err!=nil{t.Fatal(err)};if record.Code!=200||!bytes.Equal(record.Body.Bytes(),committed){t.Fatal(record.Code,record.Body.String())};record=httptest.NewRecorder();router.ServeHTTP(record,httptest.NewRequest(http.MethodGet,"/api/v1/docs/",nil));if record.Code!=200||strings.Contains(record.Body.String(),"<script"){t.Fatal(record.Code,record.Body.String())}}
`
	if err := os.WriteFile(filepath.Join(dest, "project", "openapi_integration_test.go"), []byte(consumerTest), 0600); err != nil {
		t.Fatal(err)
	}
	run("test", "-timeout=5m", "./project", "-run", "^(TestOpenAPIRoutes|TestHome)$")
}
