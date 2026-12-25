package scaffold

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Install commands and "current release" statements in the guides must name the
// release the CLI generates projects for. Version drift here sends a new user to
// an old tag (CIC-001).
var (
	documentedModulePin = regexp.MustCompile(`github\.com/cicadalabsmv/cicadel(?:/[A-Za-z0-9/_-]+)?@(v\d+\.\d+\.\d+)\b`)
	documentedCurrent   = regexp.MustCompile(`(?i)current release(?: is|,)? \**(v\d+\.\d+\.\d+)\b`)
	documentedShellPin  = regexp.MustCompile(`(?m)^v=(v\d+\.\d+\.\d+)$`)
	documentedInPlaceOf = regexp.MustCompile("in place of `@(v\\d+\\.\\d+\\.\\d+)`")
)

func staleDocumentedVersions(name, text, want string) []string {
	var stale []string
	for _, pattern := range []*regexp.Regexp{documentedModulePin, documentedCurrent, documentedShellPin, documentedInPlaceOf} {
		for _, match := range pattern.FindAllStringSubmatchIndex(text, -1) {
			if got := text[match[2]:match[3]]; got != want {
				line := 1 + strings.Count(text[:match[0]], "\n")
				stale = append(stale, name+":"+strconv.Itoa(line)+": "+strings.TrimSpace(text[match[0]:match[1]])+" (want "+want+")")
			}
		}
	}
	return stale
}

func TestDocumentedVersionsMatchRelease(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if defaultFrameworkVersion != defaultModuleVersion {
		t.Fatalf("fallback framework version %s differs from module version %s", defaultFrameworkVersion, defaultModuleVersion)
	}
	files := []string{filepath.Join(root, "README.md")}
	err = filepath.WalkDir(filepath.Join(root, "docs"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(path, ".md") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	pins := 0
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name, _ := filepath.Rel(root, path)
		text := string(b)
		pins += len(documentedModulePin.FindAllString(text, -1))
		for _, problem := range staleDocumentedVersions(filepath.ToSlash(name), text, defaultModuleVersion) {
			t.Error(problem)
		}
	}
	// The tutorial and the release page each carry an install command; finding
	// none means the patterns stopped matching the guides.
	if pins < 4 {
		t.Fatalf("found %d documented module pins; the version check no longer matches the guides", pins)
	}
	for _, name := range []string{"docs/tutorial.md", "docs/releases.md"} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "cmd/cicadel@"+defaultModuleVersion+" startproject") {
			t.Errorf("%s does not show startproject at %s", name, defaultModuleVersion)
		}
	}
	dest := filepath.Join(t.TempDir(), "versioned")
	if err := Project(dest, "example.com/versioned"); err != nil {
		t.Fatal(err)
	}
	agentsBytes, err := os.ReadFile(filepath.Join(dest, "AGENTS.md"))
	if err != nil {
		t.Fatalf("generated AGENTS.md missing: %v", err)
	}
	agentsText := string(agentsBytes)
	for _, problem := range staleDocumentedVersions("generated/AGENTS.md", agentsText, defaultModuleVersion) {
		t.Error(problem)
	}
	if !strings.Contains(agentsText, defaultModuleVersion) {
		t.Errorf("generated AGENTS.md lacks release version %s:\n%s", defaultModuleVersion, agentsText)
	}
	if !strings.Contains(agentsText, frameworkVersion()) {
		t.Errorf("generated AGENTS.md lacks frameworkVersion() %s:\n%s", frameworkVersion(), agentsText)
	}
	claudeBytes, err := os.ReadFile(filepath.Join(dest, "CLAUDE.md"))
	if err != nil {
		t.Fatalf("generated CLAUDE.md missing: %v", err)
	}
	if !strings.Contains(string(claudeBytes), "@AGENTS.md") {
		t.Errorf("generated CLAUDE.md does not reference @AGENTS.md:\n%s", claudeBytes)
	}
}

func TestDocumentedVersionsCheckReportsDrift(t *testing.T) {
	text := "> This tutorial uses the current release, v0.2.7.\n\n" +
		"go run github.com/cicadalabsmv/cicadel/cmd/cicadel@v0.2.7 startproject myapp example.com/myapp\n" +
		"go get github.com/cicadalabsmv/cicadel/contrib/s3@v0.3.1\n" +
		"v=v0.5.0\n" +
		"use `@main` in place of `@v0.2.7`\n" +
		"go get github.com/cicadalabsmv/cicadel/contrib/docgen@v0.6.0\n" +
		"go get example.com/your-org/greetings@v0.1.0\n"
	stale := staleDocumentedVersions("guide.md", text, "v0.6.0")
	if len(stale) != 5 {
		t.Fatalf("stale = %q", stale)
	}
	for _, want := range []string{"guide.md:1:", "guide.md:3:", "guide.md:4:", "guide.md:5:", "guide.md:6:"} {
		found := false
		for _, problem := range stale {
			found = found || strings.HasPrefix(problem, want)
		}
		if !found {
			t.Errorf("missing %s in %q", want, stale)
		}
	}
}
