package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
)

const staticUsage = "usage: cicadel static <build|check|serve> [flags]"

func runStatic(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return usage(staticUsage)
	}
	switch args[0] {
	case "help", "--help", "-h":
		printStaticHelp(out)
		return nil
	case "build":
		return runStaticBuild(ctx, args[1:], out, errOut)
	case "check":
		return runStaticCheck(ctx, args[1:], out, errOut)
	case "serve":
		return runStaticServe(ctx, args[1:], out)
	default:
		return usage("unknown static subcommand %q\n%s", args[0], staticUsage)
	}
}

func printStaticHelp(out io.Writer) {
	fmt.Fprintln(out, "cicadel static — build, verify, and serve frozen static sites")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Subcommands:")
	fmt.Fprintln(out, "  build [flags]  Compile UI assets and run manage.go staticsite:build")
	fmt.Fprintln(out, "    --dir DIR       Project directory (default .)")
	fmt.Fprintln(out, "    --out DIR       Output directory override")
	fmt.Fprintln(out, "    --base-url URL  Public base URL override")
	fmt.Fprintln(out, "    --skip-ui       Skip UI template/CSS build before static export")
	fmt.Fprintln(out, "    --json          Emit JSON build report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  check [flags]  Run manage.go staticsite:check without modifying OutputDir")
	fmt.Fprintln(out, "    --dir DIR       Project directory (default .)")
	fmt.Fprintln(out, "    --out DIR       Output directory override")
	fmt.Fprintln(out, "    --base-url URL  Public base URL override")
	fmt.Fprintln(out, "    --json          Emit JSON check report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  serve [flags]  Serve a built static site directory locally")
	fmt.Fprintln(out, "    --dir DIR       Directory to serve (default public)")
	fmt.Fprintln(out, "    --addr HOST:PORT Listen address (default 127.0.0.1:4173)")
}

func runStaticBuild(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("static build", flag.ContinueOnError)
	fs.SetOutput(errOut)
	dir := fs.String("dir", ".", "project directory")
	outDir := fs.String("out", "", "output directory override")
	baseURL := fs.String("base-url", "", "public base URL override")
	skipUI := fs.Bool("skip-ui", false, "skip UI build step")
	jsonOut := fs.Bool("json", false, "emit JSON build report")

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("usage: cicadel static build [--dir DIR] [--out DIR] [--base-url URL] [--skip-ui] [--json]")
	}

	projectDir := strings.TrimSpace(*dir)
	if projectDir == "" {
		projectDir = "."
	}

	if !*skipUI && hasUISources(projectDir) {
		if _, err := uic.BuildDir(ctx, projectDir, false); err != nil {
			return fmt.Errorf("static build: ui build failed: %w", err)
		}
	}

	cmdArgs := []string{"staticsite:build"}
	if *outDir != "" {
		cmdArgs = append(cmdArgs, "--out", *outDir)
	}
	if *baseURL != "" {
		cmdArgs = append(cmdArgs, "--base-url", *baseURL)
	}
	if *jsonOut {
		cmdArgs = append(cmdArgs, "--json")
	}
	return runProjectManageCommand(ctx, projectDir, cmdArgs, out, errOut)
}

func runStaticCheck(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("static check", flag.ContinueOnError)
	fs.SetOutput(errOut)
	dir := fs.String("dir", ".", "project directory")
	outDir := fs.String("out", "", "output directory override")
	baseURL := fs.String("base-url", "", "public base URL override")
	jsonOut := fs.Bool("json", false, "emit JSON check report")

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("usage: cicadel static check [--dir DIR] [--out DIR] [--base-url URL] [--json]")
	}

	projectDir := strings.TrimSpace(*dir)
	if projectDir == "" {
		projectDir = "."
	}

	cmdArgs := []string{"staticsite:check"}
	if *outDir != "" {
		cmdArgs = append(cmdArgs, "--out", *outDir)
	}
	if *baseURL != "" {
		cmdArgs = append(cmdArgs, "--base-url", *baseURL)
	}
	if *jsonOut {
		cmdArgs = append(cmdArgs, "--json")
	}
	return runProjectManageCommand(ctx, projectDir, cmdArgs, out, errOut)
}

func runProjectManageCommand(ctx context.Context, projectDir string, manageArgs []string, out, errOut io.Writer) error {
	target := "."
	if info, err := os.Stat(filepath.Join(projectDir, "manage.go")); err == nil && !info.IsDir() {
		target = "manage.go"
	}
	goArgs := append([]string{"run", target}, manageArgs...)
	cmd := exec.CommandContext(ctx, "go", goArgs...)
	cmd.Dir = projectDir
	cmd.Stdout = out
	cmd.Stderr = errOut
	return cmd.Run()
}

