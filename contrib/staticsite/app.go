package staticsite

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

// App returns an installable cicadel.App named "staticsite" registering the
// staticsite:build, staticsite:check, and staticsite:serve management commands.
func (s *Site) App() cicadel.App {
	return cicadel.App{
		Name: "staticsite",
		Manifest: &cicadel.Manifest{
			Module:  "github.com/cicadalabsmv/cicadel/contrib/staticsite",
			Version: "v0.1.1",
			API:     cicadel.AppAPIVersion,
		},
		Commands: map[string]cicadel.Command{
			"build": s.cmdBuild,
			"check": s.cmdCheck,
			"serve": s.cmdServe,
		},
		CommandHelp: map[string]string{
			"build": "Export the application to a frozen static site directory (--out, --base-url, --json, --no-check)",
			"check": "Run 3-layer static-compatibility checks and link audits without modifying OutputDir (--out, --base-url, --json)",
			"serve": "Serve a built static site directory locally (--dir, --addr)",
		},
	}
}

func (s *Site) cloneWithOverrides(outDir, baseURL string, noCheck bool) *Site {
	cfg := s.cfg
	if strings.TrimSpace(outDir) != "" {
		cfg.OutputDir = outDir
	}
	if strings.TrimSpace(baseURL) != "" {
		cfg.BaseURL = baseURL
	}
	if noCheck {
		cfg.SkipHTMLAudit = true
	}
	return New(s.app, cfg)
}

func (s *Site) cmdBuild(ctx context.Context, args []string) error {
	return s.runBuildCommand(ctx, args, os.Stdout)
}

func (s *Site) runBuildCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("staticsite:build", flag.ContinueOnError)
	fs.SetOutput(out)
	outDir := fs.String("out", "", "output directory (overrides Config.OutputDir)")
	baseURL := fs.String("base-url", "", "public base URL (overrides Config.BaseURL)")
	jsonOut := fs.Bool("json", false, "emit JSON build report")
	noCheck := fs.Bool("no-check", false, "skip Layer 3 post-render HTML and link audit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if fs.NArg() != 0 {
		return management.UsageError{Err: errors.New("usage: staticsite:build [--out DIR] [--base-url URL] [--json] [--no-check]")}
	}
	target := s.cloneWithOverrides(*outDir, *baseURL, *noCheck)
	report, err := target.Build(ctx)
	if report != nil {
		if *jsonOut {
			_ = report.WriteJSON(out)
		} else {
			_ = report.FormatText(out)
		}
	}
	return err
}

func (s *Site) cmdCheck(ctx context.Context, args []string) error {
	return s.runCheckCommand(ctx, args, os.Stdout)
}

func (s *Site) runCheckCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("staticsite:check", flag.ContinueOnError)
	fs.SetOutput(out)
	outDir := fs.String("out", "", "existing output directory to report or audit")
	baseURL := fs.String("base-url", "", "public base URL (overrides Config.BaseURL)")
	jsonOut := fs.Bool("json", false, "emit JSON check report")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if fs.NArg() != 0 {
		return management.UsageError{Err: errors.New("usage: staticsite:check [--out DIR] [--base-url URL] [--json]")}
	}
	target := s.cloneWithOverrides(*outDir, *baseURL, false)
	report, err := target.Check(ctx)
	if report != nil {
		if *jsonOut {
			_ = report.WriteJSON(out)
		} else {
			_ = report.FormatText(out)
		}
	}
	return err
}

func (s *Site) cmdServe(ctx context.Context, args []string) error {
	return s.runServeCommand(ctx, args, os.Stdout)
}

func (s *Site) runServeCommand(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("staticsite:serve", flag.ContinueOnError)
	fs.SetOutput(out)
	defaultDir := s.cfg.OutputDir
	if defaultDir == "" {
		defaultDir = "public"
	}
	dir := fs.String("dir", defaultDir, "directory to serve")
	addr := fs.String("addr", "127.0.0.1:4173", "listen address")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if fs.NArg() != 0 {
		return management.UsageError{Err: errors.New("usage: staticsite:serve [--dir DIR] [--addr HOST:PORT]")}
	}
	fmt.Fprintf(out, "Serving static site %s at http://%s\n", *dir, *addr)
	return Serve(ctx, *dir, *addr)
}
