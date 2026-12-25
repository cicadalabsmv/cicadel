package management

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/inspectdb"
	"gorm.io/gorm"
)

func (m Manager) dbShell(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("dbshell", flag.ContinueOnError)
	flags.SetOutput(out)
	readOnly := flags.Bool("read-only", false, "start transactions in read-only mode")
	dryRun := flags.Bool("dry-run", false, "validate target and psql availability without running psql")
	command := flags.String("command", "", "execute one SQL command and exit")
	alias := flags.String("database", "default", "configured PostgreSQL database alias")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if flags.NArg() != 0 {
		return usage("dbshell takes no positional arguments")
	}
	if _, ok := m.App.Settings.DatabaseConfigs()[*alias]; !ok {
		return usage("undeclared database alias %q", *alias)
	}
	if m.DB != nil {
		if err := m.checkDatabase(); err != nil {
			return err
		}
		if m.DB.Dialector.Name() != "postgres" {
			return database.ErrUnsupportedProvider
		}
	}
	spec, err := database.BuildShell(m.App.Settings.DatabaseConfigs()[*alias].URL, database.ShellOptions{
		Command:  *command,
		ReadOnly: *readOnly,
	})
	if err != nil {
		return err
	}
	if *dryRun {
		_, err := fmt.Fprintln(out, spec.Summary())
		return err
	}
	stdin := m.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stderr := m.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	return spec.Run(ctx, stdin, out, stderr)
}

func (m Manager) inspectDB(ctx context.Context, args []string, out io.Writer) (result error) {
	flags := flag.NewFlagSet("inspectdb", flag.ContinueOnError)
	flags.SetOutput(out)
	schemaName := flags.String("schema", "public", "PostgreSQL schema to inspect")
	pkgName := flags.String("package", "models", "Go package name for generated models")
	includeViews := flags.Bool("include-views", false, "include views and materialized views as read-only structs")
	includeInternal := flags.Bool("include-internal", false, "include Cicadel and River internal tables")
	emitRegistry := flags.Bool("registry", false, "emit a Models() []cicadel.Model registration helper")
	jsonOutput := flags.Bool("json", false, "emit structured schema, model and diagnostic JSON")
	outputFile := flags.String("output", "", "write output atomically to FILE instead of stdout")
	alias := flags.String("database", "default", "configured PostgreSQL database alias")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	selected, err := m.databaseFor(*alias)
	if err != nil {
		return err
	}
	if err := m.checkDatabase(); err != nil {
		return err
	}
	if selected.Dialector.Name() != "postgres" {
		return fmt.Errorf("inspectdb requires PostgreSQL")
	}

	inspected, err := inspectdb.Inspect(ctx, selected, inspectdb.Config{
		Schema:          *schemaName,
		Tables:          flags.Args(),
		IncludeViews:    *includeViews,
		IncludeInternal: *includeInternal,
	})
	if err != nil {
		return err
	}
	generated, err := inspectdb.Generate(inspected, inspectdb.GenerateOptions{
		Package:      *pkgName,
		IncludeViews: *includeViews,
		EmitRegistry: *emitRegistry,
	})
	if err != nil {
		return err
	}

	var payload []byte
	if *jsonOutput {
		doc := struct {
			Schema      *inspectdb.Schema      `json:"schema"`
			Models      []inspectdb.ModelSpec  `json:"models"`
			Diagnostics []inspectdb.Diagnostic `json:"diagnostics,omitempty"`
		}{
			Schema:      inspected,
			Models:      generated.Models,
			Diagnostics: generated.Diagnostics,
		}
		encoded, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		payload = append(encoded, '\n')
	} else {
		payload = generated.Source
	}

	if *outputFile == "" {
		if _, err := out.Write(payload); err != nil {
			return err
		}
	} else {
		if err := writeAtomicFile(*outputFile, payload); err != nil {
			return err
		}
	}

	if !*jsonOutput && m.Stderr != nil && len(generated.Diagnostics) > 0 {
		for _, d := range generated.Diagnostics {
			target := d.Table
			if d.Column != "" {
				target += "." + d.Column
			}
			if target != "" {
				_, _ = fmt.Fprintf(m.Stderr, "%s %s (%s): %s\n", d.Severity, d.Code, target, d.Message)
			} else {
				_, _ = fmt.Fprintf(m.Stderr, "%s %s: %s\n", d.Severity, d.Code, d.Message)
			}
		}
	}
	return nil
}

