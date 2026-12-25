// Package tailwind owns Cicadel's pinned, offline-after-install CSS build workflow.
// It is build tooling only; servers serve the generated CSS as an ordinary asset.
package tailwind

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/ui"
)

const Version = "v4.3.3"
const ConfigFile = "ui.css.json"

// Release SHA256 digests from tailwindlabs/tailwindcss v4.3.3. The checksum is
// pinned in framework source, not trusted from the download response.
var releases = map[string]struct{ name, sha string }{
	"darwin/arm64":  {"tailwindcss-macos-arm64", "cdf646702987a743464dff4d9c60fd4480d1c1e73dd819a9a67f1078815dce9d"},
	"darwin/amd64":  {"tailwindcss-macos-x64", "7922e0953f2110c05976e3bf58f14e643d90427575e766b7d433f5f80cbee7e1"},
	"linux/amd64":   {"tailwindcss-linux-x64", "dc61b3ac6b8c9ca874c0cc4c57b2409791a64c5540404ca5f5367360babc313a"},
	"linux/arm64":   {"tailwindcss-linux-arm64", "55fd0b241214eff3de1e8ee4f22796662f2d2e7a49bcfca7477cfd0bac398195"},
	"windows/amd64": {"tailwindcss-windows-x64.exe", "e0e260ce048014e9268f6237ff18f8ccf02cef521cbd0ae04e82c2cdf7aa3955"},
}

type Config struct {
	Version string `json:"version"`
	Input   string `json:"input"`
	Output  string `json:"output"`
	// Packages are exact installed Go import paths whose source contains classes.
	// They are resolved by go list; no modules are installed automatically.
	Packages []string `json:"packages,omitempty"`
}

