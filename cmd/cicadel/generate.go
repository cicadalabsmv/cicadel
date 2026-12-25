package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/pkg/management"
)

const generateUsage = "usage: cicadel generate <crud|component|page> <app>:<Name> [flags]"

func runGenerate(args []string, out io.Writer) error {
	if len(args) == 0 {
		return usage(generateUsage)
	}
	switch args[0] {
	case "help", "--help", "-h":
		printGenerateHelp(out)
		return nil
	case "crud":
		return runGenerateCRUD(args[1:], out)
	case "component":
		return runGenerateComponent(args[1:], out)
	case "page":
		return runGeneratePage(args[1:], out)
	default:
		return usage("unknown generate subcommand %q\n%s", args[0], generateUsage)
	}
}

func printGenerateHelp(out io.Writer) {
	fmt.Fprintln(out, "cicadel generate — deterministic model-driven and UI generators")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Subcommands:")
	fmt.Fprintln(out, "  crud <app>:<Model>[,<Model>...]  Generate views.NewResource CRUD, optional admin/API bridges, and apptest tests")
	fmt.Fprintln(out, "    --views=true           Generate views_<snake>.go (default true)")
	fmt.Fprintln(out, "    --templates=false      Retained for compatibility (views.NewResource renders ui/kit natively)")
	fmt.Fprintln(out, "    --admin                Generate admin_<snake>.go")
	fmt.Fprintln(out, "    --api                  Generate api_<snake>.go")
	fmt.Fprintln(out, "    --tests=true           Generate <snake>_crud_test.go (default true)")
	fmt.Fprintln(out, "    --actions LIST         Comma-separated POST action names (e.g. publish,archive)")
	fmt.Fprintln(out, "    --prefix PATH          Override base URL prefix (default /<plural_snake>)")
	fmt.Fprintln(out, "    --dir DIR              Project root directory (default .)")
	fmt.Fprintln(out, "    --dry-run              Preview report without writing files")
	fmt.Fprintln(out, "    --force                Overwrite existing generated files")
	fmt.Fprintln(out, "    --json                 Emit JSON agent handoff report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  component <app>:<Name>   Generate a typed component and test (.templ or --tsx)")
	fmt.Fprintln(out, "    --props SPEC           Comma-separated props (e.g. Title:string,Count:int,Active:bool)")
	fmt.Fprintln(out, "    --slots SPEC           Comma-separated slot names (e.g. Header,Children)")
	fmt.Fprintln(out, "    --kind KIND            Layout style: default|card|table|form|modal|page")
	fmt.Fprintln(out, "    --dir DIR              Project root directory (default .)")
	fmt.Fprintln(out, "    --dry-run              Preview report without writing files")
	fmt.Fprintln(out, "    --force                Overwrite existing generated files")
	fmt.Fprintln(out, "    --json                 Emit JSON agent handoff report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "  page <app>:<Name>        Generate page handler, ui/kit shell .templ + *_templ.go, and test")
	fmt.Fprintln(out, "    --shell SHELL          Shell type: app|auth|marketing (default app)")
	fmt.Fprintln(out, "    --route PATH           Route path (default /<app>/<snake>)")
	fmt.Fprintln(out, "    --dir DIR              Project root directory (default .)")
	fmt.Fprintln(out, "    --dry-run              Preview report without writing files")
	fmt.Fprintln(out, "    --force                Overwrite existing generated files")
	fmt.Fprintln(out, "    --json                 Emit JSON agent handoff report")
}

func runGenerateCRUD(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("generate crud", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	opts := codegen.DefaultCRUDOptions("")
	var actionsRaw string
	var jsonOut bool
	fs.BoolVar(&opts.Views, "views", true, "generate views_<snake>.go")
	fs.BoolVar(&opts.Templates, "templates", false, "retained for compatibility (views.NewResource renders ui/kit natively)")
	fs.BoolVar(&opts.Admin, "admin", false, "generate admin_<snake>.go")
	fs.BoolVar(&opts.API, "api", false, "generate api_<snake>.go")
	fs.BoolVar(&opts.Tests, "tests", true, "generate <snake>_crud_test.go")
	fs.StringVar(&actionsRaw, "actions", "", "comma-separated custom POST action names")
	fs.StringVar(&opts.Prefix, "prefix", "", "URL prefix override")
	fs.StringVar(&opts.ProjectRoot, "dir", ".", "project root directory")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "compute report without writing files")
	fs.BoolVar(&opts.Force, "force", false, "overwrite existing files")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON report")

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 1 {
		return usage("usage: cicadel generate crud <app>:<Model>[,<Model>...] [flags]")
	}
	opts.Target = pos[0]
	if actionsRaw != "" {
		opts.Actions = []string{actionsRaw}
	}

	report, err := codegen.GenerateCRUD(opts)
	if err != nil {
		return err
	}
	return emitGenerateReport(out, report, jsonOut)
}

func runGenerateComponent(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("generate component", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var opts codegen.ComponentOptions
	var jsonOut bool
	fs.BoolVar(&opts.TSX, "tsx", false, "generate a typed server TSX component")
	fs.StringVar(&opts.PropsSpec, "props", "", "comma-separated Name:type props")
	fs.StringVar(&opts.SlotsSpec, "slots", "", "comma-separated PascalCase slot names")
	fs.StringVar(&opts.Kind, "kind", "default", "component kind: default|card|table|form|modal|page")
	fs.StringVar(&opts.ProjectRoot, "dir", ".", "project root directory")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "compute report without writing files")
	fs.BoolVar(&opts.Force, "force", false, "overwrite existing files")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON report")

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 1 {
		return usage("usage: cicadel generate component <app>:<Name> [flags]")
	}
	opts.Target = pos[0]

	report, err := codegen.GenerateComponent(opts)
	if err != nil {
		return err
	}
	return emitGenerateReport(out, report, jsonOut)
}

func runGeneratePage(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("generate page", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var opts codegen.PageOptions
	var jsonOut bool
	fs.StringVar(&opts.Shell, "shell", "app", "shell layout: app|auth|marketing")
	fs.StringVar(&opts.Route, "route", "", "HTTP route path")
	fs.StringVar(&opts.ProjectRoot, "dir", ".", "project root directory")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "compute report without writing files")
	fs.BoolVar(&opts.Force, "force", false, "overwrite existing files")
	fs.BoolVar(&jsonOut, "json", false, "emit JSON report")

	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 1 {
		return usage("usage: cicadel generate page <app>:<Name> [flags]")
	}
	opts.Target = pos[0]

	report, err := codegen.GeneratePage(opts)
	if err != nil {
		return err
	}
	return emitGenerateReport(out, report, jsonOut)
}

func emitGenerateReport(out io.Writer, report codegen.GenerateReport, jsonOut bool) error {
	if jsonOut {
		return report.WriteJSON(out)
	}
	_, err := io.WriteString(out, report.Format())
	return err
}

func parseInterspersedFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for len(args) > 0 {
		if args[0] == "--" {
			positional = append(positional, args[1:]...)
			break
		}
		if !strings.HasPrefix(args[0], "-") || args[0] == "-" {
			positional = append(positional, args[0])
			args = args[1:]
			continue
		}
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
	}
	return positional, nil
}
