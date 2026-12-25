package migrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel"
)

type Config struct {
	Apps   []Definition
	Output io.Writer
}

// New registers an offline build command. Constructors and generation never open
// a database. The host must likewise avoid connecting before command dispatch.
func New(config Config) (cicadel.App, error) {
	definitions := map[string]Definition{}
	var dependencies []string
	for _, d := range config.Apps {
		if !label.MatchString(d.Name) || d.Name == "migrations" || d.Directory == "" {
			return cicadel.App{}, errors.New("invalid migration app definition")
		}
		if _, exists := definitions[d.Name]; exists {
			return cicadel.App{}, fmt.Errorf("duplicate model app %s", d.Name)
		}
		d.Models = append([]any(nil), d.Models...)
		d.References = append([]ReferenceSource(nil), d.References...)
		types := map[string]CustomType{}
		for name, typ := range d.CustomTypes {
			types[name] = typ
		}
		d.CustomTypes = types
		definitions[d.Name] = d
		dependencies = append(dependencies, d.Name)
	}
	if len(definitions) == 0 {
		return cicadel.App{}, errors.New("register at least one model app")
	}
	output := config.Output
	if output == nil {
		output = os.Stdout
	}
	command := func(ctx context.Context, args []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(args) == 0 {
			return errors.New("usage: migrations:makemigrations APP [--name NAME] [--check | --dry-run]")
		}
		d, exists := definitions[args[0]]
		if !exists {
			return fmt.Errorf("unregistered model app %q", args[0])
		}
		var options Options
		var changesFile string
		var dataUpFile, dataDownFile string
		var empty, irreversible bool
		flags := flag.NewFlagSet("makemigrations", flag.ContinueOnError)
		flags.SetOutput(output)
		alias := flags.String("database", "", "database alias for this app's migration history")
		flags.StringVar(&options.ConcurrentIndex, "concurrent-index", "", "explicit single added index to build outside a transaction")
		flags.Int64Var(&options.Version, "version", 0, "explicit new migration ID for independent branches")
		flags.BoolVar(&options.Merge, "merge", false, "explicitly merge compatible parent heads")
		flags.Func("parent", "parent version (repeat for merge)", func(s string) error {
			v, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return err
			}
			options.Parents = append(options.Parents, v)
			return nil
		})
		flags.Func("depends", "APP:VERSION dependency (repeat)", func(s string) error {
			app, value, ok := strings.Cut(s, ":")
			if !ok {
				return fmt.Errorf("dependency must be APP:VERSION")
			}
			v, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return err
			}
			options.Dependencies = append(options.Dependencies, Ref{app, v})
			return nil
		})
		flags.StringVar(&changesFile, "changes", "", "JSON file containing explicit changes")
		flags.StringVar(&dataUpFile, "data-up-file", "", "authored SQL file for a data migration")
		flags.StringVar(&dataDownFile, "data-down-file", "", "reverse SQL file for a data migration")
		flags.BoolVar(&empty, "empty", false, "record an empty ordering migration")
		flags.BoolVar(&irreversible, "irreversible", false, "explicitly acknowledge that a data step cannot be reversed")
		flags.BoolVar(&options.NonTransactionalData, "nontransactional-data", false, "run a reversible data step outside a transaction with dirty-state recovery")
		flags.StringVar(&options.Name, "name", "models", "migration name")
		flags.BoolVar(&options.Check, "check", false, "fail when model changes require a migration")
		flags.BoolVar(&options.DryRun, "dry-run", false, "print SQL without writing files")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
		configured := d.Alias
		if configured == "" {
			configured = "default"
		}
		if *alias != "" && *alias != configured {
			return fmt.Errorf("app %s migrations belong to database alias %q", d.Name, configured)
		}
		if changesFile != "" {
			data, err := os.ReadFile(changesFile)
			if err != nil {
				return err
			}
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&options.Changes); err != nil {
				return err
			}
			var extra any
			if err := dec.Decode(&extra); err != io.EOF {
				return errors.New("trailing changes JSON")
			}
		}
		if (empty && (dataUpFile != "" || options.NonTransactionalData)) || (dataUpFile == "" && (dataDownFile != "" || irreversible || options.NonTransactionalData)) || (irreversible && dataDownFile != "") || (changesFile != "" && (empty || dataUpFile != "")) || (options.Merge && (empty || dataUpFile != "")) {
			return errors.New("choose one of model generation, --empty, or --data-up-file; reverse SQL and --irreversible are exclusive")
		}
		var result Result
		var err error
		if empty || dataUpFile != "" {
			up, down := "SELECT 1;", "SELECT 1;"
			if dataUpFile != "" {
				data, e := os.ReadFile(dataUpFile)
				if e != nil {
					return e
				}
				up = string(data)
				down = ""
				if dataDownFile != "" {
					data, e = os.ReadFile(dataDownFile)
					if e != nil {
						return e
					}
					down = string(data)
					if strings.TrimSpace(down) == "" {
						return errors.New("reverse SQL file is empty; use --irreversible if the step cannot be reversed")
					}
				} else if !irreversible {
					return errors.New("data migration requires --data-down-file or --irreversible")
				}
			}
			result, err = RecordData(d, up, down, options)
		} else {
			result, err = Generate(d, options)
		}
		if err != nil && !errors.Is(err, ErrChanges) {
			return err
		}
		if len(result.DeferredForeignKeys) > 0 {
			fmt.Fprintf(output, "Deferred foreign keys %s until their deferred references are recorded; run makemigrations %s again afterwards.\n", strings.Join(result.DeferredForeignKeys, ", "), d.Name)
		}
		if err != nil {
			return err
		}
		switch {
		case !result.Changed:
			_, err = fmt.Fprintln(output, "No model changes.")
		case options.DryRun:
			_, err = fmt.Fprint(output, result.SQL)
		default:
			_, err = fmt.Fprintln(output, "Created", result.Path)
		}
		return err
	}
	return cicadel.App{Name: "migrations", DependsOn: dependencies, Manifest: &cicadel.Manifest{Module: modulePath, Version: moduleVersion(), API: cicadel.AppAPIVersion}, BuildCommands: map[string]cicadel.Command{"makemigrations": command}}, nil
}
