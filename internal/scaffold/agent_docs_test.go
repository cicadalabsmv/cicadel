package scaffold

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/internal/docscli"
)

func TestGeneratedAgentGuidesAndOfflineDocs(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "app")
	if err := Project(dest, "example.com/agentapp"); err != nil {
		t.Fatal(err)
	}

	agentsBytes, err := os.ReadFile(filepath.Join(dest, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	agents := string(agentsBytes)
	lines := strings.Count(strings.TrimSpace(agents), "\n") + 1
	if lines < 75 || lines > 145 {
		t.Fatalf("generated AGENTS.md has %d lines; want concise 75-145 lines", lines)
	}
	for _, want := range []string{
		"example.com/agentapp",
		defaultModuleVersion,
		frameworkVersion(),
		"go tool cicadel verify --json",
		"go run manage.go describe --json",
		"go tool cicadel ui build",
		"go tool cicadel ui check --json",
		"go run manage.go makemigrations",
		"go run manage.go migrate",
		"go run manage.go check",
		"go test -race ./...",
		"DESIGN.md",
		"go tool cicadel docs design",
		"go tool cicadel docs codegen",
		"go tool cicadel docs",
		"go list -m -f '{{.Dir}}' github.com/cicadalabsmv/cicadel",
		"*_templ.go",
		"AutoMigrate",
		"Scope",
		"Authorize",
		"agentdocs/",
		"agentdocs/README.md",
	} {
		if !strings.Contains(agents, want) {
			t.Errorf("generated AGENTS.md missing %q", want)
		}
	}

	claudeBytes, err := os.ReadFile(filepath.Join(dest, "CLAUDE.md"))
	if err != nil {
		t.Fatalf("read CLAUDE.md: %v", err)
	}
	if !strings.Contains(string(claudeBytes), "@AGENTS.md") {
		t.Errorf("generated CLAUDE.md must point to @AGENTS.md; got %q", string(claudeBytes))
	}

	agentDocsBytes, err := os.ReadFile(filepath.Join(dest, "agentdocs", "README.md"))
	if err != nil {
		t.Fatalf("read agentdocs/README.md: %v", err)
	}
	agentDocs := string(agentDocsBytes)
	for _, want := range []string{
		"# Agent Documentation (`agentdocs/`)",
		"example.com/agentapp",
		"agentdocs/workflows/{role}.md",
		"`docs/`",
	} {
		if !strings.Contains(agentDocs, want) {
			t.Errorf("generated agentdocs/README.md missing %q", want)
		}
	}

	designBytes, err := os.ReadFile(filepath.Join(dest, "DESIGN.md"))
	if err != nil {
		t.Fatalf("read DESIGN.md: %v", err)
	}
	design := string(designBytes)
	for _, want := range []string{
		"# UI design guide (example.com/agentapp)",
		"## 1. Start every screen with the task",
		"## 2. Make status indicators earn their space",
		"## 3. Write copy in the user's vocabulary",
		"## 4. Choose a layout that fits the task",
		"## 5. Give the product a recognizable visual voice",
		"## 6. Forms, feedback, motion, input, and resilience",
		"## 7. Build a design system around Cicadel's components",
		"## 8. Pre-ship design review",
		"pkg/ui/kit",
		"ui.Definition[Props, Slots]",
		"App.Components",
		"App.ComponentOverrides",
		"go tool cicadel ui list --json",
		"project/styles/input.css",
		"go tool cicadel ui build",
		"go tool cicadel ui check --json",
		"go tool cicadel dev check-page",
	} {
		if !strings.Contains(design, want) {
			t.Errorf("generated DESIGN.md missing %q", want)
		}
	}
	for _, avoid := range []string{"deslop", "first commit", "day one"} {
		if strings.Contains(strings.ToLower(design), avoid) {
			t.Errorf("generated DESIGN.md should stay timeless/proactive without %q", avoid)
		}
	}

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	env := commandEnv(map[string]string{"GOWORK": "off"})
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v failed: %v\n%s", args, err, out)
		}
		return out
	}

	run("mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel="+root,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(root, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(root, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(root, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(root, "contrib/accounts"),
	)
	run("mod", "tidy")

	listOut := run("tool", "cicadel", "docs", "--list", "--json")
	var listRes docscli.ListResult
	if err := json.Unmarshal(listOut, &listRes); err != nil {
		t.Fatalf("decode docs --list: %v\n%s", err, listOut)
	}
	if listRes.Source != "module" {
		t.Fatalf("consumer docs source = %q, want module", listRes.Source)
	}
	if len(listRes.Topics) == 0 {
		t.Fatal("consumer docs --list returned zero topics")
	}

	topicOut := run("tool", "cicadel", "docs", "cicadel-workflow", "--json")
	var topicRes docscli.TopicResult
	if err := json.Unmarshal(topicOut, &topicRes); err != nil {
		t.Fatalf("decode docs cicadel-workflow: %v\n%s", err, topicOut)
	}
	if topicRes.Slug != "skills/cicadel-workflow" || !strings.Contains(topicRes.Content, "Cicadel application delivery workflow") {
		t.Fatalf("unexpected topic payload: %+v", topicRes)
	}

	designTopicOut := run("tool", "cicadel", "docs", "design", "--json")
	var designTopicRes docscli.TopicResult
	if err := json.Unmarshal(designTopicOut, &designTopicRes); err != nil {
		t.Fatalf("decode docs design: %v\n%s", err, designTopicOut)
	}
	if designTopicRes.Slug != "design" || designTopicRes.Path != "docs/design.md" || !strings.Contains(designTopicRes.Content, "# UI design guide") {
		t.Fatalf("unexpected design topic payload: %+v", designTopicRes)
	}
	if strings.Contains(strings.ToLower(designTopicRes.Content), "deslop") {
		t.Fatalf("docs/design.md must use proactive framing without %q", "deslop")
	}

	searchOut := run("tool", "cicadel", "docs", "--search", "optimistic locking", "--json")
	var searchRes docscli.SearchResult
	if err := json.Unmarshal(searchOut, &searchRes); err != nil {
		t.Fatalf("decode docs --search: %v\n%s", err, searchOut)
	}
	if len(searchRes.Matches) == 0 {
		t.Fatalf("expected search matches, got none:\n%s", searchOut)
	}
}

func TestStartProjectRootURLsWithDeps(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "app")
	if err := Project(dest, "example.com/rooturlsapp"); err != nil {
		t.Fatal(err)
	}

	urlsBytes, err := os.ReadFile(filepath.Join(dest, "project", "urls.go"))
	if err != nil {
		t.Fatalf("read project/urls.go: %v", err)
	}
	urlsSrc := string(urlsBytes)
	for _, want := range []string{
		"func RootURLs() ([]urls.Route, error)",
		"func RootURLsWithAPI(registry *api.Registry) ([]urls.Route, error)",
		"func RootURLsWithDeps(deps Deps) ([]urls.Route, error)",
		"return RootURLsWithDeps(Deps{})",
		"return RootURLsWithDeps(Deps{API: registry})",
	} {
		if !strings.Contains(urlsSrc, want) {
			t.Errorf("project/urls.go missing %q:\n%s", want, urlsSrc)
		}
	}

	appBytes, err := os.ReadFile(filepath.Join(dest, "project", "application.go"))
	if err != nil {
		t.Fatalf("read project/application.go: %v", err)
	}
	appSrc := string(appBytes)
	if !strings.Contains(appSrc, "RootURLsWithDeps(deps)") {
		t.Errorf("project/application.go must wire RootURLsWithDeps(deps):\n%s", appSrc)
	}
	if strings.Contains(appSrc, "RootURLsWithAPI(") {
		t.Errorf("project/application.go should call RootURLsWithDeps(deps) instead of RootURLsWithAPI:\n%s", appSrc)
	}
}

func TestGeneratedAgentsStarterWiringReferenceSync(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "syncapp")
	if err := Project(dest, "example.com/syncapp"); err != nil {
		t.Fatal(err)
	}

	agentsBytes, err := os.ReadFile(filepath.Join(dest, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	agents := string(agentsBytes)
	if !strings.Contains(agents, "## Starter Wiring Reference") {
		t.Fatal("generated AGENTS.md missing ## Starter Wiring Reference section")
	}

	// 1. Every field on project.Deps in project/deps.go must be documented in AGENTS.md.
	fset := token.NewFileSet()
	depsFile, err := parser.ParseFile(fset, filepath.Join(dest, "project", "deps.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse project/deps.go: %v", err)
	}
	var depsFields []string
	for _, decl := range depsFile.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "Deps" {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, field := range st.Fields.List {
				for _, name := range field.Names {
					depsFields = append(depsFields, name.Name)
				}
			}
		}
	}
	if len(depsFields) == 0 {
		t.Fatal("failed to extract Deps struct fields from project/deps.go")
	}
	for _, field := range depsFields {
		if !strings.Contains(agents, "`"+field+"`") {
			t.Errorf("AGENTS.md Starter Wiring Reference out of sync: missing project.Deps field %q", field)
		}
	}

	// 2. Entrypoint signatures in project/apps.go, project/urls.go, and project/api.go must match AGENTS.md.
	entrypoints := []struct {
		rel string
		sig string
	}{
		{"project/apps.go", "InstalledAppsWithDeps(deps Deps) ([]cicadel.App, error)"},
		{"project/urls.go", "RootURLsWithDeps(deps Deps) ([]urls.Route, error)"},
		{"project/api.go", "APIOptions() api.OpenAPIOptions"},
	}
	for _, ep := range entrypoints {
		src, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(ep.rel)))
		if err != nil {
			t.Fatalf("read %s: %v", ep.rel, err)
		}
		if !strings.Contains(string(src), "func "+ep.sig) {
			t.Fatalf("%s missing expected signature %q:\n%s", ep.rel, ep.sig, src)
		}
		if !strings.Contains(agents, ep.sig) {
			t.Errorf("AGENTS.md Starter Wiring Reference missing entrypoint signature %q", ep.sig)
		}
	}

	// 3. Every Tailwind v4 @theme token in project/styles/input.css must be documented in AGENTS.md.
	cssBytes, err := os.ReadFile(filepath.Join(dest, "project", "styles", "input.css"))
	if err != nil {
		t.Fatalf("read input.css: %v", err)
	}
	css := string(cssBytes)
	themeStart := strings.Index(css, "@theme {")
	if themeStart < 0 {
		t.Fatal("project/styles/input.css missing @theme block")
	}
	themeEnd := strings.Index(css[themeStart:], "}")
	if themeEnd < 0 {
		t.Fatal("unterminated @theme block in project/styles/input.css")
	}
	themeBlock := css[themeStart : themeStart+themeEnd]
	tokenRe := regexp.MustCompile(`(--[a-z0-9-]+)\s*:`)
	matches := tokenRe.FindAllStringSubmatch(themeBlock, -1)
	if len(matches) == 0 {
		t.Fatal("no @theme tokens found in project/styles/input.css")
	}
	for _, m := range matches {
		tok := m[1]
		if !strings.Contains(agents, "`"+tok+"`") {
			t.Errorf("AGENTS.md Starter Wiring Reference out of sync: missing @theme token %q", tok)
		}
	}

	// 4. Key conventions and ui.css.json scanning must be documented.
	for _, want := range []string{
		"ui.css.json",
		"github.com/cicadalabsmv/cicadel/pkg/ui/kit",
		"/api/v1/<resource>/{id}/",
		"/<prefix>/{id}",
		"Version++",
		"accountstest.NewService(t, h.DB)",
	} {
		if !strings.Contains(agents, want) {
			t.Errorf("AGENTS.md Starter Wiring Reference missing %q", want)
		}
	}
}
