package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"golang.org/x/mod/modfile"
)

const e2eUsage = "usage: cicadel e2e <install|test|record|gallery> [flags]"

// Injectable seams for unit testing without downloading Chrome or running ffmpeg.
var (
	e2eCheckEnvironment           = e2e.CheckEnvironment
	e2eCheckEnvironmentWithChrome = e2e.CheckEnvironmentWithChrome
	e2eInstallBrowser             = e2e.InstallBrowser
	e2eFindFFmpeg                 = video.FindFFmpeg
	e2eComposeVideo               = video.Compose
)

func runE2E(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return usage(e2eUsage)
	}
	switch args[0] {
	case "help", "--help", "-h":
		printE2EHelp(out)
		return nil
	case "install":
		return runE2EInstall(ctx, args[1:], out)
	case "test":
		return runE2ETest(ctx, args[1:], out, errOut)
	case "record":
		return runE2ERecord(ctx, args[1:], out, errOut)
	case "gallery":
		return runE2EGallery(ctx, args[1:], out)
	default:
		return usage("unknown e2e subcommand %q\n%s", args[0], e2eUsage)
	}
}

func printE2EHelp(out io.Writer) {
	fmt.Fprintln(out, "cicadel e2e — pure-Go browser E2E runner, video recorder, and review gallery")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Subcommands:")
	fmt.Fprintln(out, "  install [--check] [--json]")
	fmt.Fprintln(out, "    Install pinned headless Chrome (or check Chrome and ffmpeg/ffprobe availability with --check)")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  test [--dir DIR] [--pkg PKG] [--run PATTERN] [--race] [--timeout DUR] [-- GO_TEST_ARGS]")
	fmt.Fprintln(out, "    Run fast headless E2E tests with CICADEL_E2E_VIDEO=0 (zero ffmpeg requirement)")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  record [--dir DIR] [--role ROLE] [--viewport desktop|tablet|mobile|WxH] [--out DIR] [--keep-clips] [--pkg PKG] [--run PATTERN] [--timeout DUR] [--json] [-- GO_TEST_ARGS]")
	fmt.Fprintln(out, "    Record workflow E2E videos and compose per-role chaptered MP4 reels and manifest.json")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  gallery [--dir DIR] [--in MANIFEST] [--out DIR] [--serve] [--addr HOST:PORT]")
	fmt.Fprintln(out, "    Generate a self-contained static HTML review gallery (and optionally serve on loopback)")
}

func runE2EInstall(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("e2e install", flag.ContinueOnError)
	fs.SetOutput(out)
	checkOnly := fs.Bool("check", false, "check Chrome and ffmpeg/ffprobe availability without installing")
	jsonOut := fs.Bool("json", false, "emit JSON environment status")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel e2e install [--check] [--json]")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("e2e install takes no positional arguments\nusage: cicadel e2e install [--check] [--json]")
	}

	var status e2e.EnvironmentStatus
	if *checkOnly {
		status = e2eCheckEnvironment()
	} else {
		bin, err := e2eInstallBrowser(ctx)
		if err != nil {
			return fmt.Errorf("install pinned browser: %w", err)
		}
		status = e2eCheckEnvironmentWithChrome(bin)
	}

	if *jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(status); err != nil {
			return err
		}
	} else {
		if err := formatE2EEnvironment(out, status); err != nil {
			return err
		}
	}

	if !status.ChromeAvailable {
		hint := status.ChromeInstallHint
		if hint == "" {
			hint = "cicadel e2e install"
		}
		if status.ChromeError != "" {
			return fmt.Errorf("headless Chrome unavailable: %s (run: %s)", status.ChromeError, hint)
		}
		return fmt.Errorf("headless Chrome unavailable (run: %s)", hint)
	}
	return nil
}

func formatE2EEnvironment(out io.Writer, status e2e.EnvironmentStatus) error {
	if status.ChromeAvailable {
		if _, err := fmt.Fprintf(out, "chrome: ok (%s)\n", status.ChromePath); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "chrome: missing (%s)\n", status.ChromeError); err != nil {
			return err
		}
		if status.ChromeInstallHint != "" {
			if _, err := fmt.Fprintf(out, "  install: %s\n", status.ChromeInstallHint); err != nil {
				return err
			}
		}
	}

	if status.FFmpegAvailable {
		if _, err := fmt.Fprintf(out, "ffmpeg: ok (%s, %s)\n", status.FFmpegPath, status.FFprobePath); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "ffmpeg: missing (%s)\n", status.FFmpegError); err != nil {
			return err
		}
		if status.FFmpegInstallHint != "" {
			if _, err := fmt.Fprintf(out, "  install: %s (required only for 'cicadel e2e record')\n", status.FFmpegInstallHint); err != nil {
				return err
			}
		}
	}
	return nil
}

