package verify

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/internal/scaffold"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeMinimalProject(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goMod := "module example.com/minimal\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.6.0\n\n" +
		"replace github.com/cicadalabsmv/cicadel => " + root + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/accounts => " + filepath.Join(root, "contrib/accounts") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/migrations => " + filepath.Join(root, "contrib/migrations") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/querygen => " + filepath.Join(root, "contrib/querygen") + "\n"
	writeTestFile(t, filepath.Join(dir, "go.mod"), goMod)
	writeTestFile(t, filepath.Join(dir, "hello.templ"), "package minimal\n\ntempl Hello(name string) {\n\t<p>{ name }</p>\n}\n")
	writeTestFile(t, filepath.Join(dir, "hello_test.go"), "package minimal\n\nimport \"testing\"\n\nfunc TestHello(t *testing.T) {\n\t_ = Hello(\"world\")\n}\n")
	if err := uic.Generate(dir, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %s %v", out, err)
	}
	if err := os.Remove(filepath.Join(dir, "hello_templ.go")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestVerifyAutoBuildsCheckOnlyAndFast(t *testing.T) {
	dir := makeMinimalProject(t)

	// --check-only detects missing _templ.go without writing it.
	report, err := Run(t.Context(), Options{Dir: dir, CheckOnly: true, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	if report.OK {
		t.Fatalf("expected check-only to fail on missing _templ.go: %+v", report)
	}
	if len(report.Diagnostics) == 0 || report.Diagnostics[0].Stage != "ui_build" || report.Diagnostics[0].Code != "UI_STALE" || report.Diagnostics[0].Command != "go tool cicadel ui build" {
		t.Fatalf("unexpected diagnostics: %+v", report.Diagnostics)
	}
	if _, err := os.Stat(filepath.Join(dir, "hello_templ.go")); !os.IsNotExist(err) {
		t.Fatal("check-only wrote generated file")
	}

	// Default verify auto-builds _templ.go and passes all stages (--fast skips tests).
	report, err = Run(t.Context(), Options{Dir: dir, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK {
		t.Fatalf("expected verify --fast to pass: %+v", report)
	}
	if len(report.Stages) != 7 || report.Stages[0].Status != "ok" || report.Stages[2].Name != "workflow_specs" || report.Stages[2].Status != "ok" || report.Stages[6].Name != "tests" || report.Stages[6].Status != "skipped" {
		t.Fatalf("unexpected stages: %+v", report.Stages)
	}

	// Full verify runs tests and passes.
	report, err = Run(t.Context(), Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK || report.Stages[6].Status != "ok" {
		t.Fatalf("expected full verify to pass: %+v", report)
	}
}

func TestVerifyParsesVetAndTestFailuresAndRedactsSecrets(t *testing.T) {
	dir := makeMinimalProject(t)
	if err := uic.Generate(dir, false); err != nil {
		t.Fatal(err)
	}

	// Inject a vet diagnostic.
	writeTestFile(t, filepath.Join(dir, "vetbad.go"), "package minimal\n\nimport \"fmt\"\n\nfunc badVet() string {\n\treturn fmt.Sprintf(\"%d\", \"not-an-int\")\n}\n")
	report, err := Run(t.Context(), Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if report.OK {
		t.Fatal("expected vet failure")
	}
	if report.Stages[3].Name != "compile_vet" || report.Stages[3].Status != "failed" || report.Stages[6].Status != "skipped" {
		t.Fatalf("unexpected stages on vet failure: %+v", report.Stages)
	}
	var foundVet bool
	for _, d := range report.Diagnostics {
		if d.Stage == "compile_vet" && d.File == "vetbad.go" && d.Line == 6 {
			foundVet = true
		}
	}
	if !foundVet {
		t.Fatalf("missing compile_vet diagnostic for vetbad.go: %+v", report.Diagnostics)
	}

	// Fix vet, fail test with secret values in env and .env.
	if err := os.Remove(filepath.Join(dir, "vetbad.go")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CICADEL_SECRET_KEY", "super-secret-signing-key-value")
	t.Setenv("DATABASE_URL", "postgres://dbuser:super-secret-db-pass@127.0.0.1:5432/appdb?sslmode=disable")
	writeTestFile(t, filepath.Join(dir, "fail_test.go"), "package minimal\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestLeakAndFail(t *testing.T) {\n\tt.Fatalf(\"boom key=%s db=%s\", os.Getenv(\"CICADEL_SECRET_KEY\"), os.Getenv(\"DATABASE_URL\"))\n}\n")

	report, err = Run(t.Context(), Options{Dir: dir, Tests: []string{"."}})
	if err != nil {
		t.Fatal(err)
	}
	if report.OK {
		t.Fatal("expected test failure")
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"super-secret-signing-key-value", "super-secret-db-pass"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("verify report leaked secret %q:\n%s", secret, raw)
		}
	}
	var found bool
	for _, d := range report.Diagnostics {
		if d.Stage == "tests" && d.Code == "tests:failed" {
			found = true
			if d.File != "fail_test.go" || !strings.Contains(d.Command, "TestLeakAndFail") {
				t.Fatalf("unexpected test failure diagnostic: %+v", d)
			}
		}
	}
	if !found {
		t.Fatalf("missing tests:failed diagnostic: %+v", report.Diagnostics)
	}
	var textBuf bytes.Buffer
	if err := FormatText(&textBuf, report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(textBuf.String(), "verify: failed") {
		t.Fatalf("unexpected text output:\n%s", textBuf.String())
	}
}

func TestGeneratedProjectCodegenEndToEnd(t *testing.T) {
	t.Parallel()
	fixture := postgres.New(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "genapp")
	if err := scaffold.Project(dest, "example.com/genapp"); err != nil {
		t.Fatal(err)
	}
	if err := scaffold.AppWithAPI(filepath.Join(dest, "apps", "items"), "items"); err != nil {
		t.Fatal(err)
	}
	// Add a custom exported ui.Definition component to verify `cicadel ui list --json`.
	writeTestFile(t, filepath.Join(dest, "project", "components.go"), `package project

import (
	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type BannerProps struct {
	Heading string
	Tone    string
}

type BannerSlots struct {
	Actions ui.Content
}

var Banner = ui.Definition[BannerProps, BannerSlots]{
	Name: "project:banner",
	Body: func(BannerProps, BannerSlots) templ.Component { return templ.NopComponent },
}
`)

	env := append(os.Environ(),
		"GOWORK=off",
		"CICADEL_DEBUG=true",
		"CICADEL_SECURE_COOKIES=false",
		"CICADEL_SECRET_KEY=generated-project-secret-key-987654",
		"DATABASE_URL="+fixture.URL,
	)
	runGo := func(args ...string) ([]byte, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = env
		return cmd.CombinedOutput()
	}

	replaces := []string{
		"mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel=" + root,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts"),
	}
	if out, err := runGo(replaces...); err != nil {
		t.Fatalf("go mod edit: %s %v", out, err)
	}
	if out, err := runGo("mod", "tidy"); err != nil {
		t.Fatalf("go mod tidy: %s %v", out, err)
	}

	// 1. manage.go routes --json (live DB and --skip-db)
	routesOut, err := runGo("run", "manage.go", "routes", "--json")
	if err != nil {
		t.Fatalf("routes --json: %s %v", routesOut, err)
	}
	var routes []management.RouteReport
	if err := json.Unmarshal(routesOut, &routes); err != nil {
		t.Fatalf("decode routes: %v\n%s", err, routesOut)
	}
	if len(routes) == 0 {
		t.Fatal("expected routes in generated project")
	}

	// Offline routes --skip-db without DATABASE_URL must also succeed cleanly.
	offlineCmd := exec.Command("go", "run", "manage.go", "routes", "--skip-db", "--json")
	offlineCmd.Dir = dest
	offlineCmd.Env = append(os.Environ(), "GOWORK=off", "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "DATABASE_URL=")
	if out, err := offlineCmd.CombinedOutput(); err != nil {
		t.Fatalf("routes --skip-db --json: %s %v", out, err)
	}

	// 2. manage.go apps --json
	appsOut, err := runGo("run", "manage.go", "apps", "--json")
	if err != nil {
		t.Fatalf("apps --json: %s %v", appsOut, err)
	}
	var apps []management.AppReport
	if err := json.Unmarshal(appsOut, &apps); err != nil {
		t.Fatalf("decode apps: %v\n%s", err, appsOut)
	}
	if len(apps) < 4 {
		t.Fatalf("expected >=4 apps, got %d", len(apps))
	}

	// 3. manage.go describe --json (including secret redaction)
	descOut, err := runGo("run", "manage.go", "describe", "--json")
	if err != nil {
		t.Fatalf("describe --json: %s %v", descOut, err)
	}
	if strings.Contains(string(descOut), "generated-project-secret-key-987654") {
		t.Fatalf("describe --json leaked CICADEL_SECRET_KEY:\n%s", descOut)
	}
	var manifest management.ProjectManifest
	if err := json.Unmarshal(descOut, &manifest); err != nil {
		t.Fatalf("decode describe: %v\n%s", err, descOut)
	}
	if manifest.Module != "example.com/genapp" || manifest.API == nil || len(manifest.Models) != 1 || manifest.Models[0].App != "items" {
		t.Fatalf("unexpected describe manifest: %+v", manifest)
	}

	// 4. cicadel ui list --json
	uiListOut, err := runGo("tool", "cicadel", "ui", "list", "--json")
	if err != nil {
		t.Fatalf("ui list --json: %s %v", uiListOut, err)
	}
	var comps []uic.ComponentInfo
	if err := json.Unmarshal(uiListOut, &comps); err != nil {
		t.Fatalf("decode ui list: %v\n%s", err, uiListOut)
	}
	var banner *uic.ComponentInfo
	var hasKit bool
	for i := range comps {
		if comps[i].Name == "project:banner" {
			banner = &comps[i]
		}
		if comps[i].Package == "github.com/cicadalabsmv/cicadel/pkg/ui/kit" && comps[i].Name == "kit:app_shell" {
			hasKit = true
		}
	}
	if banner == nil || len(banner.Props) != 2 || len(banner.Slots) != 1 || !hasKit {
		t.Fatalf("unexpected ui list components: %+v", comps)
	}

	// 5. cicadel verify --json BEFORE makemigrations: must catch unmigrated items model.
	verifyCmd := exec.Command("go", "tool", "cicadel", "verify", "--json")
	verifyCmd.Dir = dest
	verifyCmd.Env = env
	var verifyStdout, verifyStderr bytes.Buffer
	verifyCmd.Stdout = &verifyStdout
	verifyCmd.Stderr = &verifyStderr
	vErr := verifyCmd.Run()
	if vErr == nil {
		t.Fatalf("expected verify --json to fail before makemigrations:\n%s", verifyStdout.String())
	}
	var beforeReport Report
	if err := json.Unmarshal(verifyStdout.Bytes(), &beforeReport); err != nil {
		t.Fatalf("decode verify --json: %v\nstdout=%s\nstderr=%s", err, verifyStdout.String(), verifyStderr.String())
	}
	if beforeReport.OK {
		t.Fatalf("expected OK=false: %+v", beforeReport)
	}
	var hasMigDiag bool
	for _, d := range beforeReport.Diagnostics {
		if d.Stage == "migrations_check" && d.Code == "migrations:unmigrated_changes" && strings.Contains(d.Command, "makemigrations items") {
			hasMigDiag = true
		}
	}
	if !hasMigDiag {
		t.Fatalf("expected migrations:unmigrated_changes diagnostic, got %+v", beforeReport.Diagnostics)
	}

	// Generate and apply migrations, then verify --json must succeed!
	if out, err := runGo("run", "manage.go", "makemigrations", "items", "--name", "initial"); err != nil {
		t.Fatalf("makemigrations items: %s %v", out, err)
	}
	if out, err := runGo("run", "manage.go", "migrate"); err != nil {
		t.Fatalf("migrate: %s %v", out, err)
	}

	verifyCmd2 := exec.Command("go", "tool", "cicadel", "verify", "--json")
	verifyCmd2.Dir = dest
	verifyCmd2.Env = env
	var verifyStdout2, verifyStderr2 bytes.Buffer
	verifyCmd2.Stdout = &verifyStdout2
	verifyCmd2.Stderr = &verifyStderr2
	if err := verifyCmd2.Run(); err != nil {
		t.Fatalf("verify --json after migrate failed: %v\nstdout=%s\nstderr=%s", err, verifyStdout2.String(), verifyStderr2.String())
	}
	var afterReport Report
	if err := json.Unmarshal(verifyStdout2.Bytes(), &afterReport); err != nil {
		t.Fatalf("decode verify after migrate: %v\n%s", err, verifyStdout2.String())
	}
	if !afterReport.OK {
		t.Fatalf("expected OK=true after migrate: %+v", afterReport)
	}
	if len(afterReport.Stages) != 7 {
		t.Fatalf("expected 7 stages, got %+v", afterReport.Stages)
	}
	for _, st := range afterReport.Stages {
		if st.Status != "ok" {
			t.Fatalf("expected stage %s ok, got %+v", st.Name, st)
		}
	}
}

func TestGeneratedProjectCodegenOffline(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "offlineapp")
	if err := scaffold.Project(dest, "example.com/offlineapp"); err != nil {
		t.Fatal(err)
	}
	if err := scaffold.AppWithAPI(filepath.Join(dest, "apps", "items"), "items"); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dest, "project", "components.go"), `package project

import (
	"github.com/a-h/templ"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

type CardProps struct {
	Title string
}

var Card = ui.Definition[CardProps, ui.NoSlots]{
	Name: "project:card",
	Body: func(CardProps, ui.NoSlots) templ.Component { return templ.NopComponent },
}
`)

	env := append(os.Environ(),
		"GOWORK=off",
		"CICADEL_DEBUG=true",
		"CICADEL_SECURE_COOKIES=false",
		"CICADEL_SECRET_KEY=offline-secret-key-never-leak-123456",
		"DATABASE_URL=",
	)
	runGo := func(args ...string) ([]byte, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = env
		return cmd.CombinedOutput()
	}
	replaces := []string{
		"mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel=" + root,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts"),
	}
	if out, err := runGo(replaces...); err != nil {
		t.Fatalf("go mod edit: %s %v", out, err)
	}
	if out, err := runGo("mod", "tidy"); err != nil {
		t.Fatalf("go mod tidy: %s %v", out, err)
	}

	// routes --json works without DATABASE_URL via Introspection fallback.
	routesOut, err := runGo("run", "manage.go", "routes", "--json")
	if err != nil {
		t.Fatalf("routes --json without DB: %s %v", routesOut, err)
	}
	var routes []management.RouteReport
	if err := json.Unmarshal(routesOut, &routes); err != nil || len(routes) == 0 {
		t.Fatalf("routes json: %v\n%s", err, routesOut)
	}

	// apps --json
	appsOut, err := runGo("run", "manage.go", "apps", "--json")
	if err != nil {
		t.Fatalf("apps --json: %s %v", appsOut, err)
	}
	var apps []management.AppReport
	if err := json.Unmarshal(appsOut, &apps); err != nil || len(apps) < 4 {
		t.Fatalf("apps json: %v\n%s", err, appsOut)
	}

	// describe --json without DATABASE_URL reports offline mode and redacts secrets.
	descOut, err := runGo("run", "manage.go", "describe", "--json")
	if err != nil {
		t.Fatalf("describe --json without DB: %s %v", descOut, err)
	}
	if strings.Contains(string(descOut), "offline-secret-key-never-leak-123456") {
		t.Fatalf("describe --json leaked secret:\n%s", descOut)
	}
	var manifest management.ProjectManifest
	if err := json.Unmarshal(descOut, &manifest); err != nil {
		t.Fatalf("decode describe: %v\n%s", err, descOut)
	}
	if manifest.Migrations.Mode != "offline" || manifest.Migrations.DatabaseAvailable {
		t.Fatalf("expected offline migrations mode, got %+v", manifest.Migrations)
	}

	// ui list --json
	uiListOut, err := runGo("tool", "cicadel", "ui", "list", "--json")
	if err != nil {
		t.Fatalf("ui list --json: %s %v", uiListOut, err)
	}
	var comps []uic.ComponentInfo
	err = json.Unmarshal(uiListOut, &comps)
	var hasCard, hasKit bool
	for _, c := range comps {
		if c.Name == "project:card" {
			hasCard = true
		}
		if c.Package == "github.com/cicadalabsmv/cicadel/pkg/ui/kit" && c.Name == "kit:app_shell" {
			hasKit = true
		}
	}
	if err != nil || !hasCard || !hasKit {
		t.Fatalf("unexpected ui list: %v\n%s", err, uiListOut)
	}

	// verify --skip-db --fast --json catches unmigrated items model without DB.
	verifyCmd := exec.Command("go", "tool", "cicadel", "verify", "--skip-db", "--fast", "--json")
	verifyCmd.Dir = dest
	verifyCmd.Env = env
	var verifyStdout bytes.Buffer
	verifyCmd.Stdout = &verifyStdout
	if err := verifyCmd.Run(); err == nil {
		t.Fatalf("expected verify --skip-db --fast --json to fail before makemigrations:\n%s", verifyStdout.String())
	}
	var rep Report
	if err := json.Unmarshal(verifyStdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode verify: %v\n%s", err, verifyStdout.String())
	}
	if rep.OK || rep.Stages[4].Name != "migrations_check" || rep.Stages[4].Status != "failed" || rep.Stages[6].Status != "skipped" {
		t.Fatalf("unexpected verify report: %+v", rep)
	}
}

func TestAnalyzeTestOutputSkippedTestsAndStrict(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"pass","Package":"example.com/app","Test":"TestUnit"}`,
		`{"Action":"output","Package":"example.com/app","Test":"TestDBIntegration","Output":"    db_test.go:12: CICADEL_TEST_DATABASE_URL is not set\n"}`,
		`{"Action":"skip","Package":"example.com/app","Test":"TestDBIntegration"}`,
		`{"Action":"pass","Package":"example.com/app"}`,
	}, "\n")

	diags, stats, failed := analyzeTestOutput([]byte(stream), nil, []string{"./..."}, nil, false)
	if failed {
		t.Fatalf("expected non-strict mode to pass with warning, got failed=true")
	}
	if stats.Passed != 1 || stats.Failed != 0 || stats.Skipped != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic, got %+v", diags)
	}
	d := diags[0]
	if d.Stage != "tests" || d.Code != "tests:skipped" || d.Severity != "warning" {
		t.Fatalf("unexpected skipped diagnostic: %+v", d)
	}
	if !strings.Contains(d.Message, "1 test(s) skipped") || !strings.Contains(d.Message, "TestDBIntegration") {
		t.Fatalf("unexpected message: %q", d.Message)
	}
	if !strings.Contains(d.FixHint, "CICADEL_TEST_DATABASE_URL") || !strings.Contains(d.Command, "CICADEL_TEST_DATABASE_URL") {
		t.Fatalf("expected CICADEL_TEST_DATABASE_URL fix_hint and command, got %+v", d)
	}

	// Strict mode must fail with error severity.
	diagsStrict, _, failedStrict := analyzeTestOutput([]byte(stream), nil, []string{"./..."}, nil, true)
	if !failedStrict {
		t.Fatalf("expected strict mode to fail when tests are skipped")
	}
	if len(diagsStrict) != 1 || diagsStrict[0].Severity != "error" || diagsStrict[0].Code != "tests:skipped" {
		t.Fatalf("unexpected strict diagnostic: %+v", diagsStrict)
	}
}

func TestAnalyzeTestOutputCleanPass(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"pass","Package":"example.com/app","Test":"TestA"}`,
		`{"Action":"pass","Package":"example.com/app","Test":"TestB"}`,
		`{"Action":"pass","Package":"example.com/app"}`,
	}, "\n")

	diags, stats, failed := analyzeTestOutput([]byte(stream), nil, []string{"./..."}, nil, true)
	if failed {
		t.Fatalf("expected clean pass to succeed")
	}
	if stats.Passed != 2 || stats.Failed != 0 || stats.Skipped != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(diags) != 0 {
		t.Fatalf("expected no diagnostics for clean pass, got %+v", diags)
	}
}

func TestDatabaseURLEnvFromDotenv(t *testing.T) {
	t.Setenv("CICADEL_TEST_DATABASE_URL", "")

	// Only DATABASE_URL present: must NOT fall back.
	onlyMain := t.TempDir()
	writeTestFile(t, filepath.Join(onlyMain, ".env"), "DATABASE_URL=postgres://user:pass@localhost:5432/prod\n")
	if got, ok := testDatabaseURLEnv(onlyMain); ok || got != "" {
		t.Fatalf("must not fall back to DATABASE_URL, got (%q, %v)", got, ok)
	}

	// Explicit CICADEL_TEST_DATABASE_URL present: must be picked up.
	withTestDB := t.TempDir()
	writeTestFile(t, filepath.Join(withTestDB, ".env"), "DATABASE_URL=postgres://user:pass@localhost:5432/prod\nCICADEL_TEST_DATABASE_URL=postgres://user:pass@localhost:5432/test\n")
	got, ok := testDatabaseURLEnv(withTestDB)
	if !ok || got != "CICADEL_TEST_DATABASE_URL=postgres://user:pass@localhost:5432/test" {
		t.Fatalf("unexpected env entry: (%q, %v)", got, ok)
	}

	// Process env takes precedence over .env.
	t.Setenv("CICADEL_TEST_DATABASE_URL", "postgres://user:pass@localhost:5432/override")
	if got, ok := testDatabaseURLEnv(withTestDB); ok || got != "" {
		t.Fatalf("expected process env to take precedence, got (%q, %v)", got, ok)
	}
}

func TestSystemChecksMissingDotenvFixHint(t *testing.T) {
	const prodErr = "production requires secure cookies and explicit allowed hosts"

	t.Run("missing .env with .env.example suggests copying .env.example", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, ".env.example"), "CICADEL_DEBUG=true\n")
		d := systemChecksFailureDiagnostic(dir, []string{"check", "--json"}, prodErr)
		if d.Stage != "system_checks" || d.Code != "system_checks:failed" {
			t.Fatalf("unexpected diagnostic: %+v", d)
		}
		if !strings.Contains(d.FixHint, ".env.example") || !strings.Contains(d.FixHint, "--skip-db") {
			t.Fatalf("expected fix_hint mentioning .env.example and --skip-db, got %q", d.FixHint)
		}
		if d.Command != "cp .env.example .env && go tool cicadel verify --json" {
			t.Fatalf("unexpected command: %q", d.Command)
		}
	})

	t.Run("missing .env without .env.example suggests --skip-db", func(t *testing.T) {
		dir := t.TempDir()
		d := systemChecksFailureDiagnostic(dir, []string{"check", "--json"}, prodErr)
		if !strings.Contains(d.FixHint, ".env") || !strings.Contains(d.FixHint, "--skip-db") {
			t.Fatalf("expected fix_hint mentioning .env and --skip-db, got %q", d.FixHint)
		}
		if d.Command != "go tool cicadel verify --skip-db --json" {
			t.Fatalf("unexpected command: %q", d.Command)
		}
	})

	t.Run("existing .env does not emit missing-.env hint", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, ".env"), "CICADEL_DEBUG=false\n")
		writeTestFile(t, filepath.Join(dir, ".env.example"), "CICADEL_DEBUG=true\n")
		d := systemChecksFailureDiagnostic(dir, []string{"check", "--json"}, prodErr)
		if d.FixHint != "" {
			t.Fatalf("expected no missing-.env hint when .env exists, got %q", d.FixHint)
		}
		if d.Command != "go run manage.go check --json" {
			t.Fatalf("unexpected command: %q", d.Command)
		}
	})

	t.Run("fresh scaffold uses SQLite and deploy still requires configuration", func(t *testing.T) {
		root, err := filepath.Abs("../..")
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), "noenvapp")
		if err := scaffold.Project(dest, "example.com/noenvapp"); err != nil {
			t.Fatal(err)
		}
		// Avoid linking debug sections into the two temporary verify builds.
		if _, ok := os.LookupEnv("GOFLAGS"); !ok {
			t.Setenv("GOFLAGS", "-ldflags=-w")
		}
		t.Setenv("GOWORK", "off")
		for _, k := range []string{"CICADEL_DEBUG", "CICADEL_SECURE_COOKIES", "CICADEL_ALLOWED_HOSTS", "DATABASE_URL"} {
			prev, had := os.LookupEnv(k)
			_ = os.Unsetenv(k)
			t.Cleanup(func() {
				if had {
					_ = os.Setenv(k, prev)
				} else {
					_ = os.Unsetenv(k)
				}
			})
		}

		runGo := func(args ...string) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "go", args...)
			cmd.Dir = dest
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("go %v: %v\n%s", args, err, out)
			}
		}
		runGo("mod", "edit",
			"-replace=github.com/cicadalabsmv/cicadel="+root,
			"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"),
			"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"),
		)
		runGo("mod", "tidy")

		report, err := Run(t.Context(), Options{Dir: dest, Fast: true})
		if err != nil {
			t.Fatalf("verify.Run: %v", err)
		}
		if !report.OK {
			t.Fatalf("verify without .env: %+v", report)
		}
		report, err = Run(t.Context(), Options{Dir: dest, Fast: true, Deploy: true})
		if err != nil {
			t.Fatal(err)
		}
		if report.OK {
			t.Fatalf("expected verify.Run without .env to fail system_checks: %+v", report)
		}
		var found bool
		for _, d := range report.Diagnostics {
			if d.Stage == "system_checks" && strings.Contains(d.Message, prodErr) {
				found = true
				if !strings.Contains(d.FixHint, ".env.example") || !strings.Contains(d.Command, "cp .env.example .env") {
					t.Fatalf("expected .env fix_hint and command, got %+v", d)
				}
			}
		}
		if !found {
			t.Fatalf("expected system_checks production settings diagnostic, got %+v", report.Diagnostics)
		}
	})
}