func hasUISources(root string) bool {
	if _, err := os.Stat(filepath.Join(root, "ui.css.json")); err == nil {
		return true
	}
	found := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root {
				name := d.Name()
				if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "public" || name == "testdata" {
					return filepath.SkipDir
				}
				if _, modErr := os.Stat(filepath.Join(p, "go.mod")); modErr == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if strings.HasSuffix(p, ".templ") || strings.HasSuffix(p, ".tsx") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func runStaticServe(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("static serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dir := fs.String("dir", "public", "directory to serve")
	addr := fs.String("addr", "127.0.0.1:4173", "listen address")

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 0 {
		return usage("usage: cicadel static serve [--dir DIR] [--addr HOST:PORT]")
	}

	serveDir := strings.TrimSpace(*dir)
	if serveDir == "" {
		serveDir = "public"
	}
	info, err := os.Stat(serveDir)
	if err != nil {
		return fmt.Errorf("static serve %q: %w", serveDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("static serve: %q is not a directory", serveDir)
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Serving static site %s at http://%s\n", serveDir, ln.Addr().String())
	return serveStaticListener(ctx, ln, serveDir)
}

func serveStaticListener(ctx context.Context, ln net.Listener, dir string) error {
	srv := &http.Server{
		Handler:           newStaticFileHandler(dir),
		ReadHeaderTimeout: 10 * time.Second,
	}
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ln)
	}()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		if err != nil {
			_ = srv.Close()
		}
		<-done
		return err
	}
}

type staticRedirectRule struct {
	from   string
	to     string
	status int
}

func parseStaticRedirects(data string) []staticRedirectRule {
	var rules []staticRedirectRule
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		status := http.StatusMovedPermanently
		if len(fields) >= 3 {
			rawCode := strings.TrimSuffix(fields[2], "!")
			if code, err := strconv.Atoi(rawCode); err == nil && code >= 300 && code < 400 {
				status = code
			}
		}
		rules = append(rules, staticRedirectRule{from: fields[0], to: fields[1], status: status})
	}
	return rules
}

func matchStaticRedirect(rules []staticRedirectRule, reqPath string) (string, int, bool) {
	for _, rule := range rules {
		if rule.from == reqPath {
			return rule.to, rule.status, true
		}
		if strings.HasSuffix(rule.from, "/*") {
			prefix := strings.TrimSuffix(rule.from, "*")
			if strings.HasPrefix(reqPath, prefix) {
				splat := strings.TrimPrefix(reqPath, prefix)
				return strings.ReplaceAll(rule.to, ":splat", splat), rule.status, true
			}
		}
	}
	return "", 0, false
}

func newStaticFileHandler(dir string) http.Handler {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	var rules []staticRedirectRule
	if raw, readErr := os.ReadFile(filepath.Join(absDir, "_redirects")); readErr == nil {
		rules = parseStaticRedirects(string(raw))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		reqPath := r.URL.Path
		if reqPath == "" {
			reqPath = "/"
		}
		if target, status, ok := matchStaticRedirect(rules, reqPath); ok {
			http.Redirect(w, r, target, status)
			return
		}
		cleaned := path.Clean("/" + reqPath)
		rel := strings.TrimPrefix(cleaned, "/")
		if strings.Contains(rel, "..") {
			serveCLINotFound(w, r, absDir)
			return
		}
		fullPath, ok := resolveCLIStaticFile(absDir, rel, strings.HasSuffix(reqPath, "/"))
		if !ok {
			serveCLINotFound(w, r, absDir)
			return
		}
		if !strings.HasSuffix(reqPath, "/") && strings.HasSuffix(fullPath, string(filepath.Separator)+"index.html") {
			if info, statErr := os.Stat(filepath.Join(absDir, filepath.FromSlash(rel))); statErr == nil && info.IsDir() {
				dest := reqPath + "/"
				if r.URL.RawQuery != "" {
					dest += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, dest, http.StatusMovedPermanently)
				return
			}
		}
		serveCLIFileWithMIME(w, r, fullPath)
	})
}

func resolveCLIStaticFile(root, rel string, trailingSlash bool) (string, bool) {
	if rel == "" {
		idx := filepath.Join(root, "index.html")
		if info, err := os.Stat(idx); err == nil && info.Mode().IsRegular() {
			return idx, true
		}
		return "", false
	}
	candidate := filepath.Join(root, filepath.FromSlash(rel))
	relCheck, err := filepath.Rel(root, candidate)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", false
	}
	if info, statErr := os.Stat(candidate); statErr == nil {
		if info.IsDir() {
			idx := filepath.Join(candidate, "index.html")
			if idxInfo, idxErr := os.Stat(idx); idxErr == nil && idxInfo.Mode().IsRegular() {
				return idx, true
			}
			return "", false
		}
		if !trailingSlash && info.Mode().IsRegular() {
			return candidate, true
		}
	}
	idx := filepath.Join(candidate, "index.html")
	if info, statErr := os.Stat(idx); statErr == nil && info.Mode().IsRegular() {
		return idx, true
	}
	return "", false
}

func serveCLINotFound(w http.ResponseWriter, r *http.Request, root string) {
	if data, err := os.ReadFile(filepath.Join(root, "404.html")); err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}
	http.NotFound(w, r)
}

func serveCLIFileWithMIME(w http.ResponseWriter, r *http.Request, fullPath string) {
	ext := strings.ToLower(filepath.Ext(fullPath))
	switch ext {
	case ".md", ".markdown":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	case ".txt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	case ".json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	case ".xml":
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	default:
		if ct := mime.TypeByExtension(ext); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, fullPath)
}
