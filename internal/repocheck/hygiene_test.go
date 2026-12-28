package repocheck

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Allowed tracked files at the repository root. Blackbox tests of the root
// package belong in internal/cicadeltest/.
var rootFiles = []string{
	".dockerignore", ".gitignore",
	"AGENTS.md", "CHANGELOG.md", "CLAUDE.md", "Dockerfile", "LICENSE", "README.md", "SECURITY.md",
	"application.go", "apps.go", "checks.go", "cicadel_test.go",
	"go.mod", "go.sum", "go.work", "go.work.sum",
}

// New packages belong under existing directories.
var rootDirs = []string{
	".github", "agentdocs", "benchmarks", "cmd", "contrib", "docs", "examples", "internal", "pkg", "website",
}

// Legacy root middleware shim paths removed in favor of pkg/middleware/<name>.
var legacyMiddlewareShims = []string{"bodylimit", "canonical", "compress", "cors", "errorpages", "ratelimit", "timeouts"}

// Markdown allowed at the repository root.
var rootMarkdown = []string{"AGENTS.md", "CHANGELOG.md", "CLAUDE.md", "README.md", "SECURITY.md"}

// Existing module documents outside agentdocs/ and docs/. Do not add to this
// list: put agent-authored notes/nuances in agentdocs/, public guides in docs/,
// or directory overviews in README.md.
var extraMarkdown = []string{}

// Placeholder user names that documentation and tests may use in example paths.
var placeholderUsers = []string{"example", "me", "name", "user", "username", "x", "you"}

// Account names too generic to identify anyone (CI runners, containers).
var genericAccounts = []string{"admin", "app", "cicadel", "codespace", "ec2-user", "node", "postgres", "root", "runner", "ubuntu", "user", "vscode"}

// repoFiles returns the repository root and every file Git tracks or would
// track (untracked files not ignored by .gitignore), as slash-separated paths.
func repoFiles(t *testing.T) (string, []string) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil || !bytes.HasPrefix(mod, []byte("module github.com/cicadalabsmv/cicadel\n")) {
		t.Skip("not running inside the cicadel repository checkout")
	}
	top, err := exec.Command("git", "-C", root, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skipf("git is unavailable or this is not a Git checkout: %v", err)
	}
	if !samePath(strings.TrimSpace(string(top)), root) {
		t.Skip("the cicadel module is not the root of this Git checkout")
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	var files []string
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if name == "" {
			continue
		}
		// Staged deletions are still listed; only existing files matter.
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err == nil {
			files = append(files, name)
		}
	}
	slices.Sort(files)
	return root, slices.Compact(files)
}

func samePath(a, b string) bool {
	ea, errA := filepath.EvalSymlinks(a)
	eb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ea == eb
}

type leakPattern struct {
	re   *regexp.Regexp
	what string
	// user is the submatch holding a user name, checked against placeholders.
	user int
	// A literal that must occur in every match; empty for case-folded usernames.
	required string
}

// leakPatterns builds the patterns at run time so this file never contains a
// literal it reports.
func leakPatterns(t *testing.T, root string) []leakPattern {
	sep := `[\\/]`
	name := `([A-Za-z0-9._$-]+)`
	patterns := []leakPattern{
		{regexp.MustCompile(`(?:^|[^A-Za-z0-9._/-])/` + "Users" + `/` + name), "macOS home directory", 1, "/Users/"},
		{regexp.MustCompile(`(?:^|[^A-Za-z0-9._/-])/` + "home" + `/` + name), "Linux home directory", 1, "/home/"},
		{regexp.MustCompile(`(?i)\b[A-Z]:` + sep + `+` + "Users" + sep + `+` + name), "Windows profile directory", 1, ":"},
		{regexp.MustCompile(`(?i)file:` + "///" + `(?:Users|home)/`), "file URL into a home directory", 0, "///"},
		{regexp.MustCompile(regexp.QuoteMeta("/opt/" + "homebrew/")), "Homebrew install path", 0, "homebrew/"},
		{regexp.MustCompile(`/(?:private/)?var/` + "folders/"), "macOS temporary directory", 0, "folders/"},
	}
	// Paths of the machine running the test: this checkout and the home directory.
	for _, dir := range []string{root, homeDir()} {
		if len(dir) > 1 {
			patterns = append(patterns, leakPattern{regexp.MustCompile(regexp.QuoteMeta(filepath.ToSlash(dir))), "local path of this machine", 0, filepath.ToSlash(dir)})
		}
	}
	// The local account name, unless it is generic. It is read at run time and
	// never written into the repository.
	if u := localUser(); len(u) >= 4 && !slices.Contains(genericAccounts, strings.ToLower(u)) {
		patterns = append(patterns, leakPattern{regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(u) + `\b`), "local account name", 0, ""})
	}
	t.Logf("checking %d leak patterns", len(patterns))
	return patterns
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Clean(home)
}

func localUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username[strings.LastIndexAny(u.Username, `\/`)+1:]
	}
	return os.Getenv("USER")
}