func TestVerifyTSXDiagnostic(t *testing.T) {
	dir := makeMinimalProject(t)
	writeTestFile(t, filepath.Join(dir, "Unsafe.tsx"), "type Props = {}\nexport function Unsafe(p: Props) {\n  return <button onClick={handler}/>\n}")
	report, err := Run(t.Context(), Options{Dir: dir, Fast: true})
	if err != nil || report.OK || len(report.Diagnostics) == 0 {
		t.Fatalf("%+v %v", report, err)
	}
	d := report.Diagnostics[0]
	if d.File != "Unsafe.tsx" || d.Line != 3 || d.Column != 18 || d.Stage != "ui_build" || d.Code != "UI_TSX" || !strings.Contains(d.FixHint, "hx-post") || d.Command == "" {
		t.Fatalf("%+v", d)
	}
}

func TestVerifyWorkflowSpecsStageAndE2EStage(t *testing.T) {
	dir := makeMinimalProject(t)
	if err := uic.Generate(dir, false); err != nil {
		t.Fatal(err)
	}

	// Add an annotated workflow (no E2E test yet) and an unannotated route.
	writeTestFile(t, filepath.Join(dir, "routes.go"), `package minimal

import (
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

// cicadel:workflow ADMIN-01 role=admin cadence=daily
// As an admin, I want to view minimal status so that I can monitor health.
func handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func handleExtra(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func Routes() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/status", "minimal:status", handleStatus),
		urls.Path("GET", "/extra", "minimal:extra", handleExtra),
	}
}
`)

	// 1. Non-strict verify passes with warnings and reports workflows=1 covered=0.
	report, err := Run(t.Context(), Options{Dir: dir, Fast: true, CheckOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK {
		t.Fatalf("expected non-strict verify to pass with workflow warnings: %+v", report)
	}
	var wfStage *Stage
	for i := range report.Stages {
		if report.Stages[i].Name == "workflow_specs" {
			wfStage = &report.Stages[i]
		}
	}
	if wfStage == nil || wfStage.Status != "ok" || wfStage.Summary != "workflows=1 covered=0" {
		t.Fatalf("unexpected workflow_specs stage: %+v", wfStage)
	}
	var hasMissingSpec, hasUncovered bool
	for _, d := range report.Diagnostics {
		if d.Stage == "workflow_specs" && d.Code == "workflow:missing_spec" && d.Severity == "warning" {
			hasMissingSpec = true
		}
		if d.Stage == "workflow_specs" && d.Code == "workflow:uncovered_e2e" && d.Severity == "warning" {
			hasUncovered = true
		}
	}
	if !hasMissingSpec || !hasUncovered {
		t.Fatalf("expected workflow warnings in diagnostics: %+v", report.Diagnostics)
	}

	// 2. StrictWorkflows fails the workflow_specs stage.
	strictRep, err := Run(t.Context(), Options{Dir: dir, Fast: true, StrictWorkflows: true})
	if err != nil {
		t.Fatal(err)
	}
	if strictRep.OK {
		t.Fatalf("expected StrictWorkflows to fail: %+v", strictRep)
	}
	if strictRep.Stages[2].Name != "workflow_specs" || strictRep.Stages[2].Status != "failed" {
		t.Fatalf("expected failed workflow_specs stage: %+v", strictRep.Stages)
	}

	// 3. CICADEL_WORKFLOW_STRICT=1 also enforces strict workflow checks.
	t.Setenv("CICADEL_WORKFLOW_STRICT", "1")
	envStrictRep, err := Run(t.Context(), Options{Dir: dir, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	if envStrictRep.OK {
		t.Fatalf("expected CICADEL_WORKFLOW_STRICT=1 to fail: %+v", envStrictRep)
	}
	t.Setenv("CICADEL_WORKFLOW_STRICT", "")

	// 4. E2E stage runs with CICADEL_E2E_VIDEO=0 forced when opts.E2E=true and !opts.Fast.
	writeTestFile(t, filepath.Join(dir, "workflow_e2e_test.go"), `package minimal

import (
	"os"
	"testing"
)

// cicadel:e2e ADMIN-01
func TestWorkflowStatusE2E(t *testing.T) {
	if got := os.Getenv("CICADEL_E2E_VIDEO"); got != "0" && got != "" {
		t.Fatalf("expected CICADEL_E2E_VIDEO=0 or empty, got %q", got)
	}
}
`)
	// Set CICADEL_E2E_VIDEO=1 in parent env to ensure e2e_tests stage overrides it to 0.
	writeTestFile(t, filepath.Join(dir, "e2e", "check_test.go"), `package e2e

import (
	"os"
	"testing"
)

func TestDedicatedE2EDir(t *testing.T) {
	// When run via verify e2e_tests stage, CICADEL_E2E_VIDEO is forced to 0.
	if os.Getenv("CICADEL_E2E_VIDEO") == "1" {
		t.Fatalf("CICADEL_E2E_VIDEO must be forced to 0 during verify --e2e")
	}
}
`)
	t.Setenv("CICADEL_E2E_VIDEO", "1")
	e2eRep, err := Run(t.Context(), Options{Dir: dir, E2E: true, Tests: []string{"./e2e/..."}})
	if err != nil {
		t.Fatal(err)
	}
	var e2eStage *Stage
	for i := range e2eRep.Stages {
		if e2eRep.Stages[i].Name == "e2e_tests" {
			e2eStage = &e2eRep.Stages[i]
		}
	}
	if e2eStage == nil || e2eStage.Status != "ok" || e2eStage.Passed != 1 {
		t.Fatalf("expected passing e2e_tests stage with 1 passed test, got stage=%+v report=%+v", e2eStage, e2eRep)
	}
}

func TestVerifySchemaParityDetectionSQLite(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "app.sqlite")
	dbURL := "sqlite://" + dbFile

	goMod := "module example.com/schemaparity\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.6.0\n\n" +
		"replace github.com/cicadalabsmv/cicadel => " + root + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/accounts => " + filepath.Join(root, "contrib/accounts") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/migrations => " + filepath.Join(root, "contrib/migrations") + "\n" +
		"replace github.com/cicadalabsmv/cicadel/contrib/querygen => " + filepath.Join(root, "contrib/querygen") + "\n"
	writeTestFile(t, filepath.Join(dir, "go.mod"), goMod)
	writeTestFile(t, filepath.Join(dir, "manage.go"), `package main

import (
	"context"
	"fmt"
	"os"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

type Widget struct {
	ID     int64  `+"`gorm:\"primaryKey;autoIncrement\"`"+`
	Title  string `+"`gorm:\"not null\"`"+`
	Status string `+"`gorm:\"not null;default:active\"`"+`
}

func (Widget) TableName() string { return "widgets" }

func main() {
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = os.Getenv("DATABASE_URL")
	var (
		db    *gorm.DB
		dbErr error
	)
	if !management.IsOfflineCommand(os.Args[1:]) && s.DatabaseURL != "" {
		db, dbErr = database.Open(context.Background(), s)
	}
	app, err := cicadel.New(s, []cicadel.App{{
		Name:               "widgets",
		Models:             []cicadel.Model{cicadel.ModelOf[Widget]("widget", "widgets")},
		MigrationDirectory: "migrations",
	}})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	m := management.Manager{App: app, DB: db, DatabaseErr: dbErr, Output: os.Stdout, Stderr: os.Stderr}
	if err := m.Run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(management.ExitCode(err))
	}
}
`)

	t.Setenv("GOWORK", "off")
	tidyCmd := exec.CommandContext(t.Context(), "go", "mod", "tidy")
	tidyCmd.Dir = dir
	if out, err := tidyCmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %s %v", out, err)
	}

	// Create SQLite file with a drifted table (missing "status" column).
	t.Setenv("DATABASE_URL", dbURL)
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")

	// Seed drifted SQLite table via sqlite3 Go driver helper in a short go run or database.Open.
	writeTestFile(t, filepath.Join(dir, "seed_test.go"), `package main

import (
	"os"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestSeedSchema(t *testing.T) {
	s := settings.Defaults()
	s.DatabaseURL = os.Getenv("DATABASE_URL")
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(db)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	ddl := os.Getenv("SEED_DDL")
	if ddl == "" {
		return
	}
	if _, err := sqlDB.Exec(ddl); err != nil {
		t.Fatal(err)
	}
}
`)
	seed := func(ddl string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", "test", "-run", "^TestSeedSchema$", ".")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "SEED_DDL="+ddl)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed SQLite: %s %v", out, err)
		}
	}

	// Generate the recorded migration so migrations_check passes while we test live DB schema drift.
	mkCmd := exec.CommandContext(t.Context(), "go", "run", ".", "makemigrations", "widgets", "--name", "initial")
	mkCmd.Dir = dir
	if out, err := mkCmd.CombinedOutput(); err != nil {
		t.Fatalf("makemigrations widgets: %s %v", out, err)
	}

	seed(`DROP TABLE IF EXISTS widgets; CREATE TABLE widgets (id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, title TEXT NOT NULL)`)

	// 1. verify --fast detects missing_column in system_checks with FixHint and Command.
	driftRep, err := Run(t.Context(), Options{Dir: dir, Fast: true})
	if err != nil {
		t.Fatalf("verify.Run drifted: %v", err)
	}
	if driftRep.OK {
		t.Fatalf("expected verify --fast to fail on schema drift: %+v", driftRep)
	}
	var foundMissingCol bool
	for _, d := range driftRep.Diagnostics {
		if d.Stage == "system_checks" && d.Code == "database:schema:missing_column" && d.FixHint != "" && strings.Contains(d.Command, "check --schema") {
			foundMissingCol = true
		}
	}
	if !foundMissingCol {
		t.Fatalf("expected database:schema:missing_column diagnostic with FixHint/Command, got: %+v", driftRep.Diagnostics)
	}

	// 2. verify --fast --skip-db passes without breaking offline mode.
	skipRep, err := Run(t.Context(), Options{Dir: dir, Fast: true, SkipDB: true})
	if err != nil {
		t.Fatalf("verify.Run --skip-db: %v", err)
	}
	if !skipRep.OK {
		t.Fatalf("expected verify --fast --skip-db to pass: %+v", skipRep)
	}

	// 3. Fix schema -> verify --fast passes cleanly.
	seed(`DROP TABLE IF EXISTS widgets; CREATE TABLE widgets (id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL, title TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'active')`)
	cleanRep, err := Run(t.Context(), Options{Dir: dir, Fast: true})
	if err != nil {
		t.Fatalf("verify.Run clean: %v", err)
	}
	if !cleanRep.OK {
		t.Fatalf("expected verify --fast to pass after fixing schema: %+v", cleanRep)
	}
}
