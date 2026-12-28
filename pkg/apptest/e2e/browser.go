// Package e2e provides a pure-Go browser E2E testing engine built on top of
// Chrome DevTools Protocol (CDP), isolated multi-role browser contexts,
// auto-waiting semantic locators, automatic runtime health monitoring,
// security assertions, and optional workflow video clip capture.
//
// Production binaries should never import pkg/apptest/e2e.
package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"

	"github.com/cicadalabsmv/cicadel/internal/devbrowser"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
)

// FindChrome locates a local Chrome/Chromium executable using path,
// CICADEL_CHROME_PATH, Cicadel's pinned browser cache, standard OS locations,
// and (when no explicit path is provided) common user-cache headless shells.
func FindChrome(path string) (string, error) {
	bin, err := devbrowser.FindChrome(path)
	if err == nil {
		return bin, nil
	}
	if path != "" || os.Getenv("CICADEL_CHROME_PATH") != "" {
		return "", err
	}
	if fallback := findCachedHeadlessShell(); fallback != "" {
		return fallback, nil
	}
	return "", err
}

func findCachedHeadlessShell() string {
	cacheDir, err := os.UserCacheDir()
	if err != nil || cacheDir == "" {
		return ""
	}
	exe := "chrome-headless-shell"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	pattern := filepath.Join(cacheDir, "ms-playwright", "chromium_headless_shell-*", "chrome-headless-shell-*", exe)
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	// Prefer the newest cached build deterministically.
	sort.Strings(matches)
	for i := len(matches) - 1; i >= 0; i-- {
		if resolved, lookErr := exec.LookPath(matches[i]); lookErr == nil {
			return resolved
		}
	}
	return ""
}

// InstallBrowser downloads and verifies Cicadel's pinned headless Chrome binary.
func InstallBrowser(ctx context.Context) (string, error) {
	return devbrowser.Install(ctx)
}

// EnvironmentStatus reports local browser and ffmpeg availability with
// actionable install commands when missing.
type EnvironmentStatus struct {
	ChromeAvailable   bool   `json:"chrome_available"`
	ChromePath        string `json:"chrome_path,omitempty"`
	ChromeError       string `json:"chrome_error,omitempty"`
	ChromeInstallHint string `json:"chrome_install_hint,omitempty"`

	FFmpegAvailable   bool   `json:"ffmpeg_available"`
	FFmpegPath        string `json:"ffmpeg_path,omitempty"`
	FFprobePath       string `json:"ffprobe_path,omitempty"`
	FFmpegError       string `json:"ffmpeg_error,omitempty"`
	FFmpegInstallHint string `json:"ffmpeg_install_hint,omitempty"`
}

// Ready reports whether both Chrome and ffmpeg/ffprobe are available.
func (s EnvironmentStatus) Ready() bool {
	return s.ChromeAvailable && s.FFmpegAvailable
}

// CheckEnvironment inspects local Chrome and ffmpeg/ffprobe availability.
func CheckEnvironment() EnvironmentStatus {
	return CheckEnvironmentWithChrome("")
}

// CheckEnvironmentWithChrome inspects local Chrome (optionally at chromePath)
// and ffmpeg/ffprobe availability.
func CheckEnvironmentWithChrome(chromePath string) EnvironmentStatus {
	status := EnvironmentStatus{
		ChromeInstallHint: "cicadel e2e install",
		FFmpegInstallHint: video.FFmpegInstallHint(),
	}
	if bin, err := FindChrome(chromePath); err == nil {
		status.ChromeAvailable = true
		status.ChromePath = bin
		status.ChromeInstallHint = ""
	} else {
		status.ChromeError = err.Error()
	}

	if ffmpeg, ffprobe, err := video.FindFFmpeg(); err == nil {
		status.FFmpegAvailable = true
		status.FFmpegPath = ffmpeg
		status.FFprobePath = ffprobe
		status.FFmpegInstallHint = ""
	} else {
		status.FFmpegError = err.Error()
	}
	return status
}
