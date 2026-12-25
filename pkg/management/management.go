// Package management runs project commands from an ordinary manage.go entrypoint.
package management

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/querygen"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/jobs"
	"gorm.io/gorm"
	"io"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
)

type Command = cicadel.Command

// Manager runs management commands for one built application; a project's
// Build function returns it and manage.go calls Run.
//
// Building a Manager does not start the application. Run starts it for the
// commands that need it, such as runserver, worker and app commands, and
// closes it afterwards. Until then App.ServeHTTP answers every request with
// "503 Application is not running": a test that uses App as an http.Handler
// must call App.Start first, or use apptest.FromManager, which also
// registers Close.
type Manager struct {
	// App is the composed application. It is not started; see Manager.
	App *cicadel.Application
	DB  *gorm.DB
	// Databases owns named PostgreSQL pools for alias-aware commands. DB remains
	// the default handle for existing project entrypoints.
	Databases *database.Aliases
	Stdin     io.Reader
	Output    io.Writer
	Stderr    io.Writer
	// Commands are project-owned commands, run by their bare name:
	// Commands{"seed": fn} runs as "manage.go seed". They cannot replace
	// builtins or an installed app's namespaced command. Commands an app
	// declares in cicadel.App.Commands are namespaced instead and run as
	// "manage.go <app>:<command>".
	Commands    map[string]Command
	CommandHelp map[string]string
	// MigrationOptions configures pinned historical references and custom model types.
	MigrationOptions map[string]ModelMigrationOptions
	// Jobs configures the worker command, for example Report for error
	// tracking. Workers, periodic jobs and queues come from installed apps.
	Jobs jobs.Options
	// AfterMigrate runs after a successful migration apply, including rollback.
	// It is the project hook for code that must follow every migrate, such
	// as synchronising permissions. It must be idempotent. For seed rows
	// prefer app Fixtures loaded with "loaddata --if-empty".
	AfterMigrate func(context.Context, *cicadel.Application, *gorm.DB) error
	// AfterMigrateAlias receives the selected alias after a successful apply.
	AfterMigrateAlias func(context.Context, *cicadel.Application, string, *gorm.DB) error
	// DatabaseErr records why the project could not open its database. Set it
	// instead of failing the build when the command is check (see
	// IsCheckCommand): check then runs every non-database check and reports
	// this error as database:connection beside their findings. Every other
	// command that is not offline fails with it.
	DatabaseErr error
}

func (m Manager) databaseFor(alias string) (*gorm.DB, error) {
	if alias == "" {
		alias = "default"
	}
	if m.Databases != nil {
		return m.Databases.For(alias)
	}
	if alias == "default" && m.DB != nil {
		return m.DB, nil
	}
	return nil, fmt.Errorf("database alias %q is not open", alias)
}

var builtins = map[string]bool{"help": true, "check": true, "apps": true, "routes": true, "describe": true, "runserver": true, "migrate": true, "showmigrations": true, "sqlmigrate": true, "makemigrations": true, "squashmigrations": true, "generatequeries": true, "collectstatic": true, "findstatic": true, "worker": true, "dumpdata": true, "loaddata": true, "dbshell": true, "inspectdb": true, "models": true}

// IsOfflineCommand identifies standard commands that must run before opening
// PostgreSQL. Custom hosts also check Application.IsBuildCommand for app commands.
func IsOfflineCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		return true
	}
	switch args[0] {
	case "squashmigrations":
		for _, arg := range args[1:] {
			if arg == "--retire" {
				return false
			}
		}
		return true
	case "openapi", "makemigrations", "generatequeries", "collectstatic", "findstatic", "help", "--help", "-h", "apps", "dbshell", "sqlmigrate":
		return true
	case "models":
		return !hasLiveFlag(args[1:])
	case "check", "routes", "describe":
		// --skip-db runs checks or introspection without connecting to PostgreSQL.
		return hasFlag(args[1:], "skip-db")
	}
	return false
}

