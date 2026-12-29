package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/e2e/video"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"golang.org/x/image/font/gofont/goregular"
)

func writeCLIFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeWorkflowSampleDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeCLIFile(t, filepath.Join(dir, "go.mod"), "module example.com/wfcli\n\ngo 1.26.12\n")
	writeCLIFile(t, filepath.Join(dir, "apps", "orders", "views.go"), `package orders

import "net/http"

// cicadel:workflow ADMIN-01 role=admin cadence=daily
// As an admin, I want to review orders so that fulfillment stays on track.
func HandleOrderList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
`)
	writeCLIFile(t, filepath.Join(dir, "apps", "orders", "urls.go"), `package orders

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func URLs() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/orders", "orders:list", HandleOrderList),
	}
}
`)
	writeCLIFile(t, filepath.Join(dir, "apps", "orders", "orders_e2e_test.go"), `package orders

import "testing"

// cicadel:e2e ADMIN-01
func TestAdminOrderListE2E(t *testing.T) {}
`)
	return dir
}

func TestWorkflowsCLIGenerateAndCheck(t *testing.T) {
	// Usage errors on missing/unknown subcommands and bad flags.
	for _, args := range [][]string{
		{},
		{"unknown"},
		{"generate", "--unknown"},
		{"generate", "extra"},
		{"check", "--unknown"},
		{"check", "extra"},
		{"backfill", "--unknown"},
		{"backfill", "extra"},
		{"backfill", "--limit", "-1"},
	} {
		var buf bytes.Buffer
		err := runWorkflows(args, &buf)
		if code := management.ExitCode(err); code != 2 {
			t.Fatalf("runWorkflows(%v): exit code = %d (%v), want 2", args, code, err)
		}
	}

	dir := makeWorkflowSampleDir(t)

	// 1. Dry-run generate --json does not write files.
	var dryBuf bytes.Buffer
	if err := runWorkflows([]string{"generate", "--dir", dir, "--dry-run", "--json"}, &dryBuf); err != nil {
		t.Fatalf("workflows generate --dry-run --json: %v", err)
	}
	var dryRes workflows.GenerateResult
	if err := json.Unmarshal(dryBuf.Bytes(), &dryRes); err != nil {
		t.Fatalf("decode dry-run JSON: %v\n%s", err, dryBuf.String())
	}
	if !dryRes.DryRun || len(dryRes.Files) == 0 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(dir, "agentdocs", "workflows", "README.md")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write README.md")
	}

	// 2. Real generate writes README.md and admin.md and prints concise summary.
	var genBuf bytes.Buffer
	if err := runWorkflows([]string{"generate", "--dir", dir}, &genBuf); err != nil {
		t.Fatalf("workflows generate: %v", err)
	}
	if !strings.Contains(genBuf.String(), "README.md") || !strings.Contains(genBuf.String(), "admin.md") {
		t.Fatalf("unexpected generate output:\n%s", genBuf.String())
	}
	for _, rel := range []string{"agentdocs/workflows/README.md", "agentdocs/workflows/admin.md"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing generated file %s: %v", rel, err)
		}
	}

	// 3. Check --json passes after generate.
	var checkJSON bytes.Buffer
	if err := runWorkflows([]string{"check", "--dir", dir, "--json"}, &checkJSON); err != nil {
		t.Fatalf("workflows check --json: %v\n%s", err, checkJSON.String())
	}
	var rep workflows.CheckReport
	if err := json.Unmarshal(checkJSON.Bytes(), &rep); err != nil {
		t.Fatalf("decode check JSON: %v\n%s", err, checkJSON.String())
	}
	if !rep.OK || rep.Summary.Workflows != 1 || rep.Summary.CoverageFull != 1 {
		t.Fatalf("unexpected check report: %+v", rep)
	}

	// 4. Stale doc triggers non-zero error in check (even non-strict).
	writeCLIFile(t, filepath.Join(dir, "agentdocs", "workflows", "admin.md"), "tampered\n")
	var staleBuf bytes.Buffer
	err := runWorkflows([]string{"check", "--dir", dir}, &staleBuf)
	if err == nil {
		t.Fatalf("expected non-nil error for stale docs, output:\n%s", staleBuf.String())
	}
	if code := management.ExitCode(err); code != 1 {
		t.Fatalf("stale docs exit code = %d (%v), want 1", code, err)
	}
	if !strings.Contains(staleBuf.String(), workflows.CodeDocsStale) {
		t.Fatalf("expected %s in check output:\n%s", workflows.CodeDocsStale, staleBuf.String())
	}

	// 5. Regenerate to a custom --out directory and check with --out --strict.
	customOut := filepath.Join(dir, "custom-docs")
	var customGen bytes.Buffer
	if err := runWorkflows([]string{"generate", "--dir", dir, "--out", customOut}, &customGen); err != nil {
		t.Fatalf("generate --out: %v", err)
	}
	var customCheck bytes.Buffer
	if err := runWorkflows([]string{"check", "--dir", dir, "--out", customOut}, &customCheck); err != nil {
		t.Fatalf("check --out: %v\n%s", err, customCheck.String())
	}

	// 6. Backfill CLI: text, --json, --module, and --limit on a repo with unconnected views.
	bfDir := t.TempDir()
	writeCLIFile(t, filepath.Join(bfDir, "go.mod"), "module example.com/wfbf\n\ngo 1.26.12\n")
	writeCLIFile(t, filepath.Join(bfDir, "apps", "orders", "views.go"), `package orders

import "net/http"

func HandleA(w http.ResponseWriter, r *http.Request) { w.Header().Set("Cache-Control", "no-store") }
func HandleB(w http.ResponseWriter, r *http.Request) { w.Header().Set("Cache-Control", "no-store") }
`)
	writeCLIFile(t, filepath.Join(bfDir, "apps", "orders", "urls.go"), `package orders

import "github.com/cicadalabsmv/cicadel/pkg/urls"

func URLs() []urls.Route {
	return []urls.Route{
		urls.Path("GET", "/orders/a", "orders:a", HandleA),
		urls.Path("GET", "/orders/b", "orders:b", HandleB),
	}
}
`)
	writeCLIFile(t, filepath.Join(bfDir, "apps", "billing", "views.go"), `package billing

import (
	"net/http"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func HandleC(w http.ResponseWriter, r *http.Request) { w.Header().Set("Cache-Control", "no-store") }

func URLs() []urls.Route {
	return []urls.Route{urls.Path("GET", "/billing/c", "billing:c", HandleC)}
}
`)

	var bfText bytes.Buffer
	if err := runWorkflows([]string{"backfill", "--dir", bfDir}, &bfText); err != nil {
		t.Fatalf("workflows backfill text: %v", err)
	}
	if !strings.Contains(bfText.String(), "workflows backfill: phase=connect_views") || !strings.Contains(bfText.String(), "HandleA") {
		t.Fatalf("unexpected backfill text output:\n%s", bfText.String())
	}

	var bfJSON bytes.Buffer
	if err := runWorkflows([]string{"backfill", "--dir", bfDir, "--module", "orders", "--limit", "1", "--json"}, &bfJSON); err != nil {
		t.Fatalf("workflows backfill --json: %v", err)
	}
	var bfRep workflows.BackfillReport
	if err := json.Unmarshal(bfJSON.Bytes(), &bfRep); err != nil {
		t.Fatalf("decode backfill JSON: %v\n%s", err, bfJSON.String())
	}
	if bfRep.Progress.UnconnectedViews != 3 || bfRep.ModuleFilter != "orders" || bfRep.Limit != 1 || len(bfRep.Modules) != 1 || len(bfRep.Modules[0].Views) != 1 {
		t.Fatalf("unexpected backfill JSON report: %+v", bfRep)
	}
}

