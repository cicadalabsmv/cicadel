// Package verify runs Cicadel's closed-loop project verification pipeline.
package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/internal/diagnostics"
	"github.com/cicadalabsmv/cicadel/internal/testrunner"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"golang.org/x/mod/modfile"
)

// Options configures a closed-loop verify run.
type Options struct {
	Dir             string
	Fast            bool
	CheckOnly       bool
	Deploy          bool
	SkipDB          bool
	Strict          bool
	StrictWorkflows bool
	E2E             bool
	Tests           []string
}

// Stage reports the outcome and duration of one verification step.
type Stage struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Passed     int    `json:"passed,omitempty"`
	Failed     int    `json:"failed,omitempty"`
	Skipped    int    `json:"skipped,omitempty"`
	Summary    string `json:"summary,omitempty"`
}

// Diagnostic is a structured, secret-redacted finding emitted by a verify stage.
type Diagnostic struct {
	Stage    string `json:"stage"`
	Code     string `json:"code"`
	Severity string `json:"severity"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
	Message  string `json:"message"`
	FixHint  string `json:"fix_hint,omitempty"`
	Command  string `json:"command,omitempty"`
}

// Report is the unified verification result returned by verify --json.
type Report struct {
	OK          bool         `json:"ok"`
	Stages      []Stage      `json:"stages"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// Run executes the verification stages in dependency order under opts.Dir.
func Run(ctx context.Context, opts Options) (Report, error) {
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return Report{}, err
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return Report{}, fmt.Errorf("verify directory %q is unavailable", dir)
	}

	scrubber := NewSecretScrubber(absDir)
	report := Report{
		OK:          true,
		Stages:      []Stage{},
		Diagnostics: []Diagnostic{},
	}

	addDiag := func(d Diagnostic) {
		d.Message = scrubber.Scrub(d.Message)
		d.FixHint = scrubber.Scrub(d.FixHint)
		d.File = relPath(absDir, d.File)
		report.Diagnostics = append(report.Diagnostics, d)
	}

	recordStage := func(name string, status string, start time.Time) {
		report.Stages = append(report.Stages, Stage{
			Name:       name,
			Status:     status,
			DurationMS: time.Since(start).Milliseconds(),
		})
		if status == "failed" {
			report.OK = false
		}
	}

	// Stage 1: ui_build
	start := time.Now()
	_, uiBuildErr := uic.BuildDir(ctx, absDir, opts.CheckOnly)
	if uiBuildErr != nil {
		recordStage("ui_build", "failed", start)
		for _, d := range mapUIDiagnostics("ui_build", nil, uiBuildErr) {
			addDiag(d)
		}
	} else {
		recordStage("ui_build", "ok", start)
	}

	// Stage 2: ui_check
	start = time.Now()
	if uiBuildErr != nil {
		recordStage("ui_check", "skipped", start)
	} else {
		diags, _, uiCheckErr := uic.CheckDir(ctx, absDir)
		if uiCheckErr != nil {
			recordStage("ui_check", "failed", start)
			for _, d := range mapUIDiagnostics("ui_check", diags, uiCheckErr) {
				addDiag(d)
			}
		} else {
			recordStage("ui_check", "ok", start)
		}
	}

	// Stage 3: workflow_specs (static check, runs in --fast and --check-only too)
	start = time.Now()
	wfRep, wfErr := workflows.Check(workflows.CheckOptions{
		Dir:       absDir,
		Strict:    opts.Strict || opts.StrictWorkflows || envBool("CICADEL_WORKFLOW_STRICT"),
		CheckDocs: true,
	})
	if wfErr != nil {
		recordStage("workflow_specs", "failed", start)
		addDiag(Diagnostic{
			Stage:    "workflow_specs",
			Code:     "workflow:check_failed",
			Severity: "error",
			Message:  wfErr.Error(),
			Command:  "cicadel workflows check",
		})
	} else {
		for _, f := range wfRep.Findings {
			addDiag(Diagnostic{
				Stage:    "workflow_specs",
				Code:     f.Code,
				Severity: f.Severity,
				File:     f.File,
				Line:     f.Line,
				Message:  f.Message,
				FixHint:  f.FixHint,
				Command:  f.Command,
			})
		}
		status := "ok"
		if !wfRep.OK {
			status = "failed"
			report.OK = false
		}
		report.Stages = append(report.Stages, Stage{
			Name:       "workflow_specs",
			Status:     status,
			DurationMS: time.Since(start).Milliseconds(),
			Summary:    fmt.Sprintf("workflows=%d covered=%d", wfRep.Summary.Workflows, wfRep.Summary.CoverageFull),
		})
	}

	// Stage 4: compile_vet
	start = time.Now()
	vetDiags, vetErr := runVet(ctx, absDir)
	if vetErr != nil {
		recordStage("compile_vet", "failed", start)
		for _, d := range vetDiags {
			addDiag(d)
		}
		recordStage("migrations_check", "skipped", time.Now())
		recordStage("system_checks", "skipped", time.Now())
		recordStage("tests", "skipped", time.Now())
		if opts.E2E {
			recordStage("e2e_tests", "skipped", time.Now())
		}
		return report, nil
	}
	recordStage("compile_vet", "ok", start)

	hasManage := fileExists(filepath.Join(absDir, "manage.go"))
	var manageBin string
	if hasManage {
		tmpDir, tmpErr := os.MkdirTemp("", "cicadel-verify-*")
		if tmpErr != nil {
			return Report{}, tmpErr
		}
		defer os.RemoveAll(tmpDir)
		manageBin = filepath.Join(tmpDir, "manage")
		buildCmd := goCommand(ctx, absDir, "build", "-o", manageBin, ".")
		if out, bErr := buildCmd.CombinedOutput(); bErr != nil {
			start = time.Now()
			recordStage("migrations_check", "failed", start)
			diags := parseGoLines("migrations_check", "migrations:build_failed", string(out))
			if len(diags) == 0 {
				diags = []Diagnostic{{
					Stage:    "migrations_check",
					Code:     "migrations:build_failed",
					Severity: "error",
					File:     "manage.go",
					Message:  strings.TrimSpace(string(out)),
				}}
			}
			for _, d := range diags {
				addDiag(d)
			}
			recordStage("system_checks", "skipped", time.Now())
			manageBin = ""
		}
	}

	// Stage 4: migrations_check
	if !hasManage {
		recordStage("migrations_check", "skipped", time.Now())
	} else if manageBin != "" {
		start = time.Now()
		migDiags, migFailed := runMigrationsCheck(ctx, absDir, manageBin)
		for _, d := range migDiags {
			addDiag(d)
		}
		if migFailed {
			recordStage("migrations_check", "failed", start)
		} else {
			recordStage("migrations_check", "ok", start)
		}
	}

	// Stage 5: system_checks
	if !hasManage {
		recordStage("system_checks", "skipped", time.Now())
	} else if manageBin != "" {
		start = time.Now()
		sysDiags, sysFailed := runSystemChecks(ctx, absDir, manageBin, opts)
		for _, d := range sysDiags {
			addDiag(d)
		}
		if sysFailed {
			recordStage("system_checks", "failed", start)
		} else {
			recordStage("system_checks", "ok", start)
		}
	}

	// Stage 7: tests
	start = time.Now()
	if opts.Fast {
		recordStage("tests", "skipped", start)
	} else {
		testDiags, stats, testFailed := runTests(ctx, absDir, opts.Tests, opts.Strict)
		for _, d := range testDiags {
			addDiag(d)
		}
		status := "ok"
		if testFailed {
			status = "failed"
		}
		report.Stages = append(report.Stages, Stage{
			Name:       "tests",
			Status:     status,
			DurationMS: time.Since(start).Milliseconds(),
			Passed:     stats.Passed,
			Failed:     stats.Failed,
			Skipped:    stats.Skipped,
			Summary:    stats.format(),
		})
		if status == "failed" {
			report.OK = false
		}
	}

	// Stage 8 (optional): e2e_tests
	if opts.E2E {
		start = time.Now()
		if opts.Fast {
			recordStage("e2e_tests", "skipped", start)
		} else {
			e2eDiags, stats, e2eFailed := runE2ETests(ctx, absDir, opts.Tests, opts.Strict)
			for _, d := range e2eDiags {
				addDiag(d)
			}
			status := "ok"
			if e2eFailed {
				status = "failed"
			}
			report.Stages = append(report.Stages, Stage{
				Name:       "e2e_tests",
				Status:     status,
				DurationMS: time.Since(start).Milliseconds(),
				Passed:     stats.Passed,
				Failed:     stats.Failed,
				Skipped:    stats.Skipped,
				Summary:    stats.format(),
			})
			if status == "failed" {
				report.OK = false
			}
		}
	}

	return report, nil
}

