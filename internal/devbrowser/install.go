package devbrowser

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const version = "159.0.8154.112"

var builds = map[string]struct{ platform, sum string }{
	"darwin/arm64":  {"mac-arm64", "8f64b835cbc04ab0a6f6cf014fcf5b1acd97bc386045e96d5e3d8fddc9714a54"},
	"darwin/amd64":  {"mac-x64", "07deeee4d25bd2e561f7c5c215dd777e0d691f2088956f73d473323a8d3075a8"},
	"linux/amd64":   {"linux64", "698e182d4e1144476a76e1453057a7cd8b4a5532270ff8813942df620b02a802"},
	"linux/arm64":   {"linux-arm64", "c9133d3f2ab193c266b6b5611e65d30813c8168896e15d00440df4030757bd00"},
	"windows/amd64": {"win64", "7ad3b156ffc0c19e6cb6ecb2767c00b4d97496425d1792688e1a98bed58e8ccd"},
	"windows/386":   {"win32", "05114b94562f38218fcf7fc85ff58f88228f123c73680366206074f2b13dad92"},
}

func cachePath() (string, string, error) {
	b, ok := builds[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", "", errors.New("no pinned Chrome for this platform, set CICADEL_CHROME_PATH")
	}
	dir, err := os.UserCacheDir()
	name := "chrome-headless-shell"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, "cicadel", "chrome", version), filepath.Join("chrome-headless-shell-"+b.platform, name), err
}

var ErrNoChrome = errors.New("no Chrome found, set CICADEL_CHROME_PATH or run cicadel dev browser install")

func FindChrome(path string) (string, error) {
	if path == "" {
		path = os.Getenv("CICADEL_CHROME_PATH")
	}
	if path != "" {
		return exec.LookPath(path)
	}
	var candidates []string
	if dir, name, err := cachePath(); err == nil {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	switch runtime.GOOS {
	case "darwin":
		for _, app := range []string{"Google Chrome", "Chromium", "Brave Browser", "Microsoft Edge"} {
			candidates = append(candidates, "/Applications/"+app+".app/Contents/MacOS/"+app)
		}
	case "windows":
		for _, root := range []string{"PROGRAMFILES", "PROGRAMFILES(X86)", "LOCALAPPDATA"} {
			if dir := os.Getenv(root); dir != "" {
				for _, p := range []string{"Google/Chrome/Application/chrome.exe", "Chromium/Application/chrome.exe", "BraveSoftware/Brave-Browser/Application/brave.exe", "Microsoft/Edge/Application/msedge.exe"} {
					candidates = append(candidates, filepath.Join(dir, p))
				}
			}
		}
	}
	for _, p := range append(candidates, "chrome-headless-shell", "headless_shell", "headless-shell", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "brave-browser", "brave", "microsoft-edge", "msedge") {
		if bin, err := exec.LookPath(p); err == nil {
			return bin, nil
		}
	}
	return "", ErrNoChrome
}

func Install(ctx context.Context) (string, error) {
	dir, name, err := cachePath()
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, name)
	if _, err = exec.LookPath(bin); err == nil {
		return bin, nil
	}
	if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".install-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	build := builds[runtime.GOOS+"/"+runtime.GOARCH]
	raw := fmt.Sprintf("https://storage.googleapis.com/chrome-for-testing-public/%s/%s/chrome-headless-shell-%s.zip", version, build.platform, build.platform)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("Chrome download: %s", res.Status)
	}
	root := filepath.Join(tmp, "verified")
	if err = unpack(res.Body, tmp, root, build.sum); err != nil {
		return "", err
	}
	if _, err = exec.LookPath(filepath.Join(root, name)); err != nil {
		return "", err
	}
	if err = os.Rename(root, dir); err != nil {
		return "", err
	}
	return bin, nil
}

func unpack(src io.Reader, tmp, root, sum string) error {
	f, err := os.CreateTemp(tmp, "*.zip")
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(src, 256<<20))
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != sum {
		return errors.New("Chrome archive SHA-256 mismatch")
	}
	z, err := zip.NewReader(f, n)
	if err != nil {
		return err
	}
	for _, entry := range z.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		name, err := filepath.Localize(entry.Name)
		if err != nil || !filepath.IsLocal(name) || !entry.Mode().IsRegular() || strings.Contains(entry.Name, "\\") {
			return errors.New("invalid Chrome archive path")
		}
		dest := filepath.Join(root, name)
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		src, err := entry.Open()
		if err != nil {
			return err
		}
		dst, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|entry.Mode().Perm()&0100)
		if err != nil {
			src.Close()
			return err
		}
		_, err = io.Copy(dst, src)
		if err = errors.Join(err, dst.Close(), src.Close()); err != nil {
			return err
		}
	}
	return nil
}
