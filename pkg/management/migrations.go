package management

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"gorm.io/gorm/schema"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
)

// ModelMigrationOptions keeps schema-generation configuration separate from
// runtime model ownership. References pin committed history, never live schemas.
type ModelMigrationOptions struct {
	References     []migrations.ReferenceSource
	CustomTypes    map[string]migrations.CustomType
	IndexIncludes  map[string][]string
	Exclusions     map[string][]migrations.ExclusionConstraint
	NamingStrategy schema.Namer
}

func isMissingMigrationDirectory(err error) bool { return errors.Is(err, fs.ErrNotExist) }

var makeMigrationsValueFlags = map[string]bool{
	"app":              true,
	"database":         true,
	"concurrent-index": true,
	"version":          true,
	"parent":           true,
	"depends":          true,
	"changes":          true,
	"data-up-file":     true,
	"data-down-file":   true,
	"name":             true,
}

const makeMigrationsUsage = "usage: manage.go makemigrations [app] [--name slug] [--check | --dry-run]"

// normalizeMakeMigrationsArgs accepts the app name either positionally (in any
// position relative to flags) or via --app / --app=NAME, and returns the
// resolved app name followed by the canonical [app, flags...] slice expected
// by contrib/migrations.
func normalizeMakeMigrationsArgs(args []string) (string, []string, error) {
	if len(args) == 0 {
		return "", nil, usage(makeMigrationsUsage)
	}
	var appFromFlag string
	var positionals []string
	var flagArgs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			trimmed := strings.TrimLeft(arg, "-")
			name, val, hasEq := strings.Cut(trimmed, "=")
			if name == "app" {
				if !hasEq {
					if i+1 >= len(args) {
						return "", nil, usage("flag needs an argument: --app; %s", makeMigrationsUsage)
					}
					i++
					val = args[i]
				}
				if val == "" {
					return "", nil, usage("flag --app requires a non-empty app name; %s", makeMigrationsUsage)
				}
				if appFromFlag != "" {
					return "", nil, usage("flag --app specified more than once; %s", makeMigrationsUsage)
				}
				appFromFlag = val
				continue
			}
			flagArgs = append(flagArgs, arg)
			if makeMigrationsValueFlags[name] && !hasEq && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	if appFromFlag != "" && len(positionals) > 0 {
		return "", nil, usage("specify app either positionally or with --app, not both; %s", makeMigrationsUsage)
	}
	var appName string
	switch {
	case appFromFlag != "":
		appName = appFromFlag
	case len(positionals) == 1:
		appName = positionals[0]
	case len(positionals) == 0:
		return "", nil, usage(makeMigrationsUsage)
	default:
		return "", nil, usage("unexpected positional arguments; %s", makeMigrationsUsage)
	}
	normalized := make([]string, 0, 1+len(flagArgs))
	normalized = append(normalized, appName)
	normalized = append(normalized, flagArgs...)
	return appName, normalized, nil
}