// FormatText writes a concise human-readable summary of r to w.
func FormatText(w io.Writer, r Report) error {
	for _, s := range r.Stages {
		if s.Summary != "" {
			if _, err := fmt.Fprintf(w, "%-18s %-7s (%dms) %s\n", s.Name, s.Status, s.DurationMS, s.Summary); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(w, "%-18s %-7s (%dms)\n", s.Name, s.Status, s.DurationMS); err != nil {
				return err
			}
		}
	}
	for _, d := range r.Diagnostics {
		loc := d.File
		if loc != "" && d.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, d.Line)
		}
		if loc != "" {
			if _, err := fmt.Fprintf(w, "%s [%s] %s (%s): %s\n", d.Severity, d.Stage, d.Code, loc, d.Message); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(w, "%s [%s] %s: %s\n", d.Severity, d.Stage, d.Code, d.Message); err != nil {
				return err
			}
		}
		if d.FixHint != "" {
			if _, err := fmt.Fprintf(w, "  hint: %s\n", d.FixHint); err != nil {
				return err
			}
		}
		if d.Command != "" {
			if _, err := fmt.Fprintf(w, "  run:  %s\n", d.Command); err != nil {
				return err
			}
		}
	}
	if r.OK {
		_, err := fmt.Fprintln(w, "verify: ok")
		return err
	}
	_, err := fmt.Fprintln(w, "verify: failed")
	return err
}