func (m Manager) inspectModels(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("models", flag.ContinueOnError)
	flags.SetOutput(out)
	live := flags.Bool("live", false, "compare registered models against the live PostgreSQL schema (read-only)")
	schemaName := flags.String("schema", "", "PostgreSQL schema for --live inspection (default public)")
	jsonOutput := flags.Bool("json", false, "emit structured JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if *schemaName != "" && !*live {
		return usage("--schema requires --live")
	}

	var liveDB *gorm.DB
	if *live {
		if m.DB == nil {
			return fmt.Errorf("this command requires a database")
		}
		if err := m.checkDatabase(); err != nil {
			return err
		}
		if m.DB.Dialector.Name() != "postgres" {
			return fmt.Errorf("live model inspection requires PostgreSQL")
		}
		liveDB = m.DB
	}

	allModels := m.App.Models()
	selected := allModels
	if filterApps := flags.Args(); len(filterApps) > 0 {
		knownApps := map[string]bool{}
		for _, app := range m.App.InstalledApps() {
			knownApps[app.Name] = true
		}
		want := map[string]bool{}
		for _, name := range filterApps {
			if !knownApps[name] {
				return usage("unknown app %q", name)
			}
			want[name] = true
		}
		selected = make([]cicadel.RegisteredModel, 0, len(allModels))
		for _, model := range allModels {
			if want[model.App] {
				selected = append(selected, model)
			}
		}
	}

	reports, err := inspectdb.InspectModels(ctx, selected, liveDB, *schemaName)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(reports)
	}
	if len(reports) == 0 {
		_, err := fmt.Fprintln(out, "No models registered.")
		return err
	}
	for _, rep := range reports {
		pks := "none"
		if len(rep.PrimaryKeys) > 0 {
			pks = strings.Join(rep.PrimaryKeys, ",")
		}
		if _, err := fmt.Fprintf(out, "%s.%s table=%s pk=%s columns=%d\n", rep.App, rep.Name, rep.Table, pks, len(rep.Columns)); err != nil {
			return err
		}
		for _, col := range rep.Columns {
			var attrs []string
			if col.Primary {
				attrs = append(attrs, "pk")
			}
			if col.NotNull {
				attrs = append(attrs, "not null")
			}
			suffix := ""
			if len(attrs) > 0 {
				suffix = " [" + strings.Join(attrs, ", ") + "]"
			}
			if _, err := fmt.Fprintf(out, "  %s %s (%s)%s\n", col.Column, col.DataType, col.GoType, suffix); err != nil {
				return err
			}
		}
		if len(rep.Indexes) > 0 {
			if _, err := fmt.Fprintf(out, "  indexes: %s\n", strings.Join(rep.Indexes, ", ")); err != nil {
				return err
			}
		}
		if rep.Live != nil {
			if !rep.Live.TableExists {
				if _, err := fmt.Fprintf(out, "  live (%s): missing table\n", rep.Live.Schema); err != nil {
					return err
				}
			} else if len(rep.Live.MissingColumns) == 0 && len(rep.Live.ExtraColumns) == 0 {
				if _, err := fmt.Fprintf(out, "  live (%s): ok\n", rep.Live.Schema); err != nil {
					return err
				}
			} else {
				var parts []string
				if len(rep.Live.MissingColumns) > 0 {
					parts = append(parts, "missing="+strings.Join(rep.Live.MissingColumns, ","))
				}
				if len(rep.Live.ExtraColumns) > 0 {
					parts = append(parts, "extra="+strings.Join(rep.Live.ExtraColumns, ","))
				}
				if _, err := fmt.Fprintf(out, "  live (%s): drift (%s)\n", rep.Live.Schema, strings.Join(parts, "; ")); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func hasLiveFlag(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return a == "--live" || a == "-live" || a == "--live=true" || a == "-live=true"
	})
}

func writeAtomicFile(dest string, data []byte) (result error) {
	dir := filepath.Dir(dest)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	file, err := os.CreateTemp(dir, ".cicadel-inspect-*")
	if err != nil {
		return err
	}
	defer func() {
		if result != nil {
			_ = os.Remove(file.Name())
		}
	}()
	if _, err := file.Write(data); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), dest)
}