func diagnostic(code, message string) error {
	return &ui.Diagnostic{Code: code, Message: message, File: ConfigFile}
}
func load(root string) (Config, error) {
	var c Config
	b, err := os.ReadFile(filepath.Join(root, ConfigFile))
	if err != nil {
		return c, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&c); err != nil {
		return c, diagnostic("UI_CSS_CONFIG", err.Error())
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return c, diagnostic("UI_CSS_CONFIG", "expected one JSON object")
	}
	if c.Version != Version {
		return c, diagnostic("UI_CSS_VERSION", "this framework supports Tailwind "+Version+"; config declares "+c.Version)
	}
	for _, p := range []string{c.Input, c.Output} {
		if p == "" || filepath.IsAbs(p) || !filepath.IsLocal(p) || !strings.HasSuffix(p, ".css") {
			return c, diagnostic("UI_CSS_CONFIG", "input/output must be local relative .css paths")
		}
	}
	if filepath.Clean(c.Input) == filepath.Clean(c.Output) {
		return c, diagnostic("UI_CSS_CONFIG", "input and output must differ")
	}
	return c, nil
}
func Exists(root string) bool {
	_, err := os.Stat(filepath.Join(root, ConfigFile))
	return !os.IsNotExist(err)
}
func binaryPath() (string, error) {
	r, ok := releases[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", diagnostic("UI_CSS_PLATFORM", "no pinned standalone executable for this platform")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "cicadel", "tailwind", Version, r.name), nil
}

type verifiedEntry struct {
	size     int64
	modTime  time.Time
	expected string
}

var (
	verifiedMu    sync.Mutex
	verifiedCache = map[string]verifiedEntry{}
)

func verify(path, expected string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != expected {
		return diagnostic("UI_CSS_INTEGRITY", "Tailwind executable checksum mismatch; run ui css install")
	}
	return nil
}

// verifyCached avoids re-hashing the ~60-110 MB Tailwind binary on repeated
// rebuilds within the same process (such as devserver) when file metadata is
// unchanged and older than coarse filesystem timestamp granularity.
func verifyCached(path, expected string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	stable := time.Since(info.ModTime()) >= 2*time.Second
	if stable {
		verifiedMu.Lock()
		entry, ok := verifiedCache[path]
		verifiedMu.Unlock()
		if ok && entry.size == info.Size() && entry.modTime.Equal(info.ModTime()) && entry.expected == expected {
			return nil
		}
	}
	if err := verify(path, expected); err != nil {
		return err
	}
	verifiedMu.Lock()
	verifiedCache[path] = verifiedEntry{size: info.Size(), modTime: info.ModTime(), expected: expected}
	verifiedMu.Unlock()
	return nil
}

func executable() (string, error) {
	path, err := binaryPath()
	if err != nil {
		return "", err
	}
	r := releases[runtime.GOOS+"/"+runtime.GOARCH]
	if err = verifyCached(path, r.sha); err != nil {
		if os.IsNotExist(err) {
			return "", diagnostic("UI_CSS_TOOL", "run go tool cicadel ui css install once before building CSS")
		}
		return "", err
	}
	return path, nil
}

func downloadClient() *http.Client {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	} else {
		transport = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	var tlsConfig *tls.Config
	if transport.TLSClientConfig != nil {
		tlsConfig = transport.TLSClientConfig.Clone()
	} else {
		tlsConfig = &tls.Config{}
	}
	if tlsConfig.MinVersion < tls.VersionTLS13 {
		tlsConfig.MinVersion = tls.VersionTLS13
	}
	transport.TLSClientConfig = tlsConfig
	return &http.Client{
		Timeout:   3 * time.Minute,
		Transport: transport,
	}
}

// Install is the only operation that downloads a tool. Build/check never install.
func Install(ctx context.Context, out io.Writer) error {
	path, err := binaryPath()
	if err != nil {
		return err
	}
	r := releases[runtime.GOOS+"/"+runtime.GOARCH]
	if verify(path, r.sha) == nil {
		_, err = fmt.Fprintln(out, "Tailwind "+Version+" already installed")
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://github.com/tailwindlabs/tailwindcss/releases/download/"+Version+"/"+r.name, nil)
	if err != nil {
		return err
	}
	res, err := downloadClient().Do(request)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Tailwind download: %s", res.Status)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, io.LimitReader(res.Body, 256<<20))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = verify(f.Name(), r.sha); err != nil {
		return err
	}
	if err = os.Chmod(f.Name(), 0755); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Installed Tailwind "+Version+" at "+path)
	return err
}

// Build invokes the pinned compiler with minification, then atomically replaces
// output. Check mode compares a fresh build without changing the committed file.
func Build(ctx context.Context, root string, check bool) error {
	_, err := BuildReport(ctx, root, check)
	return err
}

// Report describes a successful Build: the configured output path, relative
// to the project root, and whether its content was replaced.
type Report struct {
	Output  string
	Changed bool
}

// BuildReport is Build that also reports whether the output file changed.
func BuildReport(ctx context.Context, root string, check bool) (Report, error) {
	c, changed, err := build(ctx, root, check)
	return Report{Output: filepath.ToSlash(c.Output), Changed: changed}, err
}

func build(ctx context.Context, root string, check bool) (c Config, changed bool, err error) {
	root, err = filepath.Abs(root)
	if err != nil {
		return c, false, err
	}
	c, err = load(root)
	if err != nil {
		return c, false, err
	}
	bin, err := executable()
	if err != nil {
		return c, false, err
	}
	input := filepath.Join(root, c.Input)
	source, err := os.ReadFile(input)
	if err != nil {
		return c, false, err
	}
	// Existing projects can have source(none) and explicit .templ-only globs.
	// Include authored TSX independently of the generated Go files.
	rel, err := filepath.Rel(filepath.Dir(input), root)
	if err != nil {
		return c, false, err
	}
	source = append(source, []byte(fmt.Sprintf("\n@source %q;\n", filepath.ToSlash(rel)+"/**/*.tsx"))...)
	if len(c.Packages) > 0 {
		for _, pkg := range c.Packages {
			if strings.HasPrefix(pkg, "-") || strings.ContainsAny(pkg, " \t\r\n") || strings.Contains(pkg, "...") || pkg == "" {
				return c, false, diagnostic("UI_CSS_CONFIG", "packages must be exact Go import paths")
			}
		}
		args := make([]string, 0, 4+len(c.Packages))
		args = append(args, "list", "-mod=readonly", "-find", "-json")
		args = append(args, c.Packages...)
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir = root
		data, e := cmd.Output()
		if e != nil {
			return c, false, diagnostic("UI_CSS_PACKAGE", "cannot resolve packages ("+strings.Join(c.Packages, ", ")+"): install with go get and register explicitly")
		}
		dirs := make(map[string]string, len(c.Packages))
		dec := json.NewDecoder(bytes.NewReader(data))
		for dec.More() {
			var p struct {
				ImportPath string
				Dir        string
			}
			if e = dec.Decode(&p); e != nil {
				return c, false, diagnostic("UI_CSS_PACKAGE", "invalid go list output: "+e.Error())
			}
			if p.ImportPath != "" {
				dirs[p.ImportPath] = p.Dir
			}
		}
		for _, pkg := range c.Packages {
			dir := dirs[pkg]
			if dir == "" {
				return c, false, diagnostic("UI_CSS_PACKAGE", "missing package directory: "+pkg)
			}
			if strings.ContainsAny(dir, "\n\r\x00") {
				return c, false, diagnostic("UI_CSS_PACKAGE", "invalid source directory")
			}
			source = append(source, []byte("\n@source "+fmt.Sprintf("%q", filepath.ToSlash(dir))+";\n")...)
		}
	}
	// Preserve CSS-relative imports and @source paths by staging beside the input.
	tmp, err := os.CreateTemp(filepath.Dir(input), ".cicadel-tailwind-*.css")
	if err != nil {
		return c, false, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(source)
	closeErr := tmp.Close()
	if err != nil {
		return c, false, err
	}
	if closeErr != nil {
		return c, false, closeErr
	}
	// stdout avoids scanning the output and permits a read-only freshness check.
	cmd := exec.CommandContext(ctx, bin, "--input", tmp.Name(), "--minify")
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return c, false, diagnostic("UI_CSS_BUILD", strings.TrimSpace(stderr.String())+": "+err.Error())
	}
	target := filepath.Join(root, c.Output)
	old, readErr := os.ReadFile(target)
	if readErr == nil && bytes.Equal(old, output) {
		return c, false, nil
	}
	if check {
		return c, false, diagnostic("UI_CSS_STALE", c.Output+" is missing or stale; run go tool cicadel ui build")
	}
	if err = os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return c, false, err
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".css-*")
	if err != nil {
		return c, false, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(output)
	closeErr = f.Close()
	if err != nil {
		return c, false, err
	}
	if closeErr != nil {
		return c, false, closeErr
	}
	if err = os.Chmod(f.Name(), 0644); err != nil {
		return c, false, err
	}
	if err = os.Rename(f.Name(), target); err != nil {
		return c, false, err
	}
	return c, true, nil
}
