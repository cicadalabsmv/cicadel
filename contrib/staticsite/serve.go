package staticsite

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ParseRedirects parses a Cloudflare Pages / Netlify _redirects file.
// Lines starting with '#' and blank lines are ignored.
func ParseRedirects(data string) []Redirect {
	var out []Redirect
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
		out = append(out, Redirect{
			From:   fields[0],
			To:     fields[1],
			Status: status,
		})
	}
	return out
}

// NewFileServer returns an http.Handler that serves a built static site
// directory with pretty directory index resolution, custom 404.html,
// _redirects rules, and clean Content-Type headers (.md, .txt, etc.).
func NewFileServer(dir string) http.Handler {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	var redirects []Redirect
	if raw, readErr := os.ReadFile(filepath.Join(absDir, "_redirects")); readErr == nil {
		redirects = ParseRedirects(string(raw))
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

		// 1. Check _redirects rules first.
		if target, status, matched := matchRedirect(redirects, reqPath); matched {
			http.Redirect(w, r, target, status)
			return
		}

		// 2. Reject path traversal cleanly.
		cleaned := path.Clean("/" + reqPath)
		rel := strings.TrimPrefix(cleaned, "/")
		if strings.Contains(rel, "..") {
			serveStaticNotFound(w, r, absDir)
			return
		}

		// 3. Resolve exact file or directory index.html.
		fullPath, ok := resolveStaticFile(absDir, rel, strings.HasSuffix(reqPath, "/"))
		if !ok {
			serveStaticNotFound(w, r, absDir)
			return
		}

		// Redirect /dir -> /dir/ when serving a directory's index.html.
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

		serveFileWithMIME(w, r, fullPath)
	})
}

// Serve listens on addr and serves the built static site in dir until ctx is
// canceled.
func Serve(ctx context.Context, dir, addr string) error {
	if strings.TrimSpace(dir) == "" {
		dir = "public"
	}
	if strings.TrimSpace(addr) == "" {
		addr = "127.0.0.1:4173"
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("staticsite: serve %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("staticsite: %q is not a directory", dir)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           NewFileServer(dir),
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

func matchRedirect(rules []Redirect, reqPath string) (string, int, bool) {
	for _, rule := range rules {
		status := rule.Status
		if status == 0 {
			status = http.StatusMovedPermanently
		}
		if rule.From == reqPath {
			return rule.To, status, true
		}
		if strings.HasSuffix(rule.From, "/*") {
			prefix := strings.TrimSuffix(rule.From, "*")
			if strings.HasPrefix(reqPath, prefix) {
				splat := strings.TrimPrefix(reqPath, prefix)
				target := strings.ReplaceAll(rule.To, ":splat", splat)
				return target, status, true
			}
		}
	}
	return "", 0, false
}

func resolveStaticFile(root, rel string, trailingSlash bool) (string, bool) {
	if rel == "" {
		candidate := filepath.Join(root, "index.html")
		if isRegularFile(candidate) {
			return candidate, true
		}
		return "", false
	}
	candidate := filepath.Join(root, filepath.FromSlash(rel))
	if !withinDir(root, candidate) {
		return "", false
	}
	if info, err := os.Stat(candidate); err == nil {
		if info.IsDir() {
			idx := filepath.Join(candidate, "index.html")
			if isRegularFile(idx) {
				return idx, true
			}
			return "", false
		}
		if !trailingSlash && info.Mode().IsRegular() {
			return candidate, true
		}
	}
	idx := filepath.Join(candidate, "index.html")
	if isRegularFile(idx) {
		return idx, true
	}
	return "", false
}

func serveStaticNotFound(w http.ResponseWriter, r *http.Request, root string) {
	notFoundPath := filepath.Join(root, "404.html")
	if data, err := os.ReadFile(notFoundPath); err == nil {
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

func serveFileWithMIME(w http.ResponseWriter, r *http.Request, fullPath string) {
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

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func withinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