func mapUIDiagnostics(stage string, list []*ui.Diagnostic, err error) []Diagnostic {
	if len(list) == 0 && err != nil {
		var d *ui.Diagnostic
		if errors.As(err, &d) {
			list = []*ui.Diagnostic{d}
		}
	}
	if len(list) == 0 && err != nil {
		return []Diagnostic{{
			Stage:    stage,
			Code:     "UI_ERROR",
			Severity: "error",
			Message:  err.Error(),
		}}
	}
	out := make([]Diagnostic, 0, len(list))
	for _, d := range list {
		diag := Diagnostic{
			Stage:    stage,
			Code:     d.Code,
			Severity: "error",
			File:     d.File,
			Line:     d.Line,
			Column:   d.Column,
			FixHint:  d.FixHint,
			Message:  d.Message,
		}
		if d.FixHint != "" {
			diag.Command = "go tool cicadel ui build"
		}
		switch d.Code {
		case "UI_CSS_TOOL":
			diag.FixHint = "Install the pinned standalone Tailwind CSS binary."
			diag.Command = "go tool cicadel ui css install"
		case "UI_STALE", "UI_CSS_STALE":
			diag.FixHint = "Regenerate UI templates and Tailwind CSS."
			diag.Command = "go tool cicadel ui build"
		case "UI_ORPHAN":
			diag.FixHint = "Remove the orphaned generated file or restore its .templ or .tsx source."
		}
		out = append(out, diag)
	}
	return out
}

