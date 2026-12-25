package uic

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const second = "package sample\n\ntempl Bye(name string) {\n <p>Bye { name }</p>\n}\n"

func runUI(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := Run(t.Context(), args, &out); err != nil {
		t.Fatalf("ui %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// CIC-010: ui generate and ui build say which files they wrote.
func TestBuildPrintsSummaryOfWrittenFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, command := range []string{"generate", "build"} {
		if got := runUI(t, command); got != "ui "+command+": nothing to build (no .templ files or ui.css.json).\n" {
			t.Fatalf("empty project %s printed %q", command, got)
		}
	}
	writeFile(t, "pages/hello.templ", simple)
	writeFile(t, "pages/bye.templ", second)
	// The first build writes both generated files.
	if got := runUI(t, "build"); got != "wrote pages/bye_templ.go\nwrote pages/hello_templ.go\nui build: 2 written, 0 up to date.\n" {
		t.Fatalf("first build printed %q", got)
	}
	// Nothing changed: an explicit up-to-date line, and no file is rewritten.
	before, err := os.Stat("pages/hello_templ.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"build", "generate"} {
		if got := runUI(t, command); got != "ui "+command+": up to date (2 files).\n" {
			t.Fatalf("unchanged %s printed %q", command, got)
		}
	}
	after, err := os.Stat("pages/hello_templ.go")
	if err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("an up-to-date build rewrote its output: %v", err)
	}
	// One source changes: only its output is listed.
	writeFile(t, "pages/hello.templ", simple+"\n")
	if got := runUI(t, "build"); got != "wrote pages/hello_templ.go\nui build: 1 written, 1 up to date.\n" {
		t.Fatalf("partial build printed %q", got)
	}
	// --quiet and -q print nothing but still build.
	for _, flag := range []string{"--quiet", "-q"} {
		writeFile(t, "pages/bye.templ", second+"\n// "+flag+"\n")
		for _, args := range [][]string{{"build", flag}, {flag, "generate"}} {
			if got := runUI(t, args...); got != "" {
				t.Fatalf("ui %v printed %q", args, got)
			}
		}
		if got := runUI(t, "build"); got != "ui build: up to date (2 files).\n" {
			t.Fatalf("%s did not build: %q", flag, got)
		}
	}
	// --json keeps its machine-readable contract: only the diagnostics array.
	writeFile(t, "pages/hello.templ", simple+"\n\n")
	for _, args := range [][]string{{"build", "--json"}, {"generate", "--json"}, {"build", "--json", "--quiet"}} {
		if got := runUI(t, args...); got != "[]\n" {
			t.Fatalf("ui %v printed %q", args, got)
		}
	}
	// A single up-to-date file reads naturally.
	if err := os.Remove("pages/bye.templ"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove("pages/bye_templ.go"); err != nil {
		t.Fatal(err)
	}
	if got := runUI(t, "build"); got != "ui build: up to date (1 file).\n" {
		t.Fatalf("single file printed %q", got)
	}
}

func TestCheckPrintsConfirmationAndKeepsJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/summary\n\ngo 1.26.12\n")
	writeFile(t, filepath.Join(dir, "app.go"), "package summary\n")
	t.Chdir(dir)
	if got := runUI(t, "check"); got != "ui check: 0 generated files are current; Go packages compile.\n" {
		t.Fatalf("check printed %q", got)
	}
	for _, args := range [][]string{{"check", "--quiet"}, {"check", "-q"}} {
		if got := runUI(t, args...); got != "" {
			t.Fatalf("ui %v printed %q", args, got)
		}
	}
	if got := runUI(t, "check", "--json"); got != "[]\n" {
		t.Fatalf("check --json printed %q", got)
	}
}

func TestFailedBuildPrintsNoSummary(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, "ok.templ", simple)
	writeFile(t, "bad.templ", "package sample\ntempl Bad() {\n<div><p></div>\n}\n")
	var out bytes.Buffer
	if err := Run(t.Context(), []string{"build"}, &out); err == nil {
		t.Fatal("invalid component built")
	}
	if out.Len() != 0 {
		t.Fatalf("failed build printed %q", out.String())
	}
	// Every source is validated before any file is written.
	if _, err := os.Stat("ok_templ.go"); !os.IsNotExist(err) {
		t.Fatalf("a failed build wrote output: %v", err)
	}
}

func TestRunUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{nil, {"--quiet"}, {"unknown"}, {"build", "extra"}, {"build", "--verbose"}, {"css"}, {"css", "unknown"}, {"css", "build", "--json"}} {
		var out bytes.Buffer
		err := Run(t.Context(), args, &out)
		if err == nil || !strings.HasPrefix(err.Error(), "usage: cicadel ui generate|build|check [--json] [--quiet]") {
			t.Fatalf("ui %v: %v", args, err)
		}
	}
}

// The CSS output is part of the build summary.
func TestBuildSummaryIncludesCSS(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeFile(t, "ui.css.json", `{"version":"v4.3.3","input":"styles/input.css","output":"static/app.css"}`)
	writeFile(t, "styles/input.css", "@import \"tailwindcss\" source(none);\n@source \"../view.templ\";\n")
	writeFile(t, "view.templ", "package sample\n\ntempl View() {\n <div class=\"bg-indigo-600\"></div>\n}\n")
	var out bytes.Buffer
	if err := Run(t.Context(), []string{"build"}, &out); err != nil {
		t.Fatalf("integration prerequisite: go run ./cmd/cicadel ui css install: %v", err)
	}
	if got := out.String(); got != "wrote view_templ.go\nwrote static/app.css\nui build: 2 written, 0 up to date.\n" {
		t.Fatalf("first build printed %q", got)
	}
	if got := runUI(t, "build"); got != "ui build: up to date (2 files).\n" {
		t.Fatalf("second build printed %q", got)
	}
	if got := runUI(t, "css", "build"); got != "ui css build: up to date (1 file).\n" {
		t.Fatalf("css build printed %q", got)
	}
	// Only the stylesheet changes when only a class changes... and the
	// component that carries it.
	writeFile(t, "view.templ", "package sample\n\ntempl View() {\n <div class=\"text-fuchsia-600\"></div>\n}\n")
	if got := runUI(t, "generate"); got != "wrote view_templ.go\nui generate: 1 written, 0 up to date.\n" {
		t.Fatalf("generate printed %q", got)
	}
	if got := runUI(t, "css", "build"); got != "wrote static/app.css\nui css build: 1 written, 0 up to date.\n" {
		t.Fatalf("css build printed %q", got)
	}
	writeFile(t, "styles/input.css", "@import \"tailwindcss\" source(none);\n@source \"../view.templ\";\n.extra{color:red}\n")
	if got := runUI(t, "css", "build", "--quiet"); got != "" {
		t.Fatalf("css build --quiet printed %q", got)
	}
	css, err := os.ReadFile("static/app.css")
	if err != nil || !strings.Contains(string(css), ".extra") {
		t.Fatalf("css build --quiet did not build: %v", err)
	}
	if got := runUI(t, "build"); got != "ui build: up to date (2 files).\n" {
		t.Fatalf("final build printed %q", got)
	}
}