func TestE2ECLIBadUsageAndInstall(t *testing.T) {
	// Usage errors.
	for _, args := range [][]string{
		{},
		{"unknown"},
		{"install", "--unknown"},
		{"install", "extra"},
		{"test", "--unknown"},
		{"test", "positional"},
		{"test", "--timeout", "not-a-dur"},
		{"record", "--unknown"},
		{"record", "positional"},
		{"record", "--viewport", "nonsense"},
		{"record", "--viewport", "iphone,,desktop"},
		{"record", "--viewport", "iphone,nonsense"},
		{"record", "--timeout", "bad"},
		{"record", "--profile", "invalid"},
		{"record", "--overlay", "invalid"},
		{"record", "--slow-mo", "not-a-dur"},
		{"record", "--slow-mo", "9s"},
		{"record", "--intro", "not-a-dur"},
		{"record", "--intro", "-1s"},
		{"record", "--intro", "11s"},
		{"record", "--fps", "0"},
		{"record", "--fps", "61"},
		{"record", "--theme", "invalid"},
		{"record", "--accent", "nothex"},
		{"record", "--bg", "nothex"},
		{"record", "--bg", "#111111,#222222,#333333"},
		{"record", "--frame-style", "invalid"},
		{"record", "--cursor-scale", "0.2"},
		{"record", "--cursor-scale", "2.5"},
		{"record", "--theme-file", filepath.Join(t.TempDir(), "missing-theme.json")},
		{"record", "--font", filepath.Join(t.TempDir(), "missing-font.ttf")},
		{"gallery", "--unknown"},
		{"gallery", "extra"},
		{"gallery", "--serve", "--addr", "0.0.0.0:4173"},
		{"gallery", "--serve", "--addr", "192.168.1.10:4173"},
		{"gallery", "--serve", "--addr", "example.com:4173"},
		{"gallery", "--serve", "--addr", "not-host-port"},
	} {
		var out, errOut bytes.Buffer
		err := runE2E(t.Context(), args, &out, &errOut)
		if code := management.ExitCode(err); code != 2 {
			t.Fatalf("runE2E(%v): exit code = %d (%v), want 2", args, code, err)
		}
	}

	// Mock environment checks and browser install.
	origCheck := e2eCheckEnvironment
	origCheckChrome := e2eCheckEnvironmentWithChrome
	origInstall := e2eInstallBrowser
	t.Cleanup(func() {
		e2eCheckEnvironment = origCheck
		e2eCheckEnvironmentWithChrome = origCheckChrome
		e2eInstallBrowser = origInstall
	})

	// 1. --check when Chrome is missing: emits JSON and returns non-zero error.
	e2eCheckEnvironment = func() e2e.EnvironmentStatus {
		return e2e.EnvironmentStatus{
			ChromeAvailable:   false,
			ChromeError:       "chrome not found",
			ChromeInstallHint: "cicadel e2e install",
			FFmpegAvailable:   false,
			FFmpegError:       "ffmpeg not found",
			FFmpegInstallHint: video.FFmpegInstallHint(),
		}
	}
	var out, errOut bytes.Buffer
	err := runE2E(t.Context(), []string{"install", "--check", "--json"}, &out, &errOut)
	if err == nil {
		t.Fatal("expected error when Chrome is missing")
	}
	var status e2e.EnvironmentStatus
	if decErr := json.Unmarshal(out.Bytes(), &status); decErr != nil {
		t.Fatalf("decode install --check --json: %v\n%s", decErr, out.String())
	}
	if status.ChromeAvailable || status.FFmpegInstallHint == "" {
		t.Fatalf("unexpected status: %+v", status)
	}

	// 2. --check when Chrome is present but ffmpeg is missing: succeeds and prints ffmpeg hint.
	e2eCheckEnvironment = func() e2e.EnvironmentStatus {
		return e2e.EnvironmentStatus{
			ChromeAvailable:   true,
			ChromePath:        "/opt/chrome",
			FFmpegAvailable:   false,
			FFmpegError:       "ffmpeg not found",
			FFmpegInstallHint: "brew install ffmpeg",
		}
	}
	out.Reset()
	if err := runE2E(t.Context(), []string{"install", "--check"}, &out, &errOut); err != nil {
		t.Fatalf("install --check with chrome present: %v", err)
	}
	if !strings.Contains(out.String(), "chrome: ok (/opt/chrome)") || !strings.Contains(out.String(), "brew install ffmpeg") {
		t.Fatalf("unexpected install --check output:\n%s", out.String())
	}

	// 3. install without --check calls e2eInstallBrowser and reports status.
	installed := false
	e2eInstallBrowser = func(_ context.Context) (string, error) {
		installed = true
		return "/cache/chrome-headless-shell", nil
	}
	e2eCheckEnvironmentWithChrome = func(chromePath string) e2e.EnvironmentStatus {
		return e2e.EnvironmentStatus{
			ChromeAvailable: true,
			ChromePath:      chromePath,
			FFmpegAvailable: true,
			FFmpegPath:      "/usr/bin/ffmpeg",
			FFprobePath:     "/usr/bin/ffprobe",
		}
	}
	out.Reset()
	if err := runE2E(t.Context(), []string{"install"}, &out, &errOut); err != nil {
		t.Fatalf("e2e install: %v", err)
	}
	if !installed || !strings.Contains(out.String(), "/cache/chrome-headless-shell") || !strings.Contains(out.String(), "ffmpeg: ok") {
		t.Fatalf("unexpected e2e install output: installed=%v out=\n%s", installed, out.String())
	}
}

