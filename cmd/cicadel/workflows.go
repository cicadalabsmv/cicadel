package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

const workflowsUsage = "usage: cicadel workflows <generate|check|backfill> [flags]"

func runWorkflows(args []string, out io.Writer) error {
	if len(args) == 0 {
		return usage(workflowsUsage)
	}
	switch args[0] {
	case "help", "--help", "-h":
		printWorkflowsHelp(out)
		return nil
	case "generate":
		return runWorkflowsGenerate(args[1:], out)
	case "check":
		return runWorkflowsCheck(args[1:], out)
	case "backfill":
		return runWorkflowsBackfill(args[1:], out)
	default:
		return usage("unknown workflows subcommand %q\n%s", args[0], workflowsUsage)
	}
}

func printWorkflowsHelp(out io.Writer) {
	fmt.Fprintln(out, "cicadel workflows — deterministic workflow catalog generator and quality gate")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Subcommands:")
	fmt.Fprintln(out, "  generate [flags]   Scan workflow specs and generate strict YAML+EARS agentdocs/workflows/{role}.md and README.md")
	fmt.Fprintln(out, "    --dir DIR          Project root directory (default .)")
	fmt.Fprintln(out, "    --out DIR          Output directory (default <dir>/agentdocs/workflows)")
	fmt.Fprintln(out, "    --dry-run          Preview changes without writing files")
	fmt.Fprintln(out, "    --json             Emit JSON generation report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  check [flags]      Validate workflow specs, EARS criteria, doc schema/freshness, coverage, and RBAC/parity anomalies")
	fmt.Fprintln(out, "    --dir DIR          Project root directory (default .)")
	fmt.Fprintln(out, "    --out DIR          Generated docs directory to check (default <dir>/agentdocs/workflows)")
	fmt.Fprintln(out, "    --strict           Fail on warnings (unannotated routes, missing E2E coverage, missing docs, anomalies)")
	fmt.Fprintln(out, "    --json             Emit JSON check report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  backfill [flags]   Inspect unconnected views, uncovered workflows, and deterministic next steps (read-only)")
	fmt.Fprintln(out, "    --dir DIR          Project root directory (default .)")
	fmt.Fprintln(out, "    --out DIR          Generated docs directory to check (default <dir>/agentdocs/workflows)")
	fmt.Fprintln(out, "    --module MOD       Focus on a single module")
	fmt.Fprintln(out, "    --limit N          Maximum unconnected views / uncovered workflows to display (0 = all)")
	fmt.Fprintln(out, "    --json             Emit JSON backfill report")
}

func runWorkflowsGenerate(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("workflows generate", flag.ContinueOnError)
	fs.SetOutput(out)
	var opts workflows.GenerateOptions
	var jsonOut bool
	fs.StringVar(&opts.Dir, "dir", ".", "project root directory")
	fs.StringVar(&opts.OutDir, "out", "", "output directory (default <dir>/agentdocs/workflows)")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "preview changes without writing files")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON report")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel workflows generate [--dir DIR] [--out DIR] [--dry-run] [--json]")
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
		return usage("workflows generate takes no positional arguments\nusage: cicadel workflows generate [--dir DIR] [--out DIR] [--dry-run] [--json]")
	}

	res, err := workflows.Generate(opts)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	mode := ""
	if res.DryRun {
		mode = " (dry-run)"
	}
	if _, err := fmt.Fprintf(out, "workflows generate%s: %s\n", mode, res.OutDir); err != nil {
		return err
	}
	for _, f := range res.Files {
		if f.Bytes > 0 {
			if _, err := fmt.Fprintf(out, "  %-12s %s (%d bytes)\n", f.Action, f.Path, f.Bytes); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(out, "  %-12s %s\n", f.Action, f.Path); err != nil {
				return err
			}
		}
	}
	wfCount, roleCount := 0, 0
	if res.Catalog != nil {
		wfCount = len(res.Catalog.Workflows)
		roleCount = len(res.Catalog.Roles)
	}
	_, err = fmt.Fprintf(out, "workflows=%d roles=%d files=%d\n", wfCount, roleCount, len(res.Files))
	return err
}

func runWorkflowsCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("workflows check", flag.ContinueOnError)
	fs.SetOutput(out)
	var opts workflows.CheckOptions
	var jsonOut bool
	fs.StringVar(&opts.Dir, "dir", ".", "project root directory")
	fs.StringVar(&opts.OutDir, "out", "", "generated docs directory to check (default <dir>/agentdocs/workflows)")
	fs.BoolVar(&opts.Strict, "strict", false, "treat warnings as errors")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON check report")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel workflows check [--dir DIR] [--out DIR] [--strict] [--json]")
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
		return usage("workflows check takes no positional arguments\nusage: cicadel workflows check [--dir DIR] [--out DIR] [--strict] [--json]")
	}

	opts.CheckDocs = true
	report, err := workflows.Check(opts)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		if err := workflows.FormatCheckText(out, report); err != nil {
			return err
		}
	}
	if !report.OK {
		return fmt.Errorf("workflows check failed: %d error(s)", report.Summary.Errors)
	}
	return nil
}

func runWorkflowsBackfill(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("workflows backfill", flag.ContinueOnError)
	fs.SetOutput(out)
	var opts workflows.BackfillOptions
	var jsonOut bool
	fs.StringVar(&opts.Dir, "dir", ".", "project root directory")
	fs.StringVar(&opts.OutDir, "out", "", "generated docs directory to check (default <dir>/agentdocs/workflows)")
	fs.StringVar(&opts.Module, "module", "", "filter unconnected views and uncovered workflows to a single module")
	fs.IntVar(&opts.Limit, "limit", 0, "maximum unconnected views / uncovered workflows to display (0 = all)")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON backfill report")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel workflows backfill [--dir DIR] [--out DIR] [--module MOD] [--limit N] [--json]")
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
		return usage("workflows backfill takes no positional arguments\nusage: cicadel workflows backfill [--dir DIR] [--out DIR] [--module MOD] [--limit N] [--json]")
	}
	if opts.Limit < 0 {
		return usage("--limit must be >= 0\nusage: cicadel workflows backfill [--dir DIR] [--out DIR] [--module MOD] [--limit N] [--json]")
	}

	report, err := workflows.BuildBackfillReport(opts)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	return workflows.FormatBackfillText(out, report)
}
