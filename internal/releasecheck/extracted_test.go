package releasecheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	modzip "golang.org/x/mod/zip"
)

// legacyVersion simulates the last release before extraction: its root module
// still contains every extracted package.
const legacyVersion = "v0.0.99"

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func readModFile(t *testing.T, file string) *modfile.File {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	f, err := modfile.Parse(file, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func firstParty(p string) bool { return p == Root || strings.HasPrefix(p, Root+"/") }

// TestExtractedModuleLayout checks the static contract: each extracted battery
// is its own module at its old import path, pins a root release that no
// longer contains it, and the root module does not require its dependencies.
func TestExtractedModuleLayout(t *testing.T) {
	repo := repoRoot(t)
	root := readModFile(t, filepath.Join(repo, "go.mod"))
	work, err := os.ReadFile(filepath.Join(repo, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ExtractedModules {
		f := readModFile(t, filepath.Join(repo, m.Dir, "go.mod"))
		if want := Root + "/" + m.Dir; f.Module.Mod.Path != want {
			t.Errorf("%s/go.mod: module %s, want %s", m.Dir, f.Module.Mod.Path, want)
		}
		pinned := ""
		for _, r := range f.Require {
			if r.Mod.Path == Root {
				pinned = r.Mod.Version
			}
		}
		if pinned == "" || semver.Compare(pinned, FirstExtractedRelease) < 0 {
			t.Errorf("%s/go.mod requires %s %q, want >= %s so an older root cannot provide the same packages", m.Dir, Root, pinned, FirstExtractedRelease)
		}
		for _, r := range f.Replace {
			t.Errorf("%s/go.mod: replace %s is not allowed in a released module", m.Dir, r.Old.Path)
		}
		for _, dep := range m.Dependencies {
			if !slices.ContainsFunc(f.Require, func(r *modfile.Require) bool { return r.Mod.Path == dep }) {
				t.Errorf("%s/go.mod does not require %s", m.Dir, dep)
			}
			if slices.ContainsFunc(root.Require, func(r *modfile.Require) bool { return r.Mod.Path == dep }) {
				t.Errorf("root go.mod still requires %s, which belongs to %s", dep, m.Dir)
			}
		}
		for _, p := range m.Packages {
			if _, err := os.Stat(filepath.Join(repo, m.Dir, p)); err != nil {
				t.Errorf("package %s: %v", path.Join(Root, m.Dir, p), err)
			}
		}
		if !strings.Contains(string(work), "./"+m.Dir+"\n") {
			t.Errorf("go.work does not use ./%s", m.Dir)
		}
	}
	for _, dir := range ReleasedModules {
		if _, err := os.Stat(filepath.Join(repo, dir, "go.mod")); err != nil {
			t.Errorf("released module %s: %v", dir, err)
		}
	}
}

// memFile is a module zip entry held in memory.
type memFile struct {
	name string
	data []byte
}

func (f memFile) Path() string                 { return f.name }
func (f memFile) Lstat() (os.FileInfo, error)  { return memInfo(f), nil }
func (f memFile) Open() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(f.data)), nil }

type memInfo memFile

func (i memInfo) Name() string       { return path.Base(i.name) }
func (i memInfo) Size() int64        { return int64(len(i.data)) }
func (i memInfo) Mode() fs.FileMode  { return 0o644 }
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return false }
func (i memInfo) Sys() any           { return nil }

// moduleFiles returns the files git knows about in dir (tracked, plus
// untracked files that are not ignored), excluding nested modules, keyed by
// their path relative to dir.
func moduleFiles(t *testing.T, repo, dir string) map[string][]byte {
	t.Helper()
	list := func(args ...string) []string {
		cmd := exec.Command("git", append([]string{"-C", repo, "ls-files", "-z"}, append(args, "--", dir)...)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git ls-files: %v", err)
		}
		return strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	}
	paths := list("--cached")
	for _, p := range list("--others", "--exclude-standard") {
		if !strings.HasPrefix(p, ".") && !strings.Contains(p, "/.") {
			paths = append(paths, p)
		}
	}
	nested := map[string]bool{}
	for _, p := range paths {
		if path.Base(p) == "go.mod" && path.Dir(p) != path.Clean(dir) {
			nested[path.Dir(p)] = true
		}
	}
	files := map[string][]byte{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		inside := false
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			if nested[d] {
				inside = true
				break
			}
		}
		if inside {
			continue
		}
		info, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(p)))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		rel := p
		if dir != "." {
			rel = strings.TrimPrefix(p, path.Clean(dir)+"/")
		}
		files[rel] = data
	}
	return files
}