// IsIntrospectionCommand reports whether args run a read-only project
// introspection command (routes or describe). Like IsCheckCommand, a project
// build can fall back to an offline application with DatabaseErr recorded when
// PostgreSQL cannot be opened.
func IsIntrospectionCommand(args []string) bool {
	return len(args) > 0 && (args[0] == "routes" || args[0] == "describe")
}

// IsOfflineSettingsCommand reports whether args run an offline schema or
// introspection command that does not serve HTTP traffic and therefore may
// load settings via settings.LoadOffline (allowing a fresh project without
// .env to run makemigrations, sqlmigrate, models, apps, routes, describe,
// findstatic, openapi, and check --skip-db). Online runtime commands and
// deployment checks (runserver, worker, migrate, check --deploy) return false
// so production HTTP guards remain strictly fail-closed.
func IsOfflineSettingsCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "check" && hasFlag(args[1:], "deploy") {
		return false
	}
	return IsOfflineCommand(args) || IsIntrospectionCommand(args)
}

// IsCheckCommand reports whether args run the check command. A project build
// uses it to keep going when PostgreSQL cannot be opened: it builds the
// application without a database and records the failure in
// Manager.DatabaseErr, so check still reports every non-database finding.
func IsCheckCommand(args []string) bool { return len(args) > 0 && args[0] == "check" }

// hasFlag reports a boolean flag given as -name, --name or either with =true.
func hasFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "-"+name || arg == "--"+name || arg == "-"+name+"=true" || arg == "--"+name+"=true" {
			return true
		}
	}
	return false
}

// IsDatabaseOnlyCommand identifies commands that need PostgreSQL without
// starting runtime web/session/account services (so they work on empty or
// legacy databases before migrations have been applied).
func IsDatabaseOnlyCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "migrate", "showmigrations", "inspectdb", "squashmigrations":
		return true
	case "models":
		return hasLiveFlag(args[1:])
	}
	return false
}

func (m Manager) validate() error {
	if m.App == nil {
		return fmt.Errorf("application is required")
	}
	for name, command := range m.Commands {
		if command == nil || !commandName.MatchString(name) {
			return fmt.Errorf("invalid project command %q", name)
		}
		if builtins[name] {
			return fmt.Errorf("project command %q conflicts with builtin", name)
		}
		if _, exists := m.App.Command(name); exists {
			return fmt.Errorf("project command %q conflicts with installed app", name)
		}
	}
	for name := range m.CommandHelp {
		if m.Commands[name] == nil {
			return fmt.Errorf("help for unknown project command %q", name)
		}
	}
	return nil
}

