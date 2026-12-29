package management

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"sort"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
)

// UsageError distinguishes invalid invocation from a runtime failure.
type UsageError struct{ Err error }

func (e UsageError) Error() string { return e.Err.Error() }
func (e UsageError) Unwrap() error { return e.Err }

// ExitCode is the process status contract for CLI entry points.
func ExitCode(err error) int {
	if err == nil || err == flag.ErrHelp {
		return 0
	}
	switch cause := err.(type) {
	case UsageError, *UsageError:
		return 2
	case interface{ Unwrap() []error }:
		code, children := 0, 0
		for _, child := range cause.Unwrap() {
			if child == nil {
				continue
			}
			children++
			next := ExitCode(child)
			if next == 1 {
				return 1
			}
			if next == 2 || code == 0 {
				code = next
			}
		}
		if children > 0 {
			return code
		}
	case interface{ Unwrap() error }:
		// A non-nil error whose cause is nil is still a failure.
		if inner := cause.Unwrap(); inner != nil {
			return ExitCode(inner)
		}
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}

var commandName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func usage(format string, args ...any) error { return UsageError{fmt.Errorf(format, args...)} }

func (m Manager) help(output io.Writer, name string) error {
	if name == "" {
		for _, name := range m.CommandNames() {
			if _, err := fmt.Fprintln(output, name); err != nil {
				return err
			}
		}
		return nil
	}
	text, ok := builtinHelp[name]
	if !ok {
		text, ok = m.CommandHelp[name]
		if !ok {
			for _, app := range m.App.InstalledApps() {
				for local, help := range app.CommandHelp {
					if app.Name+":"+local == name {
						text, ok = help, true
					}
				}
			}
		}
		if !ok {
			_, ok = m.Commands[name]
			if !ok {
				_, ok = m.App.Command(name)
			}
			text = "Pass arguments directly to the command; custom flags are defined by its author."
		}
	}
	if !ok {
		return m.unknownCommand(name)
	}
	_, err := fmt.Fprintf(output, "%s\n%s\n", name, text)
	return err
}

var builtinHelp = map[string]string{
	"generatequeries":  "generatequeries: generate typed GORM queries from registered Models offline into query/.",
	"collectstatic":    "collectstatic [--compress] DIRECTORY: write hashed app static files, optional .gz sidecars and manifest.json offline for a CDN or proxy.",
	"findstatic":       "findstatic [--json] [QUERY...]: locate published app static files and their hashed URLs offline.",
	"help":             "help [COMMAND]: list commands or show command help.",
	"check":            "check [--deploy] [--schema] [--skip-db] [--json] [--fail-level info|warning|error]: run read-only configuration checks. --schema compares registered GORM models against the live PostgreSQL or SQLite schema. --skip-db runs checks without connecting to the database; an unreachable database is otherwise reported as database:connection beside the other findings.",
	"apps":             "apps [--json]: list registered apps in dependency order with their settings, emitted events and event subscriptions.",
	"routes":           "routes [--json] [--app NAME] [--skip-db]: list registered HTTP routes with methods, paths, names, owning app and path parameters.",
	"describe":         "describe [--json] [--skip-db]: output a compact, secret-redacted project manifest of apps, routes, models, migrations, API endpoints, settings and commands.",
	"runserver":        "runserver [--addr HOST:PORT | HOST:PORT]: serve HTTP until interrupted (default CICADEL_ADDRESS / CICADEL_ADDR or 127.0.0.1:8000); use cicadel dev for rebuild/restart. Local dev env vars: CICADEL_DEBUG=true, DATABASE_URL, CICADEL_ADDRESS (or CICADEL_ADDR).",
	"worker":           "worker: run installed apps' job workers and periodic jobs until interrupted, then finish running jobs.",
	"makemigrations":   "makemigrations [APP | --app APP] [--name NAME] [--check | --dry-run] [--empty | --data-up-file FILE (--data-down-file FILE | --irreversible)]: generate recorded SQL offline.",
	"squashmigrations": "squashmigrations APP THROUGH [--name NAME | --retire]: write a verified replacement; --retire verifies the connected database and archives originals in a retirement manifest before removing files.",
	"migrate":          "migrate [APP [TARGET]|apply|plan|verify|adopt|baseline|recover] [--target APP=TARGET] [--allow-data-loss] [--quiet|-q]: apply, plan or reverse recorded PostgreSQL history. TARGET is a version, name or zero. Applying prints one line per migration and a summary, or \"No migrations to apply.\"; --quiet suppresses them.",
	"showmigrations":   "showmigrations [APP]: list applied and pending PostgreSQL migrations.",
	"sqlmigrate":       "sqlmigrate APP MIGRATION [--down]: print recorded SQL without connecting to PostgreSQL.",
	"dumpdata":         "dumpdata [APP[.MODEL]...] [--output FILE] [--natural] [--exclude APP.MODEL:COLUMN]: write registered model rows as deterministic JSON fixtures (excluding secret fields by default).",
	"loaddata":         "loaddata [--if-empty] FIXTURE...: upsert fixture files or app fixtures by primary key in one transaction and reset sequences. --if-empty skips a fixture when any table it writes already has rows, so seed data loads once and the command is safe to repeat.",
	"dbshell":          "dbshell [--read-only] [--dry-run] [--command SQL]: open a PostgreSQL psql shell using DATABASE_URL without exposing passwords in process arguments.",
	"inspectdb":        "inspectdb [--schema NAME] [--package NAME] [--include-views] [--include-internal] [--registry] [--json] [--output FILE] [TABLE...]: introspect PostgreSQL tables and emit reviewable Go model structs.",
	"models":           "models [--live] [--schema NAME] [--json] [APP...]: inspect registered models offline, or compare them read-only against PostgreSQL with --live.",
}

func (m Manager) check(ctx context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(output)
	deploy := flags.Bool("deploy", false, "include deployment checks")
	schemaCheck := flags.Bool("schema", false, "verify registered models match the live database schema")
	jsonOutput := flags.Bool("json", false, "emit structured diagnostics")
	level := flags.String("fail-level", "error", "minimum failing severity: info, warning, error")
	skipDB := flags.Bool("skip-db", false, "skip database checks; run configuration checks without PostgreSQL")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if flags.NArg() != 0 {
		return usage("check takes no positional arguments")
	}
	threshold := cicadel.Severity(*level)
	if !threshold.Valid() {
		return usage("invalid check failure severity")
	}
	messages, err := m.App.SystemChecks(ctx, *deploy)
	if err != nil {
		return err
	}
	switch {
	case *skipDB:
		// Offline mode: neither the provider nor connectivity is checked.
	case m.DatabaseErr != nil:
		messages = append(messages, cicadel.CheckMessage{ID: "database:connection", Severity: cicadel.Error, Message: m.DatabaseErr.Error(), Hint: "Create the database and check DATABASE_URL, or run check --skip-db for configuration checks only."})
	default:
		if err = m.checkDatabase(); err != nil {
			messages = append(messages, cicadel.CheckMessage{ID: "database:provider", Severity: cicadel.Error, Message: err.Error()})
		} else if *schemaCheck {
			schemaMsgs, schemaErr := m.checkSchemaParity(ctx)
			if schemaErr != nil {
				return schemaErr
			}
			messages = append(messages, schemaMsgs...)
		}
	}
	failed := false
	for _, message := range messages {
		failed = failed || message.Severity.AtLeast(threshold)
	}
	if *jsonOutput {
		err = json.NewEncoder(output).Encode(messages)
	} else {
		for _, message := range messages {
			if _, err = fmt.Fprintf(output, "%s %s: %s\n", message.Severity, message.ID, message.Message); err != nil {
				return err
			}
			if message.Hint != "" {
				if _, err = fmt.Fprintln(output, "  "+message.Hint); err != nil {
					return err
				}
			}
		}
		if !failed {
			passed := "System checks passed."
			if *skipDB {
				passed = "System checks passed (database checks skipped)."
			}
			_, err = fmt.Fprintln(output, passed)
		}
	}
	if err != nil {
		return err
	}
	if failed {
		return fmt.Errorf("system checks failed")
	}
	return nil
}

func (m Manager) checkSchemaParity(ctx context.Context) ([]cicadel.CheckMessage, error) {
	allModels := m.App.Models()
	if len(allModels) == 0 {
		return nil, nil
	}
	appAliases := map[string]string{}
	for _, app := range m.App.InstalledApps() {
		alias := app.DatabaseAlias
		if alias == "" {
			alias = "default"
		}
		appAliases[app.Name] = alias
	}
	modelsByAlias := map[string][]cicadel.RegisteredModel{}
	for _, model := range allModels {
		alias := appAliases[model.App]
		if alias == "" {
			alias = "default"
		}
		modelsByAlias[alias] = append(modelsByAlias[alias], model)
	}
	aliases := make([]string, 0, len(modelsByAlias))
	for alias := range modelsByAlias {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	var messages []cicadel.CheckMessage
	for _, alias := range aliases {
		db, err := m.databaseFor(alias)
		if err != nil {
			messages = append(messages, cicadel.CheckMessage{
				ID:       "database:schema:unavailable",
				Severity: cicadel.Error,
				Message:  fmt.Sprintf("schema parity check for database alias %q: %v", alias, err),
				Hint:     "Configure DATABASE_URL or run check --skip-db for configuration checks only.",
			})
			continue
		}
		findings, err := migrations.CheckRegisteredSchemaParity(ctx, db, modelsByAlias[alias])
		if err != nil {
			return nil, err
		}
		for _, f := range findings {
			messages = append(messages, cicadel.CheckMessage{
				ID:       "database:schema:" + f.Kind,
				Severity: cicadel.Error,
				Message:  f.Message,
				Hint:     f.FixHint,
			})
		}
	}
	return messages, nil
}