func runE2ETest(ctx context.Context, args []string, out, errOut io.Writer) error {
	flagArgs, extraArgs := splitDashDash(args)
	fs := flag.NewFlagSet("e2e test", flag.ContinueOnError)
	fs.SetOutput(out)
	dir := fs.String("dir", ".", "project root directory")
	runPattern := fs.String("run", "", "go test -run regexp pattern")
	race := fs.Bool("race", false, "enable Go race detector (-race)")
	timeout := fs.String("timeout", "", "go test -timeout duration (for example 5m)")
	var pkgs []string
	fs.Func("pkg", "target package pattern (default ./..., may be repeated)", func(v string) error {
		v = strings.TrimSpace(v)
		if v == "" {
			return fmt.Errorf("pkg pattern must not be empty")
		}
		pkgs = append(pkgs, v)
		return nil
	})
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel e2e test [--dir DIR] [--pkg PKG] [--run PATTERN] [--race] [--timeout DUR] [-- GO_TEST_ARGS]")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}

	pos, err := parseInterspersedFlags(fs, flagArgs)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("unexpected positional arguments %v (pass extra go test flags after '--')", pos)
	}
	if *timeout != "" {
		if _, err := time.ParseDuration(*timeout); err != nil {
			return usage("invalid --timeout %q: %v", *timeout, err)
		}
	}

	absDir, err := resolveExistingDir(*dir)
	if err != nil {
		return err
	}

	goArgs := []string{"test"}
	if *race {
		goArgs = append(goArgs, "-race")
	}
	if *runPattern != "" {
		goArgs = append(goArgs, "-run", *runPattern)
	}
	if *timeout != "" {
		goArgs = append(goArgs, "-timeout", *timeout)
	}
	goArgs = append(goArgs, extraArgs...)
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	goArgs = append(goArgs, pkgs...)

	env := setCLIEnv(os.Environ(), "CICADEL_E2E_VIDEO", "0")
	env = applyE2EGoWorkEnv(env, absDir)

	cmd := exec.CommandContext(ctx, "go", goArgs...)
	cmd.Dir = absDir
	cmd.Env = env
	cmd.Stdout = out
	cmd.Stderr = errOut
	return cmd.Run()
}