// unknownCommand names commands the caller probably meant. App commands are
// registered as <app>:<command>, so a bare command name suggests every
// installed app command with that local name; otherwise close spellings of
// any command are suggested.
func (m Manager) unknownCommand(name string) error {
	names := m.CommandNames()
	var matches []string
	for _, candidate := range names {
		if _, local, namespaced := strings.Cut(candidate, ":"); namespaced && local == name {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 0 {
		// Compare against whole names and app command local names, allowing
		// about one typo per four characters.
		limit := max(1, len(name)/4)
		best := limit + 1
		for _, candidate := range names {
			distance := editDistance(name, candidate)
			if _, local, namespaced := strings.Cut(candidate, ":"); namespaced {
				distance = min(distance, editDistance(name, local))
			}
			switch {
			case distance < best:
				best, matches = distance, []string{candidate}
			case distance == best && distance <= limit:
				matches = append(matches, candidate)
			}
		}
		if best > limit {
			matches = nil
		}
	}
	switch len(matches) {
	case 0:
		return usage("unknown management command %q; run \"manage.go help\" to list commands", name)
	case 1:
		return usage("unknown management command %q (did you mean %q?)", name, matches[0])
	}
	quoted := make([]string, len(matches))
	for i, match := range matches {
		quoted[i] = strconv.Quote(match)
	}
	return usage("unknown management command %q (did you mean one of %s?)", name, strings.Join(quoted, ", "))
}

// editDistance is the Levenshtein distance between two command names.
func editDistance(a, b string) int {
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		current := make([]int, len(b)+1)
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous = current
	}
	return previous[len(b)]
}

// CommandNames lists the complete registry in deterministic order.
func (m Manager) CommandNames() []string {
	names := make([]string, 0, len(builtins)+len(m.Commands))
	for name := range builtins {
		names = append(names, name)
	}
	for name := range m.Commands {
		names = append(names, name)
	}
	names = append(names, m.App.CommandNames()...)
	sort.Strings(names)
	return names
}
func (m Manager) Run(ctx context.Context, args []string) error {
	if e := m.validate(); e != nil {
		return e
	}
	if len(args) == 0 {
		return usage("usage: manage.go help|check|apps|routes|describe|runserver|worker|migrate|showmigrations|<app:command>")
	}
	output := m.Output
	if output == nil {
		output = io.Discard
	}
	// Commands, including project commands, emit events and use signing and
	// static helpers exactly as requests do.
	ctx = m.App.Context(ctx)
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		if len(args) > 2 {
			return usage("help takes at most one command name")
		}
		name := ""
		if len(args) == 2 {
			name = args[1]
		}
		return m.help(output, name)
	}
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		return m.help(output, args[0])
	}
	if m.DatabaseErr != nil && args[0] != "check" && !IsIntrospectionCommand(args) && !IsOfflineCommand(args) {
		return fmt.Errorf("database unavailable: %w", m.DatabaseErr)
	}
	if args[0] == "generatequeries" {
		app := querygen.New(querygen.Config{Apps: m.App.InstalledApps(), OutputDirectory: "query"})
		return app.BuildCommands["generate"](ctx, args[1:])
	}
	if args[0] == "collectstatic" {
		return m.collectStatic(ctx, args[1:], output)
	}
	if args[0] == "findstatic" {
		return m.findStatic(ctx, args[1:], output)
	}
	if args[0] == "makemigrations" {
		return m.makeMigrations(ctx, args[1:], output)
	}
	if args[0] == "squashmigrations" {
		return m.squashMigrations(ctx, args[1:], output)
	}
	if args[0] == "migrate" || args[0] == "showmigrations" || args[0] == "sqlmigrate" {
		if err := m.migrations(ctx, args, output); err != nil {
			return err
		}
		if args[0] == "migrate" && m.AfterMigrate != nil && (len(args) == 1 || !isMigrationAction(args[1]) || args[1] == "apply") {
			alias := migrationAlias(args)
			if alias == "default" {
				if err := m.AfterMigrate(ctx, m.App, m.DB); err != nil {
					return err
				}
			}
		}
		if args[0] == "migrate" && m.AfterMigrateAlias != nil && (len(args) == 1 || !isMigrationAction(args[1]) || args[1] == "apply") {
			alias := migrationAlias(args)
			db, err := m.databaseFor(alias)
			if err != nil {
				return err
			}
			return m.AfterMigrateAlias(ctx, m.App, alias, db)
		}
		return nil
	}
	if args[0] == "dumpdata" {
		return m.dumpData(ctx, args[1:], output)
	}
	if args[0] == "loaddata" {
		return m.loadData(ctx, args[1:], output)
	}
	if args[0] == "dbshell" {
		return m.dbShell(ctx, args[1:], output)
	}
	if args[0] == "inspectdb" {
		return m.inspectDB(ctx, args[1:], output)
	}
	if args[0] == "models" {
		return m.inspectModels(ctx, args[1:], output)
	}
	if args[0] == "check" {
		return m.check(ctx, args[1:], output)
	}
	if args[0] == "apps" {
		return m.apps(ctx, args[1:], output)
	}
	if args[0] == "routes" {
		return m.routes(ctx, args[1:], output)
	}
	if args[0] == "describe" {
		return m.describe(ctx, args[1:], output)
	}
	command, custom := m.Commands[args[0]]
	if !custom {
		command, custom = m.App.Command(args[0])
	}
	if custom {
		if args[0] == "openapi" {
			return command(ctx, args[1:])
		}
		if m.App.IsBuildCommand(args[0]) {
			return command(ctx, args[1:])
		}
		return m.runCommand(ctx, command, args[1:])
	}
	if args[0] == "runserver" {
		return m.runserver(ctx, args[1:], output)
	}
	if !builtins[args[0]] {
		return m.unknownCommand(args[0])
	}
	if len(args) > 1 {
		return usage("unexpected arguments")
	}
	switch args[0] {
	case "worker":
		if m.DB == nil {
			return fmt.Errorf("this command requires a database")
		}
		return m.runCommand(ctx, m.worker, nil)
	}
	return nil
}