func TestE2ECLITestForcesVideoOffAndPassesExtraArgs(t *testing.T) {
	dir := t.TempDir()
	writeCLIFile(t, filepath.Join(dir, "go.mod"), "module example.com/e2etestcli\n\ngo 1.26.12\n")
	writeCLIFile(t, filepath.Join(dir, "env_test.go"), `package e2etestcli

import (
	"os"
	"testing"
)

func TestCheckVideoEnv(t *testing.T) {
	if got := os.Getenv("CICADEL_E2E_VIDEO"); got != "0" {
		t.Fatalf("CICADEL_E2E_VIDEO = %q, want 0", got)
	}
}
`)

	// Even when the caller's environment sets CICADEL_E2E_VIDEO=1, `e2e test` must force 0.
	t.Setenv("CICADEL_E2E_VIDEO", "1")
	var out, errOut bytes.Buffer
	err := runE2E(t.Context(), []string{
		"test",
		"--dir", dir,
		"--pkg", ".",
		"--run", "TestCheckVideoEnv",
		"--timeout", "1m",
		"--", "-v",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e test failed: %v\nstdout=%s\nstderr=%s", err, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "PASS: TestCheckVideoEnv") {
		t.Fatalf("expected verbose test pass in stdout, got:\n%s", out.String())
	}
}

func TestE2ECLIRecordMissingFFmpegAndComposeFlow(t *testing.T) {
	origFindFFmpeg := e2eFindFFmpeg
	origCompose := e2eComposeVideo
	t.Cleanup(func() {
		e2eFindFFmpeg = origFindFFmpeg
		e2eComposeVideo = origCompose
	})

	dir := t.TempDir()
	writeCLIFile(t, filepath.Join(dir, "go.mod"), "module example.com/e2erecordcli\n\ngo 1.26.12\n")
	writeCLIFile(t, filepath.Join(dir, "record_test.go"), `package e2erecordcli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecordEnv(t *testing.T) {
	if got := os.Getenv("CICADEL_E2E_VIDEO"); got != "1" {
		t.Fatalf("CICADEL_E2E_VIDEO = %q, want 1", got)
	}
	if got := os.Getenv("CICADEL_E2E_ROLE"); got != "admin" {
		t.Fatalf("CICADEL_E2E_ROLE = %q, want admin", got)
	}
	if got := os.Getenv("CICADEL_E2E_VIEWPORT"); got != "tablet" {
		t.Fatalf("CICADEL_E2E_VIEWPORT = %q, want tablet", got)
	}
	outDir := os.Getenv("CICADEL_E2E_OUT_DIR")
	if outDir == "" {
		t.Fatal("CICADEL_E2E_OUT_DIR not set")
	}
	if err := os.WriteFile(filepath.Join(outDir, "marker.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
}
`)

	// 1. Missing ffmpeg fails upfront with actionable install hint.
	e2eFindFFmpeg = func() (string, string, error) {
		return "", "", fmt.Errorf("%w: missing", video.ErrNoFFmpeg)
	}
	var out, errOut bytes.Buffer
	err := runE2E(t.Context(), []string{"record", "--dir", dir}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), video.FFmpegInstallHint()) {
		t.Fatalf("expected error containing ffmpeg install hint %q, got: %v", video.FFmpegInstallHint(), err)
	}

	// 2. Full record flow with mocked ffmpeg & compose (--json + --keep-clips).
	e2eFindFFmpeg = func() (string, string, error) {
		return "/fake/ffmpeg", "/fake/ffprobe", nil
	}
	var capturedOpts video.ComposeOptions
	e2eComposeVideo = func(_ context.Context, opts video.ComposeOptions) (video.Manifest, error) {
		capturedOpts = opts
		if _, statErr := os.Stat(filepath.Join(opts.ClipsDir, "marker.txt")); statErr != nil {
			return video.Manifest{}, fmt.Errorf("expected clip marker in %s: %w", opts.ClipsDir, statErr)
		}
		return video.Manifest{
			GeneratedAt: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
			Reels: []video.RoleReel{{
				Role:       "admin",
				Viewport:   "tablet",
				VideoPath:  "admin-tablet.mp4",
				DurationMS: 4500,
				Chapters: []video.Chapter{{
					WorkflowID: "ADMIN-01",
					Title:      "Review Orders",
					Role:       "admin",
					StartMS:    0,
					EndMS:      4500,
					DurationMS: 4500,
				}},
			}},
		}, nil
	}

	videosOut := filepath.Join(dir, "out-videos")
	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--role", "admin",
		"--viewport", "tablet",
		"--out", videosOut,
		"--keep-clips",
		"--pkg", ".",
		"--run", "TestRecordEnv",
		"--json",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record --json failed: %v\nstderr=%s", err, errOut.String())
	}
	var manifest video.Manifest
	if decErr := json.Unmarshal(out.Bytes(), &manifest); decErr != nil {
		t.Fatalf("decode record --json output: %v\nstdout=%s", decErr, out.String())
	}
	if len(manifest.Reels) != 1 || manifest.Reels[0].Role != "admin" || len(manifest.Reels[0].Chapters) != 1 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	if !capturedOpts.KeepClips || capturedOpts.ClipsDir != filepath.Join(videosOut, "clips") || capturedOpts.FFmpegPath != "/fake/ffmpeg" {
		t.Fatalf("unexpected compose opts: %+v", capturedOpts)
	}

	// 3. Text summary output (without --json or --keep-clips).
	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--role", "admin",
		"--viewport", "tablet",
		"--out", videosOut,
		"--pkg", ".",
		"--run", "TestRecordEnv",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record text failed: %v", err)
	}
	if !strings.Contains(out.String(), "e2e record: 1 reel(s), 1 chapter(s)") || !strings.Contains(out.String(), "admin-tablet.mp4") {
		t.Fatalf("unexpected record text output:\n%s", out.String())
	}

	// 4. Verify new presentation/pacing flags propagate to both test env and video.ComposeOptions.
	writeCLIFile(t, filepath.Join(dir, "record_opts_test.go"), `package e2erecordcli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecordPresentationEnv(t *testing.T) {
	checks := map[string]string{
		"CICADEL_E2E_VIDEO":   "1",
		"CICADEL_E2E_PROFILE": "showcase",
		"CICADEL_E2E_OVERLAY": "clean",
		"CICADEL_E2E_CURSOR":  "0",
		"CICADEL_E2E_SLOW_MO": "120ms",
		"CICADEL_E2E_FPS":     "30",
		"CICADEL_E2E_FRAME":   "1",
	}
	for k, want := range checks {
		if got := os.Getenv(k); got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CICADEL_E2E_OUT_DIR"), "marker.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
}
`)
	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--profile", "demo",
		"--overlay", "clean",
		"--cursor=false",
		"--slow-mo", "120ms",
		"--fps", "30",
		"--frame",
		"--no-intro",
		"--out", videosOut,
		"--pkg", ".",
		"--run", "TestRecordPresentationEnv",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record presentation flags failed: %v\nstderr=%s", err, errOut.String())
	}
	if capturedOpts.Profile != "showcase" || capturedOpts.Overlay != "clean" || capturedOpts.FPS != 30 || !capturedOpts.BrowserFrame || !capturedOpts.NoIntro {
		t.Fatalf("unexpected ComposeOptions from presentation flags: %+v", capturedOpts)
	}

	// 5. Verify theme file + CLI branding/theme overrides propagate to test env and ComposeOptions,
	//    and --frame-style implicitly enables BrowserFrame.
	customFont := filepath.Join(dir, "brand.ttf")
	if err := os.WriteFile(customFont, goregular.TTF, 0o644); err != nil {
		t.Fatal(err)
	}
	themeFilePath := filepath.Join(dir, "theme.json")
	writeCLIFile(t, themeFilePath, `{
		"preset": "midnight",
		"accent": "#6366f1",
		"brand_name": "FromFile",
		"hide_footer": true
	}`)
	writeCLIFile(t, filepath.Join(dir, "record_theme_test.go"), `package e2erecordcli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecordThemeEnv(t *testing.T) {
	checks := map[string]string{
		"CICADEL_E2E_VIDEO":        "1",
		"CICADEL_E2E_FRAME":        "1",
		"CICADEL_E2E_FRAME_STYLE":  "minimal",
		"CICADEL_E2E_THEME":        "light",
		"CICADEL_E2E_ACCENT":       "#0ea5e9",
		"CICADEL_E2E_BG":           "#f1f5f9,#e2e8f0",
		"CICADEL_E2E_BRAND":        "Launchpad",
		"CICADEL_E2E_BRAND_URL":    "app.launchpad.dev",
		"CICADEL_E2E_CURSOR_SCALE": "1.25",
	}
	for k, want := range checks {
		if got := os.Getenv(k); got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
	if os.Getenv("CICADEL_E2E_THEME_FILE") == "" || os.Getenv("CICADEL_E2E_FONT") == "" {
		t.Fatalf("expected theme file and font env vars set")
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CICADEL_E2E_OUT_DIR"), "marker.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
}
`)
	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--profile", "showcase",
		"--theme-file", themeFilePath,
		"--theme", "light",
		"--accent", "#0ea5e9",
		"--bg", "#f1f5f9,#e2e8f0",
		"--frame-style", "minimal",
		"--brand", "Launchpad",
		"--brand-url", "app.launchpad.dev",
		"--font", customFont,
		"--cursor-scale", "1.25",
		"--out", videosOut,
		"--pkg", ".",
		"--run", "TestRecordThemeEnv",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record theme flags failed: %v\nstderr=%s", err, errOut.String())
	}
	if !capturedOpts.BrowserFrame {
		t.Fatal("expected --frame-style minimal to implicitly enable BrowserFrame")
	}
	th := capturedOpts.Theme
	if th.Preset != video.ThemePresetLight || th.Accent != "#0ea5e9" || th.BackdropStart != "#f1f5f9" || th.BackdropEnd != "#e2e8f0" || th.FrameStyle != video.FrameStyleMinimal || th.BrandName != "Launchpad" || th.BrandURL != "app.launchpad.dev" || !th.HideFooter || th.FontPath != customFont || th.CursorScale != 1.25 {
		t.Fatalf("unexpected ComposeOptions.Theme: %+v", th)
	}

	// 6. Verify multi-viewport recording runs once per viewport into the shared clipsDir
	//    and invokes e2eComposeVideo once with empty/auto FrameStyle when --frame is set.
	writeCLIFile(t, filepath.Join(dir, "record_multi_vp_test.go"), `package e2erecordcli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecordMultiViewportEnv(t *testing.T) {
	vp := os.Getenv("CICADEL_E2E_VIEWPORT")
	if vp == "" {
		t.Fatal("CICADEL_E2E_VIEWPORT not set")
	}
	if fs := os.Getenv("CICADEL_E2E_FRAME_STYLE"); fs != "" {
		t.Fatalf("expected empty CICADEL_E2E_FRAME_STYLE for auto framing, got %q", fs)
	}
	outDir := os.Getenv("CICADEL_E2E_OUT_DIR")
	if err := os.WriteFile(filepath.Join(outDir, "vp-"+vp+".txt"), []byte(vp), 0o644); err != nil {
		t.Fatal(err)
	}
}
`)
	composeCalls := 0
	var seenVPs []string
	e2eComposeVideo = func(_ context.Context, opts video.ComposeOptions) (video.Manifest, error) {
		composeCalls++
		capturedOpts = opts
		for _, vp := range []string{"iphone", "pixel", "desktop"} {
			if _, statErr := os.Stat(filepath.Join(opts.ClipsDir, "vp-"+vp+".txt")); statErr == nil {
				seenVPs = append(seenVPs, vp)
			}
		}
		return video.Manifest{
			Reels: []video.RoleReel{
				{Role: "public", Viewport: "desktop", VideoPath: "public.mp4", DurationMS: 1000},
				{Role: "public", Viewport: "iphone", VideoPath: "public-iphone.mp4", DurationMS: 1000},
				{Role: "public", Viewport: "pixel", VideoPath: "public-pixel.mp4", DurationMS: 1000},
			},
		}, nil
	}
	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--viewport", "iphone,pixel,desktop,iphone",
		"--profile", "showcase",
		"--frame",
		"--out", videosOut,
		"--pkg", ".",
		"--run", "TestRecordMultiViewportEnv",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record multi-viewport failed: %v\nstderr=%s", err, errOut.String())
	}
	if composeCalls != 1 {
		t.Fatalf("expected e2eComposeVideo to be called once, got %d", composeCalls)
	}
	if !slices.Equal(seenVPs, []string{"iphone", "pixel", "desktop"}) {
		t.Fatalf("expected clips recorded for iphone, pixel, desktop; got %v", seenVPs)
	}
	if !capturedOpts.BrowserFrame || capturedOpts.Theme.FrameStyle != "" {
		t.Fatalf("expected BrowserFrame=true and empty/auto FrameStyle, got frame=%v style=%q", capturedOpts.BrowserFrame, capturedOpts.Theme.FrameStyle)
	}

	// 7. Verify --intro 2s and --intro 0s propagate cleanly to ComposeOptions.
	e2eComposeVideo = func(_ context.Context, opts video.ComposeOptions) (video.Manifest, error) {
		capturedOpts = opts
		return video.Manifest{}, nil
	}
	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--profile", "showcase",
		"--intro", "2s",
		"--out", videosOut,
		"--pkg", ".",
		"--run", "TestRecordEnv",
		"--role", "admin",
		"--viewport", "tablet",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record --intro 2s failed: %v\nstderr=%s", err, errOut.String())
	}
	if capturedOpts.IntroDuration != 2*time.Second || capturedOpts.NoIntro {
		t.Fatalf("expected IntroDuration=2s NoIntro=false, got dur=%v noIntro=%v", capturedOpts.IntroDuration, capturedOpts.NoIntro)
	}

	out.Reset()
	errOut.Reset()
	err = runE2E(t.Context(), []string{
		"record",
		"--dir", dir,
		"--profile", "showcase",
		"--intro", "0s",
		"--out", videosOut,
		"--pkg", ".",
		"--run", "TestRecordEnv",
		"--role", "admin",
		"--viewport", "tablet",
	}, &out, &errOut)
	if err != nil {
		t.Fatalf("e2e record --intro 0s failed: %v\nstderr=%s", err, errOut.String())
	}
	if capturedOpts.IntroDuration != 0 || !capturedOpts.NoIntro {
		t.Fatalf("expected IntroDuration=0 NoIntro=true for --intro 0s, got dur=%v noIntro=%v", capturedOpts.IntroDuration, capturedOpts.NoIntro)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestE2ECLIGalleryGenerateAndServeLoopback(t *testing.T) {
	dir := t.TempDir()
	videosDir := filepath.Join(dir, "videos")
	manifest := video.Manifest{
		GeneratedAt: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
		Reels: []video.RoleReel{{
			Role:       "member",
			Viewport:   "desktop",
			VideoPath:  "member.mp4",
			DurationMS: 3000,
			Chapters: []video.Chapter{{
				WorkflowID: "MEMBER-01",
				Title:      "View Profile",
				Role:       "member",
				StartMS:    0,
				EndMS:      3000,
				DurationMS: 3000,
			}},
		}},
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeCLIFile(t, filepath.Join(videosDir, "manifest.json"), string(manifestBytes))

	// 1. Default --dir resolves <dir>/videos/manifest.json and emits <dir>/videos/index.html.
	var out, errOut bytes.Buffer
	if err := runE2E(t.Context(), []string{"gallery", "--dir", dir}, &out, &errOut); err != nil {
		t.Fatalf("e2e gallery: %v", err)
	}
	indexPath := filepath.Join(videosDir, "index.html")
	htmlBytes, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read generated index.html: %v", err)
	}
	if !strings.Contains(string(htmlBytes), "MEMBER-01") {
		t.Fatalf("generated gallery missing workflow ID")
	}

	// 2. --serve on ephemeral loopback 127.0.0.1:0 serves index.html and stops cleanly on cancel.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var serveOut syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- runE2E(ctx, []string{"gallery", "--dir", dir, "--serve", "--addr", "127.0.0.1:0"}, &serveOut, &errOut)
	}()

	var url string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(serveOut.String(), "\n") {
			if idx := strings.Index(line, "http://127.0.0.1:"); idx >= 0 {
				url = strings.TrimSpace(line[idx:])
				break
			}
		}
		if url != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if url == "" {
		cancel()
		t.Fatalf("gallery server did not report URL in time; output=%q err=%v", serveOut.String(), <-done)
	}

	resp, err := http.Get(url + "/")
	if err != nil {
		cancel()
		t.Fatalf("GET %s: %v", url, err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "MEMBER-01") {
		cancel()
		t.Fatalf("unexpected gallery response: status=%d bodyLen=%d", resp.StatusCode, len(body))
	}

	// Non-GET/HEAD method must be rejected.
	postReq, _ := http.NewRequest(http.MethodPost, url+"/", nil)
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		cancel()
		t.Fatalf("POST %s: %v", url, err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		cancel()
		t.Fatalf("POST status = %d, want 405", postResp.StatusCode)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("gallery --serve shutdown returned error: %v", err)
	}
}

func TestVerifyCLIE2EFlag(t *testing.T) {
	dir := t.TempDir()
	writeCLIFile(t, filepath.Join(dir, "go.mod"), "module example.com/verifye2eflag\n\ngo 1.26.12\n")
	writeCLIFile(t, filepath.Join(dir, "main.go"), "package main\nfunc main() {}\n")
	t.Setenv("GOWORK", "off")
	t.Chdir(dir)

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := run([]string{"verify", "--fast", "--e2e", "--json"})
	_ = w.Close()
	os.Stdout = origStdout
	if runErr != nil {
		t.Fatalf("verify --fast --e2e --json: %v", runErr)
	}
	data, _ := io.ReadAll(r)
	_ = r.Close()
	var payload struct {
		OK     bool `json:"ok"`
		Stages []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"stages"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("decode verify report: %v\n%s", err, data)
	}
	if !payload.OK {
		t.Fatalf("expected OK=true: %+v", payload)
	}
	var hasWorkflowSpecs, hasE2ETests bool
	for _, s := range payload.Stages {
		if s.Name == "workflow_specs" && s.Status == "ok" {
			hasWorkflowSpecs = true
		}
		if s.Name == "e2e_tests" && s.Status == "skipped" {
			hasE2ETests = true
		}
	}
	if !hasWorkflowSpecs || !hasE2ETests {
		t.Fatalf("expected workflow_specs(ok) and e2e_tests(skipped) in stages: %+v", payload.Stages)
	}
}

func TestE2EGoWorkEnvDetection(t *testing.T) {
	baseEnv := []string{"PATH=" + os.Getenv("PATH")}

	t.Run("workspace module subdirectory keeps GOWORK active", func(t *testing.T) {
		articlesDir, err := filepath.Abs(filepath.Join("..", "..", "examples", "articles"))
		if err != nil {
			t.Fatal(err)
		}
		if !coveredByGoWork(articlesDir) {
			t.Fatalf("expected %s to be covered by enclosing go.work", articlesDir)
		}
		env := applyE2EGoWorkEnv(baseEnv, articlesDir)
		if slices.Contains(env, "GOWORK=off") {
			t.Fatalf("expected GOWORK to remain active for %s, got GOWORK=off", articlesDir)
		}
	})

	t.Run("standalone temp project outside workspace sets GOWORK=off", func(t *testing.T) {
		standalone := t.TempDir()
		writeCLIFile(t, filepath.Join(standalone, "go.mod"), "module example.com/standalone\n\ngo 1.26.12\n")
		if coveredByGoWork(standalone) {
			t.Fatalf("expected %s NOT to be covered by go.work", standalone)
		}
		env := applyE2EGoWorkEnv(baseEnv, standalone)
		if !slices.Contains(env, "GOWORK=off") {
			t.Fatalf("expected GOWORK=off for standalone project %s, got %v", standalone, env)
		}
	})

	t.Run("standalone nested module not listed in ancestor go.work sets GOWORK=off", func(t *testing.T) {
		ws := t.TempDir()
		writeCLIFile(t, filepath.Join(ws, "go.work"), "go 1.26.12\n\nuse (\n\t.\n)\n")
		writeCLIFile(t, filepath.Join(ws, "go.mod"), "module example.com/root\n\ngo 1.26.12\n")
		subPkg := filepath.Join(ws, "examples", "inroot")
		if err := os.MkdirAll(subPkg, 0o755); err != nil {
			t.Fatal(err)
		}
		unlistedMod := filepath.Join(ws, "examples", "separate")
		writeCLIFile(t, filepath.Join(unlistedMod, "go.mod"), "module example.com/separate\n\ngo 1.26.12\n")

		if !coveredByGoWork(subPkg) {
			t.Fatalf("expected workspace subdir %s to be covered by go.work", subPkg)
		}
		if slices.Contains(applyE2EGoWorkEnv(baseEnv, subPkg), "GOWORK=off") {
			t.Fatalf("expected workspace subdir %s not to set GOWORK=off", subPkg)
		}

		if coveredByGoWork(unlistedMod) {
			t.Fatalf("expected separate module %s not in go.work use list to be excluded", unlistedMod)
		}
		if !slices.Contains(applyE2EGoWorkEnv(baseEnv, unlistedMod), "GOWORK=off") {
			t.Fatalf("expected separate module %s to set GOWORK=off", unlistedMod)
		}
	})
}