func runE2ERecord(ctx context.Context, args []string, out, errOut io.Writer) error {
	flagArgs, extraArgs := splitDashDash(args)
	fs := flag.NewFlagSet("e2e record", flag.ContinueOnError)
	fs.SetOutput(out)
	dir := fs.String("dir", ".", "project root directory")
	role := fs.String("role", "", "filter workflows to a single role (CICADEL_E2E_ROLE)")
	viewportRaw := fs.String("viewport", "", "emulated viewport preset (desktop|tablet|mobile) or WxH")
	outDir := fs.String("out", "", "output directory for merged reels and manifest.json (default <dir>/videos)")
	keepClips := fs.Bool("keep-clips", false, "preserve raw per-test clips under <out>/clips")
	runPattern := fs.String("run", "", "go test -run regexp pattern")
	timeout := fs.String("timeout", "", "go test -timeout duration (for example 10m)")
	jsonOut := fs.Bool("json", false, "emit resulting video.Manifest JSON")
	var pkgs []string
	fs.Func("pkg", "target package pattern (default ./..., may be repeated)", func(v string) error {
		v = strings.TrimSpace(v)
		if v == "" {
			return fmt.Errorf("pkg pattern must not be empty")
		}
		pkgs = append(pkgs, v)
		return nil
	})
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel e2e record [--dir DIR] [--role ROLE] [--viewport desktop|tablet|mobile|WxH] [--out DIR] [--keep-clips] [--pkg PKG] [--run PATTERN] [--timeout DUR] [--json] [-- GO_TEST_ARGS]")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}

	pos, err := parseInterspersedFlags(fs, flagArgs)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("unexpected positional arguments %v (pass extra go test flags after '--')", pos)
	}
	if *timeout != "" {
		if _, err := time.ParseDuration(*timeout); err != nil {
			return usage("invalid --timeout %q: %v", *timeout, err)
		}
	}

	var parsedVP e2e.Viewport
	if strings.TrimSpace(*viewportRaw) != "" {
		parsedVP, err = e2e.ParseViewport(*viewportRaw)
		if err != nil {
			return usage("%v", err)
		}
	}

	ffmpegPath, ffprobePath, err := e2eFindFFmpeg()
	if err != nil {
		hint := video.FFmpegInstallHint()
		if strings.Contains(err.Error(), hint) {
			return fmt.Errorf("cicadel e2e record requires ffmpeg/ffprobe: %w", err)
		}
		return fmt.Errorf("cicadel e2e record requires ffmpeg/ffprobe: %w; install with: %s", err, hint)
	}

	absDir, err := resolveExistingDir(*dir)
	if err != nil {
		return err
	}

	resolvedOut := strings.TrimSpace(*outDir)
	if resolvedOut == "" {
		resolvedOut = filepath.Join(absDir, "videos")
	}
	absOutDir, err := filepath.Abs(resolvedOut)
	if err != nil {
		return err
	}

	var clipsDir string
	if *keepClips {
		clipsDir = filepath.Join(absOutDir, "clips")
		if err := os.RemoveAll(clipsDir); err != nil {
			return fmt.Errorf("clean clips dir %s: %w", clipsDir, err)
		}
		if err := os.MkdirAll(clipsDir, 0o755); err != nil {
			return fmt.Errorf("create clips dir %s: %w", clipsDir, err)
		}
	} else {
		clipsDir, err = os.MkdirTemp("", "cicadel-e2e-clips-*")
		if err != nil {
			return fmt.Errorf("create temporary clips dir: %w", err)
		}
		defer os.RemoveAll(clipsDir)
	}

	goArgs := []string{"test"}
	if *runPattern != "" {
		goArgs = append(goArgs, "-run", *runPattern)
	}
	if *timeout != "" {
		goArgs = append(goArgs, "-timeout", *timeout)
	}
	goArgs = append(goArgs, extraArgs...)
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	goArgs = append(goArgs, pkgs...)

	env := setCLIEnv(os.Environ(), "CICADEL_E2E_VIDEO", "1")
	env = setCLIEnv(env, "CICADEL_E2E_OUT_DIR", clipsDir)
	if trimmedRole := strings.TrimSpace(*role); trimmedRole != "" {
		env = setCLIEnv(env, "CICADEL_E2E_ROLE", trimmedRole)
	}
	if strings.TrimSpace(*viewportRaw) != "" {
		env = setCLIEnv(env, "CICADEL_E2E_VIEWPORT", parsedVP.Name)
	}
	env = applyE2EGoWorkEnv(env, absDir)

	cmd := exec.CommandContext(ctx, "go", goArgs...)
	cmd.Dir = absDir
	cmd.Env = env
	if *jsonOut {
		cmd.Stdout = errOut
	} else {
		cmd.Stdout = out
	}
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("e2e tests failed: %w", err)
	}

	manifest, err := e2eComposeVideo(ctx, video.ComposeOptions{
		ClipsDir:    clipsDir,
		OutDir:      absOutDir,
		KeepClips:   *keepClips,
		FFmpegPath:  ffmpegPath,
		FFprobePath: ffprobePath,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(manifest)
	}

	manifestPath := filepath.Join(absOutDir, "manifest.json")
	totalChapters := 0
	for _, r := range manifest.Reels {
		totalChapters += len(r.Chapters)
	}
	if _, err := fmt.Fprintf(out, "e2e record: %d reel(s), %d chapter(s)\n", len(manifest.Reels), totalChapters); err != nil {
		return err
	}
	for _, r := range manifest.Reels {
		if _, err := fmt.Fprintf(out, "  %-16s %-8s %s (%d chapter(s), %.1fs)\n",
			r.Role,
			r.Viewport,
			r.VideoPath,
			len(r.Chapters),
			float64(r.DurationMS)/1000.0,
		); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "manifest: %s\n", manifestPath)
	return err
}