func (m Manager) makeMigrations(ctx context.Context, args []string, out io.Writer) error {
	appName, normalized, err := normalizeMakeMigrationsArgs(args)
	if err != nil {
		return err
	}
	var definitions []migrations.Definition
	dataMode := false
	for _, arg := range normalized[1:] {
		if arg == "--empty" || arg == "-empty" || strings.HasPrefix(arg, "--data-up-file") || strings.HasPrefix(arg, "-data-up-file") {
			dataMode = true
		}
	}
	for _, app := range m.App.InstalledApps() {
		if app.MigrationDirectory == "" {
			continue
		}
		options := m.MigrationOptions[app.Name]
		d := migrations.Definition{Name: app.Name, Alias: app.DatabaseAlias, Directory: app.MigrationDirectory, References: options.References, CustomTypes: options.CustomTypes, IndexIncludes: options.IndexIncludes, Exclusions: options.Exclusions, NamingStrategy: options.NamingStrategy}
		namer := options.NamingStrategy
		if namer == nil {
			namer = schema.NamingStrategy{}
		}
		cache := &sync.Map{}
		for _, model := range app.Models {
			value := reflect.New(model.Type).Interface()
			parsed, err := schema.Parse(value, cache, namer)
			if err != nil {
				return err
			}
			if parsed.Table != model.Table {
				return fmt.Errorf("model %s:%s declares table %s but GORM uses %s", app.Name, model.Name, model.Table, parsed.Table)
			}
			d.Models = append(d.Models, value)
		}
		if len(d.Models) == 0 && app.Name == appName && !dataMode {
			return fmt.Errorf("app %s has no registered Models", app.Name)
		}
		if len(d.Models) > 0 || (dataMode && app.Name == appName) {
			definitions = append(definitions, d)
		}
	}
	if len(definitions) == 0 {
		return fmt.Errorf("register app Models and MigrationDirectory before generating migrations")
	}
	// Match relations against installed apps' recorded tables. This includes
	// package-owned histories (for example accounts) that have no model registry.
	owners := map[string]string{}
	placements := map[string]string{}
	type source struct {
		directory string
		embedded  fs.FS
		version   int64
	}
	sources := map[string]source{}
	for _, app := range m.App.InstalledApps() {
		placements[app.Name] = app.DatabaseAlias
		s := source{directory: app.MigrationDirectory, embedded: app.Migrations}
		if s.directory != "" {
			s.embedded = nil
		}
		if s.directory != "" || s.embedded != nil {
			history, err := migrations.ReadHistory(migrations.Definition{Name: app.Name, Alias: app.DatabaseAlias, Directory: s.directory, Source: s.embedded})
			if err != nil && !isMissingMigrationDirectory(err) {
				return fmt.Errorf("read %s history: %w", app.Name, err)
			}
			for _, migration := range history {
				if migration.Ref.Version > s.version {
					s.version = migration.Ref.Version
				}
				for _, table := range migration.Schema.Tables {
					owners[table.Name] = app.Name
				}
			}
		}
		for _, model := range app.Models {
			owners[model.Table] = app.Name
		}
		sources[app.Name] = s
	}
	for i := range definitions {
		d := &definitions[i]
		for _, ref := range d.References {
			if placements[ref.App] != d.Alias {
				return fmt.Errorf("migration reference %s to %s crosses database aliases", d.Name, ref.App)
			}
		}
		namer := d.NamingStrategy
		if namer == nil {
			namer = schema.NamingStrategy{}
		}
		known := map[string]bool{}
		for _, ref := range d.References {
			known[ref.App] = true
		}
		local := map[string]bool{}
		cache := &sync.Map{}
		parsedModels := make([]*schema.Schema, 0, len(d.Models))
		for _, model := range d.Models {
			parsed, err := schema.Parse(model, cache, namer)
			if err != nil {
				return err
			}
			local[parsed.Table] = true
			parsedModels = append(parsedModels, parsed)
		}
		for _, parsed := range parsedModels {
			for _, relation := range parsed.Relationships.Relations {
				if relation.Field.IgnoreMigration || relation.FieldSchema == nil {
					continue
				}
				table := relation.FieldSchema.Table
				if local[table] {
					continue
				}
				app := owners[table]
				if app == "" {
					return fmt.Errorf("%s.%s: referenced table %s has no installed migration app", parsed.Table, relation.Name, table)
				}
				if placements[app] != d.Alias {
					return fmt.Errorf("relation %s.%s crosses database aliases", parsed.Table, relation.Name)
				}
				if known[app] {
					continue
				}
				s := sources[app]
				if s.directory == "" && s.embedded == nil {
					return fmt.Errorf("%s.%s: app %s has no migration history", parsed.Table, relation.Name, app)
				}
				version := s.version
				if version == 0 {
					version = 1
				}
				d.References = append(d.References, migrations.ReferenceSource{App: app, Version: version, Directory: s.directory, Source: s.embedded, Deferred: s.version == 0})
				known[app] = true
			}
		}
	}
	app, err := migrations.New(migrations.Config{Apps: definitions, Output: out})
	if err != nil {
		return err
	}
	if err := app.BuildCommands["makemigrations"](ctx, normalized); err != nil {
		if strings.Contains(err.Error(), "unregistered model app") {
			return fmt.Errorf("%w (%s)", err, makeMigrationsUsage)
		}
		return err
	}
	return nil
}

