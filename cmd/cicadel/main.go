package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/cicadalabsmv/cicadel/internal/devserver"
	"github.com/cicadalabsmv/cicadel/internal/docscli"
	"github.com/cicadalabsmv/cicadel/internal/mcp"
	"github.com/cicadalabsmv/cicadel/internal/scaffold"
	"github.com/cicadalabsmv/cicadel/internal/testrunner"
	"github.com/cicadalabsmv/cicadel/internal/verify"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/signing"
	"github.com/cicadalabsmv/cicadel/pkg/uic"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(management.ExitCode(e))
	}
}
func run(args []string) error {
	if len(args) == 0 {
		return usage("usage: cicadel startproject DIRECTORY MODULE | startapp NAME [DIRECTORY] [--api | --crud MODEL | --fullstack MODEL] | startpackage DIRECTORY MODULE NAME | generate <crud|component|page> ... | workflows <generate|check|backfill> [flags] | e2e <install|test|record|gallery> [flags] | static <build|check|serve> [flags] | dev [status|errors|logs|requests|screenshot|snapshot|check-page|interact|browser install] [flags] | test [--report FILE] [--strict] [--require-integration] [-- GO_TEST_ARGS] | verify [--json] [--fast] [--check-only] [--deploy] [--skip-db] [--strict] [--e2e] [--test PKG] | docs [--list | --search QUERY | TOPIC] [--json] | mcp [--dir DIRECTORY] [--allow-mutate]")
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Println("cicadel startproject DIRECTORY MODULE | startapp NAME [DIRECTORY] [--api | --crud MODEL | --fullstack MODEL] | startpackage DIRECTORY MODULE NAME | generate <crud|component|page> <app>:<Name> [flags] | workflows <generate|check|backfill> [flags] | e2e <install|test|record|gallery> [flags] | static <build|check|serve> [flags] | dev [status|errors|logs|requests|screenshot|snapshot|check-page|interact|browser install] [--dir DIRECTORY] [--addr HOST:PORT] [--hold-timeout DURATION] [--interval DURATION] [--shutdown-timeout DURATION] [--allow-mutate] | ui [new|generate|build|check|list|css] | docs [--list | --search QUERY | TOPIC] [--json] | mcp [--dir DIRECTORY] [--allow-mutate] | test [--require-integration] (SQLite by default, set CICADEL_TEST_DATABASE_URL for PostgreSQL) | verify [--json] [--fast] [--check-only] [--deploy] [--skip-db] [--strict] [--e2e] [--test PKG] | secretkey")
		return nil
	case "generate":
		return runGenerate(args[1:], os.Stdout)
	case "workflows":
		return runWorkflows(args[1:], os.Stdout)
	case "e2e":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return runE2E(ctx, args[1:], os.Stdout, os.Stderr)
	case "static":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return runStatic(ctx, args[1:], os.Stdout, os.Stderr)
	case "mcp":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return mcp.Command(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "docs":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return docscli.Run(ctx, args[1:], os.Stdout)
	case "secretkey":
		return runSecretKey(args[1:])
	case "dev":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return devserver.Command(ctx, args[1:], os.Stdout)
	case "ui":
		if len(args) > 1 && args[1] == "new" {
			return runGenerateComponent(args[2:], os.Stdout)
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return uic.Run(ctx, args[1:], os.Stdout)
	case "test":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return testrunner.Run(ctx, args[1:], os.Stdout, os.Stderr)
	case "verify":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return runVerify(ctx, args[1:])
	case "startproject":
		return runStartProject(args[1:])
	case "startpackage":
		return runStartPackage(args[1:])
	case "startapp":
		return runStartApp(args[1:])
	default:
		return usage("unknown command %q", args[0])
	}
}

func usage(format string, args ...any) error {
	return management.UsageError{Err: fmt.Errorf(format, args...)}
}

func runSecretKey(args []string) error {
	fs := flag.NewFlagSet("secretkey", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel secretkey")
		fmt.Fprintln(fs.Output())
		fmt.Fprintln(fs.Output(), "Generate a cryptographically random signing key and print it to stdout.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if fs.NArg() != 0 {
		return usage("usage: cicadel secretkey")
	}
	fmt.Println(signing.GenerateKey())
	return nil
}

func runStartProject(args []string) error {
	fs := flag.NewFlagSet("startproject", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	fs.Bool("accounts", false, "include accounts scaffolding (enabled by default)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel startproject DIRECTORY MODULE [flags]")
		fmt.Fprintln(fs.Output())
		fmt.Fprintln(fs.Output(), "Scaffold a new Cicadel project in DIRECTORY using Go module path MODULE.")
		fmt.Fprintln(fs.Output())
		fmt.Fprintln(fs.Output(), "Flags:")
		fs.PrintDefaults()
	}
	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 2 {
		return usage("usage: cicadel startproject DIRECTORY MODULE")
	}
	if strings.TrimSpace(pos[0]) == "" {
		return usage("directory must not be empty\nusage: cicadel startproject DIRECTORY MODULE")
	}
	if err := scaffold.Project(pos[0], pos[1]); err != nil {
		if errors.Is(err, scaffold.ErrInvalidModulePath) {
			return usage("%v\nusage: cicadel startproject DIRECTORY MODULE", err)
		}
		return err
	}
	fmt.Printf("Created Cicadel project %s in %s\n", pos[1], pos[0])
	fmt.Println("  Read AGENTS.md first (has exact APIs for routes, models, sessions, uploads, ui/kit, migrations, and apptest).")
	fmt.Println("  Key files:       project/apps.go, project/urls.go, project/deps.go, project/styles/input.css")
	fmt.Println("  Add a CRUD app:  cicadel startapp <name> --crud <Model>  (or --fullstack <Model>)")
	fmt.Println("  Migrations:      go run . makemigrations <app> [--name <slug>] && go run . migrate")
	fmt.Println("  UI build/check:  cicadel ui build && cicadel ui check --json")
	fmt.Println("  Run / test:      CICADEL_DEBUG=true go run . runserver --addr 127.0.0.1:8000  |  go test ./...  |  cicadel verify --json")
	return nil
}

func runStartPackage(args []string) error {
	fs := flag.NewFlagSet("startpackage", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cicadel startpackage DIRECTORY MODULE NAME")
		fmt.Fprintln(fs.Output())
		fmt.Fprintln(fs.Output(), "Scaffold a new reusable Cicadel package in DIRECTORY.")
	}
	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if len(pos) != 3 {
		return usage("usage: cicadel startpackage DIRECTORY MODULE NAME")
	}
	return scaffold.Package(pos[0], pos[1], pos[2])
}

func runStartApp(args []string) error {
	fs := flag.NewFlagSet("startapp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	apiFlag := fs.Bool("api", false, "scaffold a model-backed JSON API resource")
	crudModel := fs.String("crud", "", "scaffold a vertical-slice web CRUD resource for MODEL")
	fullstackModel := fs.String("fullstack", "", "scaffold a vertical-slice web CRUD + JSON API resource for MODEL")
	pos, err := parseInterspersedFlags(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	var crudSet, fullstackSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "crud":
			crudSet = true
		case "fullstack":
			fullstackSet = true
		}
	})
	modes := 0
	if *apiFlag {
		modes++
	}
	if crudSet {
		modes++
	}
	if fullstackSet {
		modes++
	}
	if modes > 1 {
		return usage("startapp accepts at most one of --api, --crud, or --fullstack")
	}
	if crudSet && strings.TrimSpace(*crudModel) == "" {
		return usage("usage: cicadel startapp NAME [DIRECTORY] --crud MODEL")
	}
	if fullstackSet && strings.TrimSpace(*fullstackModel) == "" {
		return usage("usage: cicadel startapp NAME [DIRECTORY] --fullstack MODEL")
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usage("usage: cicadel startapp NAME [DIRECTORY] [--api | --crud MODEL | --fullstack MODEL]")
	}
	name := pos[0]
	dest := filepath.Join("apps", name)
	if len(pos) == 2 {
		dest = pos[1]
	}
	switch {
	case *apiFlag:
		if err := scaffold.AppWithAPI(dest, name); err != nil {
			return err
		}
	case crudSet:
		if err := scaffold.AppWithCRUD(dest, name, strings.TrimSpace(*crudModel)); err != nil {
			return err
		}
	case fullstackSet:
		if err := scaffold.AppWithFullstack(dest, name, strings.TrimSpace(*fullstackModel)); err != nil {
			return err
		}
	default:
		if err := scaffold.App(dest, name); err != nil {
			return err
		}
	}
	fmt.Printf("Created app %q in %s\n", name, dest)
	fmt.Printf("  Migrations:      go run . makemigrations %s [--name <slug>] && go run . migrate\n", name)
	fmt.Println("  UI build/check:  cicadel ui build && cicadel ui check --json")
	fmt.Println("  Test / verify:   go test ./...  |  cicadel verify --json")
	return nil
}

func runVerify(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	var opts verify.Options
	jsonOutput := flags.Bool("json", false, "emit unified JSON verification report")
	flags.BoolVar(&opts.Fast, "fast", false, "skip running tests")
	flags.BoolVar(&opts.CheckOnly, "check-only", false, "check UI staleness without writing generated files")
	flags.BoolVar(&opts.Deploy, "deploy", false, "include deployment checks")
	flags.BoolVar(&opts.SkipDB, "skip-db", false, "skip database checks")
	flags.BoolVar(&opts.Strict, "strict", false, "fail verification when any tests are skipped")
	flags.BoolVar(&opts.Strict, "fail-on-skip", false, "alias for --strict")
	flags.BoolVar(&opts.E2E, "e2e", false, "run headless E2E tests (CICADEL_E2E_VIDEO=0)")
	flags.Func("test", "target package pattern for go test (may be repeated)", func(v string) error {
		v = strings.TrimSpace(v)
		if v == "" {
			return fmt.Errorf("test package pattern must not be empty")
		}
		opts.Tests = append(opts.Tests, v)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return management.UsageError{Err: err}
	}
	if flags.NArg() != 0 {
		return usage("verify takes no positional arguments")
	}
	report, err := verify.Run(ctx, opts)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		if err := verify.FormatText(os.Stdout, report); err != nil {
			return err
		}
	}
	if !report.OK {
		return fmt.Errorf("verification failed")
	}
	return nil
}