func (m Manager) runserver(ctx context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("runserver", flag.ContinueOnError)
	flags.SetOutput(output)
	addr := flags.String("addr", "", "listen address in host:port form")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return m.help(output, "runserver")
		}
		return UsageError{err}
	}
	if flags.NArg() > 1 {
		return usage("runserver accepts at most one positional [addr] argument")
	}
	if *addr != "" && flags.NArg() == 1 {
		return usage("specify listen address either as positional [addr] or with --addr, not both")
	}
	listenAddr := *addr
	if listenAddr == "" && flags.NArg() == 1 {
		listenAddr = flags.Arg(0)
	}
	if listenAddr != "" {
		if _, _, err := net.SplitHostPort(listenAddr); err != nil {
			return usage("invalid runserver address %q: must be host:port", listenAddr)
		}
		prev := m.App.Settings.Address
		m.App.Settings.Address = listenAddr
		defer func() { m.App.Settings.Address = prev }()
	}
	if e := m.checkDatabase(); e != nil {
		return e
	}
	return m.App.Run(ctx)
}

func migrationAlias(args []string) string {
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--database="); ok {
			return value
		}
		if arg == "--database" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return "default"
}

// worker runs every installed app's River workers until ctx is cancelled.
func (m Manager) worker(ctx context.Context, _ []string) error {
	options := m.Jobs
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	config, err := m.App.WorkerConfig(options)
	if err != nil {
		return err
	}
	options.Logger.InfoContext(ctx, "working jobs", "queues", len(config.Queues), "periodic", len(config.PeriodicJobs))
	return jobs.Run(ctx, m.App.Settings.DatabaseURL, config)
}
func writeAppLine(output io.Writer, app cicadel.App) error {
	if app.Manifest == nil {
		_, e := fmt.Fprintf(output, "%s (local)\n", app.Name)
		return e
	}
	manifest := app.Manifest
	_, e := fmt.Fprintf(output, "%s %s %s api=%d\n", app.Name, manifest.Module, manifest.Version, manifest.API)
	return e
}
func (m Manager) checkDatabase() error {
	provider := ""
	if m.DB != nil {
		provider = m.DB.Dialector.Name()
	}
	return m.App.CheckDatabase(provider)
}
func (m Manager) runCommand(ctx context.Context, command Command, args []string) (result error) {
	if e := m.checkDatabase(); e != nil {
		return e
	}
	hasHooks := false
	for _, app := range m.App.InstalledApps() {
		if app.Start != nil || app.Manifest != nil {
			hasHooks = true
			break
		}
	}
	if !hasHooks {
		if e := m.App.Check(ctx); e != nil {
			return e
		}
		return command(ctx, args)
	}
	if e := m.App.Start(ctx); e != nil {
		return e
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), m.App.Settings.ShutdownTimeout)
		defer cancel()
		result = errors.Join(result, m.App.Close(closeCtx))
	}()
	return command(ctx, args)
}