func runVet(ctx context.Context, dir string) ([]Diagnostic, error) {
	cmd := goCommand(ctx, dir, "vet", "./...")
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil, nil
	}
	diags := parseGoLines("compile_vet", "vet:diagnostic", string(out))
	if len(diags) == 0 {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		diags = []Diagnostic{{
			Stage:    "compile_vet",
			Code:     "vet:failed",
			Severity: "error",
			Message:  msg,
			Command:  "go vet ./...",
		}}
	}
	return diags, err
}

func runMigrationsCheck(ctx context.Context, dir, manageBin string) ([]Diagnostic, bool) {
	cmd := exec.CommandContext(ctx, manageBin, "apps", "--json")
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
		if msg == "" {
			msg = err.Error()
		}
		return []Diagnostic{{
			Stage:    "migrations_check",
			Code:     "migrations:apps_failed",
			Severity: "error",
			Message:  msg,
			Command:  "go run manage.go apps --json",
		}}, true
	}

	var apps []management.AppReport
	if err := json.Unmarshal(stdout.Bytes(), &apps); err != nil {
		return []Diagnostic{{
			Stage:    "migrations_check",
			Code:     "migrations:apps_parse_failed",
			Severity: "error",
			Message:  err.Error(),
		}}, true
	}

	var diags []Diagnostic
	failed := false
	for _, app := range apps {
		if !app.Local || len(app.Models) == 0 {
			continue
		}
		chk := exec.CommandContext(ctx, manageBin, "makemigrations", app.Name, "--check")
		chk.Dir = dir
		out, err := chk.CombinedOutput()
		if err == nil {
			continue
		}
		failed = true
		text := strings.TrimSpace(string(out))
		modelFile := ""
		if candidate := filepath.Join("apps", app.Name, "models.go"); fileExists(filepath.Join(dir, candidate)) {
			modelFile = candidate
		}
		if strings.Contains(text, "model changes require a migration") {
			migName := suggestedMigrationName(dir, app.Name)
			diags = append(diags, Diagnostic{
				Stage:    "migrations_check",
				Code:     "migrations:unmigrated_changes",
				Severity: "error",
				File:     modelFile,
				Message:  fmt.Sprintf("App %q has model changes not recorded in migrations.", app.Name),
				FixHint:  fmt.Sprintf("Generate and review a PostgreSQL migration for app %q, then apply it.", app.Name),
				Command:  fmt.Sprintf("go run manage.go makemigrations %s --name %s && go run manage.go migrate", app.Name, migName),
			})
		} else {
			if text == "" {
				text = err.Error()
			}
			diags = append(diags, Diagnostic{
				Stage:    "migrations_check",
				Code:     "migrations:check_failed",
				Severity: "error",
				File:     modelFile,
				Message:  text,
				Command:  fmt.Sprintf("go run manage.go makemigrations %s --check", app.Name),
			})
		}
	}
	return diags, failed
}

func suggestedMigrationName(dir, appName string) string {
	migDir := filepath.Join(dir, "apps", appName, "migrations")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		return "initial"
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			return "models"
		}
	}
	return "initial"
}