// TestNoLeakedLocalPaths rejects absolute local paths, personal account names
// and machine-specific install paths in repository files.
func TestNoLeakedLocalPaths(t *testing.T) {
	root, files := repoFiles(t)
	patterns := leakPatterns(t, root)
	var leaks []string
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			continue // directories (submodules) and unreadable entries
		}
		if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			continue // binary
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(nil, len(data)+1)
		for line := 1; scanner.Scan(); line++ {
			text := scanner.Text()
			for _, p := range patterns {
				if !strings.Contains(text, p.required) {
					continue
				}
				for _, m := range p.re.FindAllStringSubmatch(text, -1) {
					if p.user > 0 && slices.Contains(placeholderUsers, strings.ToLower(m[p.user])) {
						continue
					}
					leaks = append(leaks, fmt.Sprintf("%s:%d: %s: %q", name, line, p.what, strings.TrimSpace(m[0])))
				}
			}
		}
	}
	if len(leaks) > 0 {
		t.Errorf("machine-specific paths or account names in repository files.\n"+
			"Use repository-relative paths, github.com/cicadalabsmv/cicadel, environment variables or\n"+
			"placeholders such as /home/you instead:\n  %s", strings.Join(leaks, "\n  "))
	}
}

// TestRootLayoutHygiene keeps the repository root to an explicit set of files
// and directories.
func TestRootLayoutHygiene(t *testing.T) {
	root, files := repoFiles(t)
	dirs := map[string]bool{}
	var extraFiles []string
	for _, name := range files {
		first, rest, nested := strings.Cut(name, "/")
		switch {
		case nested && rest != "":
			dirs[first] = true
		case !slices.Contains(rootFiles, name):
			extraFiles = append(extraFiles, name)
		}
	}
	for _, name := range extraFiles {
		hint := "move it into an existing directory"
		switch {
		case strings.HasSuffix(strings.ToLower(name), ".md"):
			hint = "put agent-authored notes/nuances in agentdocs/ or public guides in docs/"
		case strings.HasSuffix(name, "_test.go"):
			hint = "put blackbox tests of package cicadel in internal/cicadeltest/; tests that need unexported symbols go in cicadel_test.go"
		case strings.HasSuffix(name, ".go"):
			hint = "add the code to application.go, apps.go or checks.go, or to a package directory"
		}
		t.Errorf("%s: file not allowed at the repository root; %s", name, hint)
	}
	for dir := range dirs {
		if !slices.Contains(rootDirs, dir) {
			t.Errorf("%s/: new root directory not allowed; place it under an existing directory (for example internal/ or contrib/)", dir)
		}
	}
	for _, dir := range rootDirs {
		if !dirs[dir] {
			t.Errorf("%s/: listed in rootDirs but absent from %s; remove it from internal/repocheck/hygiene_test.go", dir, filepath.Base(root))
		}
	}
	for _, name := range rootFiles {
		if !slices.Contains(files, name) {
			t.Errorf("%s: listed in rootFiles but absent; remove it from internal/repocheck/hygiene_test.go", name)
		}
	}
}

// TestMiddlewareLayout forbids imports of removed legacy root middleware shims,
// including imports embedded in generated project sources.
func TestMiddlewareLayout(t *testing.T) {
	root, files := repoFiles(t)
	const module = "github.com/cicadalabsmv/cicadel/"
	legacy := regexp.MustCompile("[\"`]" + regexp.QuoteMeta(module) + "(" + strings.Join(legacyMiddlewareShims, "|") + ")[\"`]")
	for _, name := range files {
		if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".go.txt") && !strings.HasSuffix(name, ".templ.txt") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(module)) {
			continue
		}
		if m := legacy.FindSubmatch(data); m != nil {
			t.Errorf("%s: use %spkg/middleware/%s instead of %s", name, module, m[1], m[0])
		}
	}
}

// TestMarkdownPlacement keeps Markdown in its designated places: the standard
// root documents, README.md files, agentdocs/ (agent-authored notes, codebase
// nuances, playbooks, workflow catalogs), and docs/ (public guides and skills).
func TestMarkdownPlacement(t *testing.T) {
	_, files := repoFiles(t)
	for _, name := range files {
		ext := strings.ToLower(path.Ext(name))
		if ext != ".md" && ext != ".markdown" {
			continue
		}
		switch {
		case !strings.Contains(name, "/"):
			if !slices.Contains(rootMarkdown, name) {
				t.Errorf("%s: only %s may sit at the repository root; move agent notes to agentdocs/ or public guides to docs/", name, strings.Join(rootMarkdown, ", "))
			}
		case path.Base(name) == "README.md",
			strings.HasPrefix(name, "agentdocs/"),
			strings.HasPrefix(name, "docs/"),
			strings.Contains("/"+name, "/agentdocs/workflows/"),
			slices.Contains(extraMarkdown, name):
		default:
			t.Errorf("%s: Markdown outside agentdocs/ or docs/; move agent notes to agentdocs/, public guides to docs/, or make it the directory's README.md", name)
		}
	}
}