// pinFirstParty rewrites every first-party requirement to version.
func pinFirstParty(t *testing.T, data []byte, version string) *modfile.File {
	t.Helper()
	f, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Require {
		if firstParty(r.Mod.Path) {
			if err := f.AddRequire(r.Mod.Path, version); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func format(t *testing.T, f *modfile.File) []byte {
	t.Helper()
	f.Cleanup()
	out, err := f.Format()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// publish writes one module version in the GOPROXY file layout.
func publish(t *testing.T, proxy, modPath, version string, files map[string][]byte) {
	t.Helper()
	escaped, err := module.EscapePath(modPath)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(proxy, filepath.FromSlash(escaped), "@v")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := make([]modzip.File, 0, len(files))
	for name, data := range files {
		entries = append(entries, memFile{name, data})
	}
	var archive bytes.Buffer
	if err := modzip.Create(&archive, module.Version{Path: modPath, Version: version}, entries); err != nil {
		t.Fatalf("zip %s@%s: %v", modPath, version, err)
	}
	info, _ := json.Marshal(map[string]string{"Version": version, "Time": "2026-11-18T00:00:00Z"})
	for name, data := range map[string][]byte{version + ".mod": files["go.mod"], version + ".zip": archive.Bytes(), version + ".info": info} {
		if err := os.WriteFile(filepath.Join(base, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list, err := os.OpenFile(filepath.Join(base, "list"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(list, version)
	list.Close()
}

// rehearsal publishes the checkout's release set at the version the extracted
// modules pin, and a simulated pre-extraction release at legacyVersion.
func rehearsal(t *testing.T) (proxy, release string) {
	t.Helper()
	repo := repoRoot(t)
	release = ""
	for _, m := range ExtractedModules {
		for _, r := range readModFile(t, filepath.Join(repo, m.Dir, "go.mod")).Require {
			if r.Mod.Path == Root && semver.Compare(r.Mod.Version, release) > 0 {
				release = r.Mod.Version
			}
		}
	}
	proxy = t.TempDir()
	extracted := map[string]bool{}
	for _, m := range ExtractedModules {
		extracted[m.Dir] = true
	}
	var legacyRoot map[string][]byte
	var legacyRequires []*modfile.Require
	for _, dir := range ReleasedModules {
		files := moduleFiles(t, repo, dir)
		modPath := readModFile(t, filepath.Join(repo, dir, "go.mod")).Module.Mod.Path
		original := files["go.mod"]
		if !extracted[dir] {
			// Extracted modules keep their own pin, so a stale pin fails the
			// upgrade scenarios below with an ambiguous import.
			files["go.mod"] = format(t, pinFirstParty(t, original, release))
		}
		publish(t, proxy, modPath, release, files)
		if extracted[dir] {
			// Before extraction these packages lived in the root module.
			for name, data := range files {
				if name != "go.mod" && name != "go.sum" {
					legacyRoot[dir+"/"+name] = data
				}
			}
			for _, r := range readModFile(t, filepath.Join(repo, dir, "go.mod")).Require {
				if !firstParty(r.Mod.Path) {
					legacyRequires = append(legacyRequires, r)
				}
			}
			continue
		}
		legacy := map[string][]byte{}
		for name, data := range files {
			legacy[name] = data
		}
		legacy["go.mod"] = format(t, pinFirstParty(t, original, legacyVersion))
		if dir == "." {
			legacyRoot = legacy
			continue
		}
		publish(t, proxy, modPath, legacyVersion, legacy)
	}
	f, err := modfile.Parse("go.mod", legacyRoot["go.mod"], nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range legacyRequires {
		current := ""
		for _, have := range f.Require {
			if have.Mod.Path == r.Mod.Path {
				current = have.Mod.Version
			}
		}
		if semver.Compare(r.Mod.Version, current) > 0 {
			if err := f.AddRequire(r.Mod.Path, r.Mod.Version); err != nil {
				t.Fatal(err)
			}
		}
	}
	legacyRoot["go.mod"] = format(t, f)
	publish(t, proxy, Root, legacyVersion, legacyRoot)
	return proxy, release
}

type consumer struct {
	t   *testing.T
	dir string
	env []string
}

func newConsumer(t *testing.T, proxy, modCache, name string, files map[string]string) *consumer {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	for file, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cache, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	// The rehearsal proxy is consulted first, so the checkout, not a real tag
	// or a replace directive, provides every first-party version the consumers
	// require. Third-party modules come from the developer's module cache, then
	// the public proxy.
	fallback := "file://" + filepath.ToSlash(filepath.Join(strings.TrimSpace(string(cache)), "cache", "download"))
	values := map[string]string{
		"GOENV":       "off",
		"GOWORK":      "off",
		"GOFLAGS":     "-modcacherw -trimpath",
		"GOPROXY":     "file://" + filepath.ToSlash(proxy) + "," + fallback + ",https://proxy.golang.org",
		"GOPRIVATE":   "",
		"GONOPROXY":   "",
		"GONOSUMDB":   Root,
		"GOMODCACHE":  modCache,
		"GOTOOLCHAIN": "local",
	}
	// A fresh module cache changes cgo source paths on every run. Keep the
	// real C build and link, but avoid optimizing the SQLite amalgamation
	// just to check dependency resolution. Respect custom toolchain flags.
	if _, set := os.LookupEnv("CGO_CFLAGS"); !set {
		values["CGO_CFLAGS"] = "-O0"
	}
	env := []string{}
	for _, item := range os.Environ() {
		if key, _, _ := strings.Cut(item, "="); !slices.Contains(slices.Collect(maps.Keys(values)), key) {
			env = append(env, item)
		}
	}
	for k, v := range values {
		env = append(env, k+"="+v)
	}
	return &consumer{t: t, dir: dir, env: env}
}

func (c *consumer) goCmd(args ...string) (string, error) {
	c.t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = c.dir
	cmd.Env = c.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c *consumer) must(args ...string) string {
	c.t.Helper()
	out, err := c.goCmd(args...)
	if err != nil {
		c.t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// owner reports which module version provides an import path.
func (c *consumer) owner(importPath string) string {
	c.t.Helper()
	return strings.TrimSpace(c.must("list", "-f", "{{.Module.Path}}@{{.Module.Version}}", importPath))
}

const consumerTest = `package consumer

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/cicadalabsmv/cicadel/contrib/docgen/docx"
	"github.com/cicadalabsmv/cicadel/contrib/docgen/pdf"
	"github.com/cicadalabsmv/cicadel/contrib/docgen/xlsx"
	"github.com/cicadalabsmv/cicadel/pkg/storage"
	"github.com/cicadalabsmv/cicadel/contrib/s3"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

var _ storage.Store = (*s3.Store)(nil)

func TestExtractedBatteries(t *testing.T) {
	var book bytes.Buffer
	if err := xlsx.Write(&book, xlsx.Sheet{Name: "People", Header: []string{"Name"}, Rows: [][]any{{"Aminath"}}}); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(book.Bytes(), []byte("PK")) {
		t.Fatal("xlsx output is not a zip package")
	}
	if _, err := docx.RenderBytes([]byte("not a docx"), docx.Data{}); err == nil {
		t.Fatal("docx accepted an invalid template")
	}
	_ = pdf.Options{}

	backend := s3mem.New()
	if err := backend.CreateBucket("media"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(gofakes3.New(backend).Server())
	defer server.Close()
	store, err := s3.New(s3.Config{Endpoint: server.URL, Region: "us-east-1", Bucket: "media", AccessKeyID: "AKID", SecretAccessKey: "secret", PathStyle: true, MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Put(ctx, "notes/a.txt", bytes.NewReader([]byte("stored"))); err != nil {
		t.Fatal(err)
	}
	r, err := store.Open(ctx, "notes/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if body, _ := io.ReadAll(r); string(body) != "stored" {
		t.Fatalf("read %q", body)
	}
}
`

// TestReleaseRehearsalExtractedModules builds separate consumer modules against
// the checkout published as a release, without replace directives: a new
// project using the extracted batteries, a core-only project that must not
// download their dependencies, and two upgrades from a pre-extraction release.
func TestReleaseRehearsalExtractedModules(t *testing.T) {
	if testing.Short() {
		t.Skip("release rehearsal builds consumer modules")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("release rehearsal needs git to list module files")
	}
	proxy, release := rehearsal(t)
	// Consumers of the same immutable proxy share downloads, but never the
	// developer's first-party cache. Keep core-only dependency resolution cold.
	modCache := t.TempDir()
	gomod := func(version string) string {
		return "module example.com/consumer\n\ngo 1.26.12\n\nrequire " + Root + " " + version + "\n"
	}
	extractedOwners := func(c *consumer, version string) {
		t.Helper()
		for _, m := range ExtractedModules {
			for _, p := range m.Packages {
				importPath := path.Join(Root, m.Dir, p)
				if got, want := c.owner(importPath), Root+"/"+m.Dir+"@"+version; got != want {
					t.Errorf("%s is provided by %s, want %s", importPath, got, want)
				}
			}
		}
		if got, want := c.owner(Root), Root+"@"+version; got != want {
			t.Errorf("root provided by %s, want %s", got, want)
		}
	}

	t.Run("core only", func(t *testing.T) {
		c := newConsumer(t, proxy, modCache, "core", map[string]string{"go.mod": gomod(release), "main.go": `package main

import (
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/storage"
)

var _ storage.Store
var _ = response.JSON

func main() { _ = cicadel.AppAPIVersion }
`})
		c.must("mod", "tidy")
		c.must("build", "./...")
		graph := c.must("list", "-m", "all")
		for _, m := range ExtractedModules {
			if strings.Contains(graph, Root+"/"+m.Dir+" ") {
				t.Errorf("core-only project selected %s", Root+"/"+m.Dir)
			}
			for _, dep := range m.Dependencies {
				if strings.Contains(graph, dep+" ") {
					t.Errorf("core-only project's module graph contains %s (from %s)", dep, m.Dir)
				}
			}
		}
	})

	t.Run("new project", func(t *testing.T) {
		c := newConsumer(t, proxy, modCache, "new", map[string]string{"go.mod": gomod(release), "consumer_test.go": consumerTest})
		c.must("mod", "tidy")
		extractedOwners(c, release)
		c.must("vet", "./...")
		c.must("test", "-count=1", "./...")
	})

	legacyProject := func(t *testing.T, name string) *consumer {
		c := newConsumer(t, proxy, modCache, name, map[string]string{"go.mod": gomod(legacyVersion), "consumer_test.go": consumerTest})
		c.must("mod", "tidy")
		for _, m := range ExtractedModules {
			importPath := path.Join(Root, m.Dir, m.Packages[0])
			if got := c.owner(importPath); got != Root+"@"+legacyVersion {
				t.Fatalf("pre-extraction %s provided by %s, want the root module", importPath, got)
			}
		}
		return c
	}

	t.Run("upgrade root then tidy", func(t *testing.T) {
		t.Parallel()
		c := legacyProject(t, "upgrade-root")
		c.must("get", Root+"@"+release)
		if out, err := c.goCmd("vet", "./..."); err == nil {
			t.Fatalf("upgrading only the root resolved extracted packages without adding their modules:\n%s", out)
		}
		c.must("mod", "tidy")
		extractedOwners(c, release)
		c.must("test", "-count=1", "./...")
	})

	for _, m := range ExtractedModules {
		t.Run("upgrade only "+m.Dir, func(t *testing.T) {
			t.Parallel()
			c := legacyProject(t, "upgrade-"+strings.ReplaceAll(m.Dir, "/", "-"))
			// Each extracted module pins the release, so minimal version
			// selection must raise the root and avoid an ambiguous import.
			c.must("get", Root+"/"+m.Dir+"@"+release)
			for _, p := range m.Packages {
				importPath := path.Join(Root, m.Dir, p)
				if got, want := c.owner(importPath), Root+"/"+m.Dir+"@"+release; got != want {
					t.Errorf("%s is provided by %s, want %s", importPath, got, want)
				}
			}
			c.must("mod", "tidy")
			extractedOwners(c, release)
			c.must("test", "-count=1", "./...")
		})
	}
}