func runE2EGallery(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("e2e gallery", flag.ContinueOnError)
	fs.SetOutput(out)
	dir := fs.String("dir", ".", "project root directory")
	inManifest := fs.String("in", "", "path to manifest.json (default <dir>/videos/manifest.json)")
	outDir := fs.String("out", "", "output directory for index.html (default manifest directory)")
	serve := fs.Bool("serve", false, "serve the generated gallery over a local loopback HTTP server")
	addr := fs.String("addr", "127.0.0.1:4173", "loopback listen address when --serve is set")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel e2e gallery [--dir DIR] [--in MANIFEST] [--out DIR] [--serve] [--addr HOST:PORT]")
		fmt.Fprintln(fs.Output())
		fs.PrintDefaults()
	}

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("e2e gallery takes no positional arguments\nusage: cicadel e2e gallery [--dir DIR] [--in MANIFEST] [--out DIR] [--serve] [--addr HOST:PORT]")
	}

	if *serve {
		if err := validateLoopbackAddr(*addr); err != nil {
			return usage("%v", err)
		}
	}

	absDir, err := resolveExistingDir(*dir)
	if err != nil {
		return err
	}

	manifestPath := strings.TrimSpace(*inManifest)
	resolvedOut := strings.TrimSpace(*outDir)
	if manifestPath == "" {
		if resolvedOut != "" && cliFileExists(filepath.Join(resolvedOut, "manifest.json")) {
			manifestPath = filepath.Join(resolvedOut, "manifest.json")
		} else {
			manifestPath = filepath.Join(absDir, "videos", "manifest.json")
		}
	}
	absManifest, err := filepath.Abs(manifestPath)
	if err != nil {
		return err
	}
	if resolvedOut == "" {
		resolvedOut = filepath.Dir(absManifest)
	}
	absOutDir, err := filepath.Abs(resolvedOut)
	if err != nil {
		return err
	}

	indexPath, err := video.GenerateGallery(absManifest, absOutDir)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "gallery: %s\n", indexPath); err != nil {
		return err
	}

	if !*serve {
		return nil
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *addr, err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !tcpAddr.IP.IsLoopback() {
		_ = ln.Close()
		return fmt.Errorf("refusing to bind gallery server to non-loopback address %q", ln.Addr().String())
	}

	fileServer := http.FileServer(http.Dir(absOutDir))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !isLoopbackRequestHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fileServer.ServeHTTP(w, r)
	})

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	if _, err := fmt.Fprintf(out, "serving gallery at http://%s\n", ln.Addr().String()); err != nil {
		_ = ln.Close()
		return err
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func splitDashDash(args []string) (flagArgs, extraArgs []string) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

func resolveExistingDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("directory %q is unavailable", dir)
	}
	return absDir, nil
}

func validateLoopbackAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || strings.TrimSpace(port) == "" {
		return fmt.Errorf("invalid --addr %q: expected loopback HOST:PORT (for example 127.0.0.1:4173)", addr)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("invalid --addr %q: gallery server only binds to loopback hosts (127.0.0.1, ::1, or localhost)", addr)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackRequestHost(hostHeader string) bool {
	if strings.TrimSpace(hostHeader) == "" {
		return false
	}
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	return isLoopbackHost(host)
}

func setCLIEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}

func cliFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// applyE2EGoWorkEnv preserves any explicit non-empty GOWORK in env, keeps Go
// workspace mode active when dir's module is listed in an enclosing go.work,
// and sets GOWORK=off for standalone modules outside any workspace.
func applyE2EGoWorkEnv(env []string, dir string) []string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "GOWORK" && strings.TrimSpace(v) != "" {
			return env
		}
	}
	if coveredByGoWork(dir) {
		return env
	}
	return setCLIEnv(env, "GOWORK", "off")
}

func coveredByGoWork(dir string) bool {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	absDir = evalCleanPath(absDir)
	modRoot := findGoModRoot(absDir)

	for cur := absDir; ; {
		workPath := filepath.Join(cur, "go.work")
		data, err := os.ReadFile(workPath)
		if err == nil {
			wf, parseErr := modfile.ParseWork(workPath, data, nil)
			if parseErr != nil {
				return false
			}
			for _, u := range wf.Use {
				useDir := u.Path
				if !filepath.IsAbs(useDir) {
					useDir = filepath.Join(cur, useDir)
				}
				useDir = evalCleanPath(useDir)
				if modRoot != "" {
					if useDir == modRoot {
						return true
					}
				} else if isSameOrSubdirPath(useDir, absDir) {
					return true
				}
			}
			return false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

func findGoModRoot(absDir string) string {
	for cur := absDir; ; {
		if cliFileExists(filepath.Join(cur, "go.mod")) {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func evalCleanPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

func isSameOrSubdirPath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
