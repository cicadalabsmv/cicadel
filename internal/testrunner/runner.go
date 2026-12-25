// Package testrunner adds durable machine-readable summaries to go test without
// replacing its discovery, assertions, selection, fuzzing, or coverage tooling.
package testrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Event is the public go test -json event subset used by the report.
type Event struct {
	Action  string
	Package string
	Test    string
	Elapsed float64
	Output  string
}
type Result struct {
	Package string  `json:"package"`
	Test    string  `json:"test,omitempty"`
	Outcome string  `json:"outcome"`
	Seconds float64 `json:"seconds"`
}
type Report struct {
	Version  int      `json:"version"`
	Command  []string `json:"command"`
	Passed   bool     `json:"passed"`
	Tests    []Result `json:"tests"`
	Packages []Result `json:"packages"`
	Skipped  int      `json:"skipped"`
	Error    string   `json:"error,omitempty"`
}

// Run accepts go test arguments after framework flags. --report PATH writes an
// atomic JSON summary; --strict fails on skipped tests or no executed tests;
// --require-integration makes apptest prerequisites mandatory. -json preserves
// the original event stream. Go flags follow -- (or the framework flags).
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	reportPath, strict, integration, goArgs, err := options(args)
	if err != nil {
		return err
	}
	if len(goArgs) == 0 {
		goArgs = []string{"./..."}
	}
	jsonOutput := false
	for _, arg := range goArgs {
		if arg == "-json" || arg == "-json=true" {
			jsonOutput = true
		}
		if arg == "-json=false" {
			return fmt.Errorf("-json=false is unsupported; omit -json for text output")
		}
	}
	command := append([]string{"test", "-count=1", "-timeout=2m", "-json"}, goArgs...)
	cmd := exec.CommandContext(ctx, "go", command...)
	if integration {
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "CICADEL_TEST_REQUIRE_INTEGRATION=") {
				cmd.Env = append(cmd.Env, v)
			}
		}
		cmd.Env = append(cmd.Env, "CICADEL_TEST_REQUIRE_INTEGRATION=1")
	}
	cmd.Stderr = stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	report := Report{Version: 1, Command: append([]string{"go"}, command...), Tests: []Result{}, Packages: []Result{}}
	if err = cmd.Start(); err != nil {
		report.Error = err.Error()
		return finish(report, reportPath, err)
	}
	var source io.Reader = pipe
	if jsonOutput {
		source = io.TeeReader(pipe, stdout)
	}
	decoder := json.NewDecoder(source)
	var readErr error
	for {
		var event Event
		if err := decoder.Decode(&event); err != nil {
			if err != io.EOF {
				readErr = fmt.Errorf("read go test events: %w", err)
				_, _ = io.Copy(io.Discard, pipe)
			}
			break
		}
		if !jsonOutput && event.Output != "" {
			if _, err := io.WriteString(stdout, event.Output); err != nil {
				readErr = err
			}
		}
		switch event.Action {
		case "pass", "fail", "skip":
			result := Result{Package: event.Package, Test: event.Test, Outcome: event.Action, Seconds: event.Elapsed}
			if event.Test == "" {
				report.Packages = append(report.Packages, result)
			} else {
				report.Tests = append(report.Tests, result)
				if event.Action == "skip" {
					report.Skipped++
				}
			}
		}
	}
	runErr := errors.Join(cmd.Wait(), readErr)
	if strict {
		executed := 0
		for _, r := range report.Tests {
			if r.Outcome != "skip" {
				executed++
			}
		}
		if report.Skipped > 0 {
			runErr = errors.Join(runErr, fmt.Errorf("strict testing: %d skipped tests", report.Skipped))
		}
		if executed == 0 {
			runErr = errors.Join(runErr, fmt.Errorf("strict testing: no tests executed"))
		}
	}
	report.Passed = runErr == nil
	if runErr != nil {
		report.Error = runErr.Error()
	}
	sortResults(report.Tests)
	sortResults(report.Packages)
	return finish(report, reportPath, runErr)
}
func sortResults(items []Result) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Package == items[j].Package {
			return items[i].Test < items[j].Test
		}
		return items[i].Package < items[j].Package
	})
}
func finish(report Report, path string, runErr error) error {
	if path == "" {
		return runErr
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return errors.Join(runErr, err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".cicadel-test-*.json")
	if err != nil {
		return errors.Join(runErr, err)
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(append(data, '\n'))
	closeErr := f.Close()
	if err = errors.Join(writeErr, closeErr); err == nil {
		err = os.Rename(f.Name(), path)
	}
	return errors.Join(runErr, err)
}
func options(args []string) (path string, strict, integration bool, rest []string, err error) {
	for len(args) > 0 {
		switch args[0] {
		case "--report":
			if len(args) < 2 || args[1] == "" {
				err = fmt.Errorf("--report requires a file path")
				return
			}
			path = args[1]
			args = args[2:]
		case "--strict":
			strict = true
			args = args[1:]
		case "--require-integration":
			integration = true
			args = args[1:]
		case "--":
			rest = args[1:]
			return
		default:
			rest = args
			return
		}
	}
	return
}