func runSystemChecks(ctx context.Context, dir, manageBin string, opts Options) ([]Diagnostic, bool) {
	args := []string{"check", "--json"}
	if opts.Deploy {
		args = append(args, "--deploy")
	}
	// Only supply local defaults to an unconfigured development check.
	// Never mask deployment configuration or override explicit settings.
	syntheticMemoryDB := !opts.Deploy && !opts.SkipDB && !fileExists(filepath.Join(dir, ".env")) && os.Getenv("DATABASE_URL") == "" && os.Getenv("CICADEL_DEBUG") == "" && os.Getenv("CICADEL_ALLOWED_HOSTS") == ""
	if opts.SkipDB {
		args = append(args, "--skip-db")
	} else if !syntheticMemoryDB {
		args = append(args, "--schema")
	}
	cmd := exec.CommandContext(ctx, manageBin, args...)
	cmd.Dir = dir
	if syntheticMemoryDB {
		cmd.Env = append(os.Environ(), "DATABASE_URL=:memory:", "CICADEL_DEBUG=true", "CICADEL_SECURE_COOKIES=false", "CICADEL_ALLOWED_HOSTS=localhost,testserver")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	var messages []cicadel.CheckMessage
	if jsonErr := json.Unmarshal(stdout.Bytes(), &messages); jsonErr != nil {
		if err != nil {
			msg := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
			if msg == "" {
				msg = err.Error()
			}
			return []Diagnostic{systemChecksFailureDiagnostic(dir, args, msg)}, true
		}
		return []Diagnostic{{
			Stage:    "system_checks",
			Code:     "system_checks:invalid_json",
			Severity: "error",
			Message:  jsonErr.Error(),
		}}, true
	}

	diags := make([]Diagnostic, 0, len(messages))
	for _, m := range messages {
		d := Diagnostic{
			Stage:    "system_checks",
			Code:     m.ID,
			Severity: string(m.Severity),
			Message:  m.Message,
			FixHint:  m.Hint,
		}
		switch {
		case m.ID == "settings:secret_key":
			d.Command = "go tool cicadel secretkey"
		case m.ID == "database:connection":
			d.Command = "go run manage.go check --skip-db"
		case m.ID == "database:schema:missing_table" || m.ID == "database:schema:missing_column":
			d.Command = "go run manage.go migrate && go run manage.go check --schema"
		case strings.HasPrefix(m.ID, "database:schema:"):
			d.Command = "go run manage.go check --schema"
		}
		diags = append(diags, d)
	}
	return diags, err != nil
}

func systemChecksFailureDiagnostic(dir string, args []string, msg string) Diagnostic {
	d := Diagnostic{
		Stage:    "system_checks",
		Code:     "system_checks:failed",
		Severity: "error",
		Message:  msg,
		Command:  "go run manage.go " + strings.Join(args, " "),
	}
	if strings.Contains(msg, "production requires secure cookies and explicit allowed hosts") && !fileExists(filepath.Join(dir, ".env")) {
		if fileExists(filepath.Join(dir, ".env.example")) {
			d.FixHint = "No .env file found. Copy .env.example to .env and configure local development settings (DATABASE_URL, CICADEL_DEBUG=true, CICADEL_SECURE_COOKIES=false), or pass --skip-db for offline verification."
			d.Command = "cp .env.example .env && go tool cicadel verify --json"
		} else {
			d.FixHint = "No .env file found. Create .env with local development settings (DATABASE_URL, CICADEL_DEBUG=true, CICADEL_SECURE_COOKIES=false), or pass --skip-db for offline verification."
			d.Command = "go tool cicadel verify --skip-db --json"
		}
	}
	return d
}

type testSummary struct {
	Passed  int
	Failed  int
	Skipped int
}

func (s testSummary) format() string {
	if s.Passed == 0 && s.Failed == 0 && s.Skipped == 0 {
		return ""
	}
	return fmt.Sprintf("passed=%d failed=%d skipped=%d", s.Passed, s.Failed, s.Skipped)
}

func testDatabaseURLEnv(dir string) (string, bool) {
	if val, ok := os.LookupEnv("CICADEL_TEST_DATABASE_URL"); ok && strings.TrimSpace(val) != "" {
		return "", false
	}
	if dir == "" {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		return "", false
	}
	parsed, err := settings.ParseDotenv(data)
	if err != nil {
		return "", false
	}
	val := strings.TrimSpace(parsed["CICADEL_TEST_DATABASE_URL"])
	if val == "" {
		return "", false
	}
	return "CICADEL_TEST_DATABASE_URL=" + val, true
}

func runTests(ctx context.Context, dir string, targets []string, strict bool) ([]Diagnostic, testSummary, bool) {
	if len(targets) == 0 {
		targets = []string{"./..."}
	}
	args := append([]string{"test", "-race", "-json"}, targets...)
	cmd := goCommand(ctx, dir, args...)
	if envEntry, ok := testDatabaseURLEnv(dir); ok {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, envEntry)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	return analyzeTestOutputForStage("tests", stdout.Bytes(), stderr.Bytes(), targets, runErr, strict)
}

func runE2ETests(ctx context.Context, dir string, targets []string, strict bool) ([]Diagnostic, testSummary, bool) {
	args := []string{"test", "-race", "-json"}
	effectiveTargets := targets
	if len(effectiveTargets) == 0 {
		if dirExists(filepath.Join(dir, "e2e")) {
			effectiveTargets = []string{"./e2e/..."}
		} else {
			args = append(args, "-run", "E2E|Workflow")
			effectiveTargets = []string{"./..."}
		}
	}
	args = append(args, effectiveTargets...)
	cmd := goCommand(ctx, dir, args...)
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = setEnvVar(cmd.Env, "CICADEL_E2E_VIDEO", "0")
	if envEntry, ok := testDatabaseURLEnv(dir); ok {
		cmd.Env = append(cmd.Env, envEntry)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	return analyzeTestOutputForStage("e2e_tests", stdout.Bytes(), stderr.Bytes(), effectiveTargets, runErr, strict)
}

func analyzeTestOutput(stdout, stderr []byte, targets []string, runErr error, strict bool) ([]Diagnostic, testSummary, bool) {
	return analyzeTestOutputForStage("tests", stdout, stderr, targets, runErr, strict)
}

func analyzeTestOutputForStage(stage string, stdout, stderr []byte, targets []string, runErr error, strict bool) ([]Diagnostic, testSummary, bool) {
	type testKey struct{ pkg, test string }
	outputs := map[testKey][]string{}
	buildOutput := map[string][]string{}
	var failedTests []testKey
	var skippedTests []testKey
	var failedPkgs []string
	var stats testSummary

	dec := json.NewDecoder(bytes.NewReader(stdout))
	for {
		var ev testrunner.Event
		if err := dec.Decode(&ev); err != nil {
			break
		}
		switch ev.Action {
		case "output":
			if ev.Test != "" {
				k := testKey{ev.Package, ev.Test}
				outputs[k] = append(outputs[k], ev.Output)
			} else if ev.Package != "" {
				buildOutput[ev.Package] = append(buildOutput[ev.Package], ev.Output)
			}
		case "build-output":
			buildOutput[ev.Package] = append(buildOutput[ev.Package], ev.Output)
		case "pass":
			if ev.Test != "" {
				stats.Passed++
			}
		case "skip":
			if ev.Test != "" {
				stats.Skipped++
				skippedTests = append(skippedTests, testKey{ev.Package, ev.Test})
			}
		case "fail":
			if ev.Test != "" {
				stats.Failed++
				failedTests = append(failedTests, testKey{ev.Package, ev.Test})
			} else if ev.Package != "" {
				failedPkgs = append(failedPkgs, ev.Package)
			}
		}
	}

	var diags []Diagnostic
	for _, k := range failedTests {
		lines := outputs[k]
		file, line, summary := summarizeTestFailure(lines)
		diags = append(diags, Diagnostic{
			Stage:    stage,
			Code:     stage + ":failed",
			Severity: "error",
			File:     file,
			Line:     line,
			Message:  fmt.Sprintf("%s %s: %s", k.pkg, k.test, summary),
			Command:  fmt.Sprintf("go test -race -run '^%s$' %s", regexp.QuoteMeta(k.test), k.pkg),
		})
	}

	failed := runErr != nil
	if len(skippedTests) > 0 {
		const maxShown = 5
		names := make([]string, 0, min(len(skippedTests), maxShown))
		mentionsTestDB := false
		for i, k := range skippedTests {
			if i < maxShown {
				names = append(names, k.test)
			}
			for _, line := range outputs[k] {
				if strings.Contains(line, "CICADEL_TEST_DATABASE_URL") {
					mentionsTestDB = true
				}
			}
		}
		msg := fmt.Sprintf("%d test(s) skipped: %s", len(skippedTests), strings.Join(names, ", "))
		if len(skippedTests) > maxShown {
			msg = fmt.Sprintf("%d test(s) skipped: %s, ... (+%d more)", len(skippedTests), strings.Join(names, ", "), len(skippedTests)-maxShown)
		}
		severity := "warning"
		if strict {
			severity = "error"
			failed = true
		}
		diag := Diagnostic{
			Stage:    stage,
			Code:     stage + ":skipped",
			Severity: severity,
			Message:  msg,
		}
		if mentionsTestDB {
			diag.FixHint = "Set CICADEL_TEST_DATABASE_URL to a PostgreSQL test database URL (or add it to .env) and re-run verify."
			diag.Command = "CICADEL_TEST_DATABASE_URL=postgres://... go tool cicadel verify"
		}
		diags = append(diags, diag)
	}

	if runErr != nil && len(failedTests) == 0 {
		combined := strings.TrimSpace(string(stderr))
		if combined == "" {
			var parts []string
			for _, pkg := range failedPkgs {
				parts = append(parts, strings.Join(buildOutput[pkg], ""))
			}
			for pkg, lines := range buildOutput {
				if !slices.Contains(failedPkgs, pkg) {
					parts = append(parts, strings.Join(lines, ""))
				}
			}
			combined = strings.TrimSpace(strings.Join(parts, "\n"))
		}
		parsed := parseGoLines(stage, stage+":build_failed", combined)
		if len(parsed) > 0 {
			diags = append(diags, parsed...)
		} else {
			if combined == "" {
				combined = runErr.Error()
			}
			diags = append(diags, Diagnostic{
				Stage:    stage,
				Code:     stage + ":failed",
				Severity: "error",
				Message:  compactMessage(combined, 600),
				Command:  "go test -race " + strings.Join(targets, " "),
			})
		}
	}
	return diags, stats, failed
}

var (
	goDiagLine   = regexp.MustCompile(`^(.+?\.go):([0-9]+):(?:([0-9]+):)? (.+)$`)
	testFileLine = regexp.MustCompile(`^\s*([^\s:]+\.go):([0-9]+):\s*(.*)$`)
)

func parseGoLines(stage, code, output string) []Diagnostic {
	var diags []Diagnostic
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		m := goDiagLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ln, _ := strconv.Atoi(m[2])
		diags = append(diags, Diagnostic{
			Stage:    stage,
			Code:     code,
			Severity: "error",
			File:     m[1],
			Line:     ln,
			Message:  m[4],
		})
	}
	return diags
}

func summarizeTestFailure(lines []string) (file string, line int, summary string) {
	var kept []string
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "=== RUN") || strings.HasPrefix(trimmed, "=== PAUSE") || strings.HasPrefix(trimmed, "=== CONT") || strings.HasPrefix(trimmed, "--- FAIL:") {
			continue
		}
		if file == "" {
			if m := testFileLine.FindStringSubmatch(trimmed); m != nil {
				file = m[1]
				line, _ = strconv.Atoi(m[2])
			}
		}
		kept = append(kept, trimmed)
	}
	if len(kept) == 0 {
		return file, line, "test failed"
	}
	return file, line, compactMessage(strings.Join(kept, " | "), 400)
}

func compactMessage(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func goCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = applyGoWorkEnv(os.Environ(), dir)
	return cmd
}

func applyGoWorkEnv(env []string, dir string) []string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "GOWORK" && strings.TrimSpace(v) != "" {
			return env
		}
	}
	if coveredByGoWork(dir) {
		return env
	}
	return setEnvVar(env, "GOWORK", "off")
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
		if fileExists(filepath.Join(cur, "go.mod")) {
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

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func envBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes"
}

func setEnvVar(env []string, key, value string) []string {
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

func relPath(absDir, path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		if rel, err := filepath.Rel(absDir, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(clean)
}

// SecretScrubber is shared with runtime diagnostics without pulling CLI dependencies into middleware.
type SecretScrubber = diagnostics.SecretScrubber

func NewSecretScrubber(dir string) SecretScrubber { return diagnostics.NewSecretScrubber(dir) }
