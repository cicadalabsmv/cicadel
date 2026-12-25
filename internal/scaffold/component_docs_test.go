package scaffold

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/internal/tailwind"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

// The walkthrough is the source of the fixture: copied snippets must generate,
// compile, render safely, and produce the Tailwind classes they promise.
func TestComponentAuthoringGuide(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "docs/component-authoring.md"))
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "guide")
	if err = Project(dest, "example.com/componentguide"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	count := 0
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if !strings.HasPrefix(line, "<!-- file: ") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(line, "<!-- file: "), " -->")
		if !filepath.IsLocal(name) {
			t.Fatal("invalid snippet path", name)
		}
		i++
		if i >= len(lines) || !strings.HasPrefix(lines[i], "```") {
			t.Fatal("missing snippet fence", name)
		}
		i++
		var body []string
		for i < len(lines) && lines[i] != "```" {
			body = append(body, lines[i])
			i++
		}
		if i == len(lines) {
			t.Fatal("unclosed snippet", name)
		}
		writeFile(t, filepath.Join(dest, name), strings.Join(body, "\n")+"\n")
		count++
	}
	if count == 0 {
		t.Fatal("no runnable guide snippets")
	}
	if err = uic.Generate(dest, false); err != nil {
		t.Fatal(err)
	}
	env := commandEnv(map[string]string{"GOWORK": "off", "DATABASE_URL": "", "CICADEL_DEBUG": "true", "CICADEL_SECURE_COOKIES": "false"})
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = env
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s %v", args, output, e)
		}
	}
	if err = tailwind.Build(t.Context(), dest, false); err != nil {
		t.Fatal(err)
	}
	css, err := os.ReadFile(filepath.Join(dest, "project/static/app.css"))
	if err != nil {
		t.Fatal(err)
	}
	for _, class := range []string{".border-emerald-300", ".border-slate-200", ".space-y-6"} {
		if !strings.Contains(string(css), class) {
			t.Errorf("missing documented class %s", class)
		}
	}
	for _, args := range [][]string{{"tool", "cicadel", "ui", "check", "--json"}, {"test", "-race", "./..."}, {"run", "manage.go", "help"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = env
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s %v", args, output, e)
		}
	}
}

func TestStarterTailwind(t *testing.T) {
	parallelProject(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "starter")
	if err := Project(dest, "example.com/startercss"); err != nil {
		t.Fatal(err)
	}
	env := commandEnv(map[string]string{"GOWORK": "off"})
	for _, args := range [][]string{{"mod", "edit", "-replace=github.com/cicadalabsmv/cicadel=" + root, "-replace=github.com/cicadalabsmv/cicadel/contrib/migrations=" + filepath.Join(root, "contrib/migrations"), "-replace=github.com/cicadalabsmv/cicadel/contrib/querygen=" + filepath.Join(root, "contrib/querygen"), "-replace=github.com/cicadalabsmv/cicadel/contrib/formsets=" + filepath.Join(root, "contrib/formsets"), "-replace=github.com/cicadalabsmv/cicadel/contrib/accounts=" + filepath.Join(root, "contrib/accounts")}, {"mod", "tidy"}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dest
		cmd.Env = env
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v: %s %v", args, output, e)
		}
	}
	// The scaffold ships genuine compiler output, not an approximation of utilities.
	if err := tailwind.Build(t.Context(), dest, true); err != nil {
		t.Fatal(err)
	}
}