func (m Manager) squashMigrations(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 {
		return usage("squashmigrations APP THROUGH [--name NAME | --retire]")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	flags := flag.NewFlagSet("squashmigrations", flag.ContinueOnError)
	flags.SetOutput(out)
	name := flags.String("name", "squashed", "replacement artifact name")
	retire := flags.Bool("retire", false, "retire originals after the connected database has crossed the replacement")
	alias := flags.String("database", "default", "configured PostgreSQL database alias")
	if err := flags.Parse(args[2:]); err != nil {
		return UsageError{err}
	}
	if flags.NArg() != 0 {
		return usage("unexpected squashmigrations arguments")
	}
	var definitions []migrations.Definition
	var writable bool
	if _, ok := m.App.Settings.DatabaseConfigs()[*alias]; !ok {
		return usage("undeclared database alias %q", *alias)
	}
	for _, app := range m.App.InstalledApps() {
		placement := app.DatabaseAlias
		if placement == "" {
			placement = "default"
		}
		if placement != *alias {
			continue
		}
		if app.Migrations == nil && app.MigrationDirectory == "" {
			continue
		}
		d := migrations.Definition{Name: app.Name, Alias: app.DatabaseAlias, Source: app.Migrations}
		if app.Name == args[0] {
			if app.MigrationDirectory == "" {
				return fmt.Errorf("app %s has a read-only migration source; squash in its source checkout", app.Name)
			}
			d.Source = nil
			d.Directory = app.MigrationDirectory
			writable = true
		}
		definitions = append(definitions, d)
	}
	if !writable {
		return usage("app %s has no writable migration directory", args[0])
	}
	catalog, err := migrations.Load(definitions...)
	if err != nil {
		return err
	}
	through, err := catalog.ResolveTarget(args[0], args[1])
	if err != nil || through == 0 {
		return usage("unknown squash target %s:%s", args[0], args[1])
	}
	var path string
	if *retire {
		selected, selectErr := m.databaseFor(*alias)
		if selectErr != nil {
			return selectErr
		}
		sqlDB, dbErr := selected.DB()
		if dbErr != nil {
			return dbErr
		}
		path, err = migrations.Retire(ctx, sqlDB, definitions, args[0], through)
	} else {
		path, err = migrations.Squash(definitions, args[0], through, *name)
	}
	if err != nil {
		return err
	}
	verb := "Created"
	if *retire {
		verb = "Retired originals into"
	}
	_, err = fmt.Fprintln(out, verb, path)
	return err
}

func (m Manager) migrations(ctx context.Context, args []string, out io.Writer) error {
	action := "apply"
	if args[0] == "showmigrations" {
		action = "status"
	} else if args[0] == "sqlmigrate" {
		action = "sql"
	}
	args = args[1:]
	if action == "apply" && len(args) > 0 && isMigrationAction(args[0]) {
		action = args[0]
		args = args[1:]
	}
	var appName, targetName string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		appName = args[0]
		args = args[1:]
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		targetName = args[0]
		args = args[1:]
	}
	if action == "sql" && (appName == "" || targetName == "") {
		return usage("sqlmigrate requires APP MIGRATION")
	}
	if action == "status" && targetName != "" {
		return usage("showmigrations accepts at most one app")
	}
	if appName != "" && action != "apply" && action != "plan" && action != "status" && action != "sql" {
		return usage("unexpected migration app for %s", action)
	}
	switch action {
	case "apply", "status", "plan", "verify", "adopt", "baseline", "recover", "sql":
	default:
		return usage("unknown migration action %q", action)
	}
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.SetOutput(out)
	alias := flags.String("database", "default", "configured PostgreSQL database alias")
	options := migrations.ApplyOptions{Targets: map[string]int64{}}
	var namedTargets = map[string]string{}
	flags.BoolVar(&options.AllowDataLoss, "allow-data-loss", false, "acknowledge rollback can discard data")
	down := flags.Bool("down", false, "preview Down SQL (sqlmigrate only)")
	replacementPreview := flags.Bool("replacement", false, "preview a replacement bundle ending at MIGRATION (sqlmigrate only)")
	flags.Func("target", "APP=VERSION (repeat)", func(value string) error {
		app, version, ok := strings.Cut(value, "=")
		if !ok || app == "" {
			return fmt.Errorf("target must be APP=VERSION")
		}
		if _, ok := namedTargets[app]; ok {
			return fmt.Errorf("duplicate target %s", app)
		}
		namedTargets[app] = version
		return nil
	})
	quiet := flags.Bool("quiet", false, "do not print applied migrations or the summary")
	flags.BoolVar(quiet, "q", false, "shorthand for --quiet")
	reason := flags.String("reason", "", "reviewed baseline reason")
	ref := flags.String("migration", "", "APP:VERSION to recover")
	recovery := flags.String("recovery", "", "retry or complete")
	if err := flags.Parse(args); err != nil {
		return UsageError{err}
	}
	var invalidFlag string
	flags.Visit(func(f *flag.Flag) {
		allowed := map[string]string{"database": "apply status plan verify adopt baseline recover sql", "target": "apply plan", "allow-data-loss": "apply", "down": "sql", "replacement": "sql", "reason": "baseline", "migration": "recover", "recovery": "recover", "quiet": "apply", "q": "apply"}
		if !strings.Contains(" "+allowed[f.Name]+" ", " "+action+" ") {
			invalidFlag = f.Name
		}
	})
	if invalidFlag != "" {
		return usage("--%s does not apply to %s", invalidFlag, action)
	}
	if flags.NArg() != 0 {
		return usage("unexpected migration arguments")
	}
	var definitions []migrations.Definition
	for _, app := range m.App.InstalledApps() {
		placement := app.DatabaseAlias
		if placement == "" {
			placement = "default"
		}
		if app.Migrations != nil && placement == *alias {
			definitions = append(definitions, migrations.Definition{Name: app.Name, Alias: app.DatabaseAlias, Source: app.Migrations})
		}
	}
	if _, ok := m.App.Settings.DatabaseConfigs()[*alias]; !ok {
		return usage("undeclared database alias %q", *alias)
	}
	catalog, err := migrations.Load(definitions...)
	if err != nil {
		return fmt.Errorf("load recorded migrations (handwritten histories require reviewed import metadata): %w", err)
	}
	for app, name := range namedTargets {
		version, err := catalog.ResolveTarget(app, name)
		if err != nil {
			return err
		}
		options.Targets[app] = version
	}
	if appName != "" && (action == "apply" || action == "plan") {
		if len(options.Targets) != 0 {
			return usage("choose APP TARGET or --target APP=TARGET")
		}
		if targetName == "" {
			for _, migration := range catalog.Ordered() {
				if migration.Ref.App == appName {
					options.Targets[appName] = migration.Ref.Version
				}
			}
			if len(options.Targets) == 0 {
				return usage("unknown migration app %s", appName)
			}
		} else {
			version, err := catalog.ResolveTarget(appName, targetName)
			if err != nil {
				return err
			}
			options.Targets[appName] = version
		}
		options.App = appName
	}
	if action == "sql" {
		version, err := catalog.ResolveTarget(appName, targetName)
		if err != nil || version == 0 {
			return usage("unknown SQL migration %s:%s", appName, targetName)
		}
		if *replacementPreview {
			for _, replacement := range catalog.Replacements() {
				if replacement.App != appName || replacement.Through != version {
					continue
				}
				statement := replacement.Up
				if *down {
					for _, member := range replacement.Members {
						for _, migration := range catalog.Ordered() {
							if migration.Ref == member.Ref && migration.Irreversible {
								return fmt.Errorf("replacement %s:%d includes irreversible migration %s", appName, version, member.Ref)
							}
						}
					}
					statement = replacement.Down
				}
				_, err := fmt.Fprintf(out, "-- replacement %s:%d members=%d %s\n%s", appName, version, len(replacement.Members), replacement.Path, statement)
				return err
			}
			return usage("no replacement ending at %s:%d", appName, version)
		}
		for _, migration := range catalog.Ordered() {
			if migration.Ref == (migrations.Ref{App: appName, Version: version}) {
				statement := migration.Up
				if *down {
					if migration.Irreversible {
						return fmt.Errorf("migration %s is irreversible", migration.Ref)
					}
					statement = migration.Down
				}
				for _, replacement := range catalog.Replacements() {
					for _, member := range replacement.Members {
						if member.Ref == migration.Ref {
							if _, err := fmt.Fprintf(out, "-- member of replacement %s:%d (%s); use migrate plan to see when it executes as a bundle\n", replacement.App, replacement.Through, replacement.Path); err != nil {
								return err
							}
						}
					}
				}
				_, err := fmt.Fprint(out, statement)
				return err
			}
		}
	}
	selected, err := m.databaseFor(*alias)
	if err != nil {
		return err
	}
	if err := m.checkDatabase(); err != nil {
		return err
	}
	if selected.Dialector.Name() != "postgres" && selected.Dialector.Name() != "sqlite" {
		return fmt.Errorf("migrations require PostgreSQL or SQLite")
	}
	pool, err := selected.DB()
	if err != nil {
		return err
	}
	runner := migrations.Runner{DB: pool, Catalog: catalog}
	switch action {
	case "apply":
		// River's queue schema is versioned by River; apply it first so app
		// data migrations and later deploy steps can enqueue jobs.
		if *alias == "default" && m.App.UsesJobs() {
			if err := jobs.Migrate(ctx, pool); err != nil {
				return fmt.Errorf("apply job queue schema: %w", err)
			}
		}
		// Plan first so the summary names what Apply ran. Apply replans under
		// the migration lock and reports any failure itself.
		var planned []migrations.Step
		var planErr error
		if !*quiet {
			if options.App != "" {
				planned, planErr = runner.InspectApp(ctx, options.App, options.Targets[options.App])
			} else {
				planned, planErr = runner.Inspect(ctx, options.Targets)
			}
		}
		if err := runner.Apply(ctx, options); err != nil {
			return err
		}
		if *quiet {
			return nil
		}
		return writeApplied(out, planned, planErr)
	case "verify":
		return runner.Verify(ctx)
	case "adopt":
		if selected.Dialector.Name() == "sqlite" {
			return fmt.Errorf("adopt requires PostgreSQL")
		}
		// Newly registered core apps have pending histories, not legacy records.
		// Adopt only recorded prefixes; the subsequent normal apply sees all apps.
		var legacy []migrations.Definition
		for _, definition := range definitions {
			var present bool
			if err := pool.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", "cicadel_"+definition.Name+"_versions").Scan(&present); err != nil {
				return err
			}
			if present {
				legacy = append(legacy, definition)
			}
		}
		if len(legacy) == 0 {
			return fmt.Errorf("no existing Goose histories to adopt; fresh databases use migrate")
		}
		adopted, err := migrations.Load(legacy...)
		if err != nil {
			return err
		}
		return (migrations.Runner{DB: pool, Catalog: adopted}).Adopt(ctx)
	case "baseline":
		return runner.Baseline(ctx, *reason)
	case "recover":
		app, v, ok := strings.Cut(*ref, ":")
		if !ok {
			return usage("recover requires --migration APP:VERSION")
		}
		version, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return err
		}
		return runner.Recover(ctx, migrations.Ref{App: app, Version: version}, *recovery)
	}
	if action == "status" {
		statuses, err := runner.Status(ctx)
		if err != nil {
			return err
		}
		found := appName == ""
		for _, status := range statuses {
			migration := status.Migration
			if appName != "" && migration.Ref.App != appName {
				continue
			}
			found = true
			state := "pending"
			if status.Applied {
				state = "applied"
			}
			var replacementText string
			for _, replacement := range catalog.Replacements() {
				for _, member := range replacement.Members {
					if member.Ref == migration.Ref {
						replacementText = fmt.Sprintf(" replacement=%s:%d", replacement.App, replacement.Through)
					}
				}
			}
			if _, err := fmt.Fprintf(out, "%s %s %s%s\n", migration.Ref.App, migration.Path, state, replacementText); err != nil {
				return err
			}
		}
		if !found {
			return usage("unknown migration app %s", appName)
		}
		return nil
	}
	var steps []migrations.Step
	if options.App != "" {
		steps, err = runner.InspectApp(ctx, options.App, options.Targets[options.App])
	} else {
		steps, err = runner.Inspect(ctx, options.Targets)
	}
	if err != nil {
		return err
	}
	for _, step := range steps {
		if action == "plan" {
			direction := "up"
			if step.Down {
				direction = "down"
			}
			replacementText := ""
			if step.Replacement != nil {
				replacementText = fmt.Sprintf(" replacement=%s members=%d", step.Replacement.Path, len(step.Replacement.Members))
			}
			if _, err := fmt.Fprintf(out, "%s %s%s\n", step.Migration.Ref, direction, replacementText); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeApplied prints one line per migration a successful apply ran and a
// final count, or "No migrations to apply." when the database was current.
func writeApplied(out io.Writer, steps []migrations.Step, planErr error) error {
	if planErr != nil {
		// The plan could not be read beforehand, yet the apply succeeded.
		_, err := fmt.Fprintln(out, "Migrations applied.")
		return err
	}
	if len(steps) == 0 {
		_, err := fmt.Fprintln(out, "No migrations to apply.")
		return err
	}
	applied, reversed := 0, 0
	for _, step := range steps {
		verb := "Applied"
		if step.Down {
			verb = "Rolled back"
			reversed++
		} else {
			applied++
		}
		detail := ""
		if step.Replacement != nil {
			detail = fmt.Sprintf(" (replacement %s, %d members)", step.Replacement.Path, len(step.Replacement.Members))
		}
		if _, err := fmt.Fprintf(out, "%s %s %s%s\n", verb, step.Migration.Ref.App, migrationLabel(step.Migration), detail); err != nil {
			return err
		}
	}
	var parts []string
	if applied > 0 {
		parts = append(parts, fmt.Sprintf("Applied %d migration%s", applied, plural(applied)))
	}
	if reversed > 0 {
		parts = append(parts, fmt.Sprintf("Rolled back %d migration%s", reversed, plural(reversed)))
	}
	_, err := fmt.Fprintln(out, strings.Join(parts, "; ")+".")
	return err
}

// migrationLabel is the recorded file name, such as 00001_initial.sql, or the
// version when a migration has no file.
func migrationLabel(m migrations.Migration) string {
	if m.Path != "" {
		return path.Base(filepath.ToSlash(m.Path))
	}
	return strconv.FormatInt(m.Ref.Version, 10)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func isMigrationAction(value string) bool {
	switch value {
	case "apply", "status", "plan", "verify", "adopt", "baseline", "recover":
		return true
	}
	return false
}
