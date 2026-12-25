package cicadel

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"gorm.io/gorm/schema"
)

// AppAPIVersion versions the installable-app contract, independently of framework releases.
// It is experimental: changing this number requires an explicit package upgrade.
const AppAPIVersion = 1

// VersionRange is a half-open semantic version interval [Min, Before).
// Both bounds are required. This is a compatibility check, not a dependency resolver.
type VersionRange struct{ Min, Before string }
type Requirement struct {
	Name    string
	Version VersionRange
}

// Manifest describes a distributable app. Version is its declared release version;
// Go modules remain authoritative for the code actually selected by the build.
type Manifest struct {
	Module   string
	Version  string
	API      int
	Requires []Requirement
	// Nonempty Providers means this app requires a database. List only
	// providers verified by the app, such as postgres and sqlite.
	Providers []string
}

// Command is a management command. Declared in App.Commands it runs as
// "manage.go <app>:<command>"; declared in management.Manager.Commands it
// runs by its bare name.
type Command func(context.Context, []string) error
type Check func(context.Context) error
type Cleanup func(context.Context) error

// Startup acquires per-application resources. Return cleanup even with an error
// if partial initialization acquired resources. Constructors must not start work.
// It runs before requests, the worker and every management command except
// migrate, showmigrations, check and the offline commands, so it must not
// assume a migrated schema: do not read or write application tables in it.
type Startup func(context.Context) (Cleanup, error)

var appLabel = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
var contributionLabel = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func validVersion(v string) bool {
	c := semver.Canonical(v)
	return c != "" && (v == c || strings.HasPrefix(v, c+"+"))
}
func (v VersionRange) validate() error {
	if !validVersion(v.Min) || !validVersion(v.Before) || semver.Compare(v.Min, v.Before) >= 0 {
		return fmt.Errorf("version range requires valid Min < Before")
	}
	return nil
}
func (v VersionRange) contains(version string) bool {
	return semver.Compare(version, v.Min) >= 0 && semver.Compare(version, v.Before) < 0
}

func validateApps(apps []App) error {
	if _, err := ModelRegistry(apps); err != nil {
		return err
	}
	byName := map[string]App{}
	for _, a := range apps {
		if !appLabel.MatchString(a.Name) {
			return fmt.Errorf("app %q: name must be a lowercase identifier of at most 40 characters", a.Name)
		}
		if _, exists := byName[a.Name]; exists {
			return fmt.Errorf("duplicate app %q", a.Name)
		}
		byName[a.Name] = a
		for name, command := range a.BuildCommands {
			if !contributionLabel.MatchString(name) || command == nil {
				return fmt.Errorf("app %s: invalid build command %q", a.Name, name)
			}
			if _, exists := a.Commands[name]; exists {
				return fmt.Errorf("app %s: duplicate runtime/build command %q", a.Name, name)
			}
		}
		for name, command := range a.Commands {
			if !contributionLabel.MatchString(name) || command == nil {
				return fmt.Errorf("app %s: invalid command %q", a.Name, name)
			}
		}
		for name, check := range a.Checks {
			if !contributionLabel.MatchString(name) || check == nil {
				return fmt.Errorf("app %s: invalid check %q", a.Name, name)
			}
		}
		for name, check := range a.SystemChecks {
			if !contributionLabel.MatchString(name) || check.Run == nil {
				return fmt.Errorf("app %s: invalid system check %q", a.Name, name)
			}
			if _, exists := a.Checks[name]; exists {
				return fmt.Errorf("app %s: duplicate check %q", a.Name, name)
			}
			if name == "settings" && a.Settings != nil {
				// Package-settings diagnostics use <app>:settings:invalid.
				return fmt.Errorf("app %s: system check name %q is reserved for package settings", a.Name, name)
			}
		}
		for name := range a.CommandHelp {
			if a.Commands[name] == nil && a.BuildCommands[name] == nil {
				return fmt.Errorf("app %s: help for unknown command %q", a.Name, name)
			}
		}
		for _, route := range a.Routes {
			if route.Handler == nil {
				return fmt.Errorf("app %s: route %q has no handler", a.Name, route.Name)
			}
		}
		if e := a.Jobs.Validate(); e != nil {
			return fmt.Errorf("app %s jobs: %w", a.Name, e)
		}
		for _, middleware := range a.Middleware {
			if middleware == nil {
				return fmt.Errorf("app %s: nil middleware", a.Name)
			}
		}
		if a.Manifest == nil {
			continue
		}
		m := a.Manifest
		if e := module.CheckPath(m.Module); e != nil {
			return fmt.Errorf("app %s: invalid module path: %w", a.Name, e)
		}
		if !validVersion(m.Version) {
			return fmt.Errorf("app %s: invalid release version %q", a.Name, m.Version)
		}
		if m.API != AppAPIVersion {
			return fmt.Errorf("app %s requires app API %d; framework provides %d", a.Name, m.API, AppAPIVersion)
		}
		providers := map[string]bool{}
		for _, provider := range m.Providers {
			if !contributionLabel.MatchString(provider) || providers[provider] {
				return fmt.Errorf("app %s: invalid or duplicate database provider %q", a.Name, provider)
			}
			providers[provider] = true
		}
		if a.Migrations != nil && len(m.Providers) == 0 {
			return fmt.Errorf("app %s: migrations require declared database providers", a.Name)
		}
		for _, route := range a.Routes {
			if !strings.HasPrefix(route.Name, a.Name+":") || len(route.Name) == len(a.Name)+1 {
				return fmt.Errorf("app %s: route %q must use its own namespace", a.Name, route.Name)
			}
		}
	}
	for _, a := range apps {
		for _, r := range a.Routes {
			namespace, _, qualified := strings.Cut(r.Name, ":")
			if qualified && namespace != a.Name {
				if _, owned := byName[namespace]; owned {
					return fmt.Errorf("app %s: route %q uses namespace owned by %s", a.Name, r.Name, namespace)
				}
			}
		}
		if a.Manifest == nil {
			continue
		}
		seen := map[string]bool{}
		for _, requirement := range a.Manifest.Requires {
			if seen[requirement.Name] {
				return fmt.Errorf("app %s: duplicate requirement %s", a.Name, requirement.Name)
			}
			seen[requirement.Name] = true
			if e := requirement.Version.validate(); e != nil {
				return fmt.Errorf("app %s dependency %s: %w", a.Name, requirement.Name, e)
			}
			dependency, ok := byName[requirement.Name]
			if !ok {
				return fmt.Errorf("app %s: missing dependency %s", a.Name, requirement.Name)
			}
			if dependency.Manifest == nil {
				return fmt.Errorf("app %s: dependency %s has no version manifest", a.Name, requirement.Name)
			}
			if !requirement.Version.contains(dependency.Manifest.Version) {
				return fmt.Errorf("app %s requires %s >=%s <%s; installed %s", a.Name, requirement.Name, requirement.Version.Min, requirement.Version.Before, dependency.Manifest.Version)
			}
		}
	}
	return nil
}

// cloneApps freezes descriptor containers. Function closures and fs.FS values must
// remain safe for their documented lifecycle; they cannot be deep-copied by Go.
func cloneApps(apps []App) []App {
	out := make([]App, len(apps))
	for i, a := range apps {
		a.Models = slices.Clone(a.Models)
		a.Permissions = slices.Clone(a.Permissions)
		a.Components = slices.Clone(a.Components)
		a.RenderHelpers = slices.Clone(a.RenderHelpers)
		a.ComponentAssets = slices.Clone(a.ComponentAssets)
		a.ComponentOverrides = slices.Clone(a.ComponentOverrides)
		a.DependsOn = slices.Clone(a.DependsOn)
		a.Routes = slices.Clone(a.Routes)
		a.Middleware = slices.Clone(a.Middleware)
		a.Events = slices.Clone(a.Events)
		a.Subscriptions = slices.Clone(a.Subscriptions)
		commands := map[string]Command{}
		for k, v := range a.Commands {
			commands[k] = v
		}
		a.Commands = commands
		buildCommands := map[string]Command{}
		for k, v := range a.BuildCommands {
			buildCommands[k] = v
		}
		a.BuildCommands = buildCommands
		checks := map[string]Check{}
		for k, v := range a.Checks {
			checks[k] = v
		}
		a.Checks = checks
		systemChecks := map[string]SystemCheck{}
		for k, v := range a.SystemChecks {
			systemChecks[k] = v
		}
		a.SystemChecks = systemChecks
		help := map[string]string{}
		for k, v := range a.CommandHelp {
			help[k] = v
		}
		a.CommandHelp = help
		if a.Jobs != nil {
			j := *a.Jobs
			j.Periodic = slices.Clone(j.Periodic)
			queues := make(map[string]int, len(j.Queues))
			for k, v := range j.Queues {
				queues[k] = v
			}
			j.Queues = queues
			a.Jobs = &j
		}
		if a.Manifest != nil {
			m := *a.Manifest
			m.Requires = slices.Clone(m.Requires)
			m.Providers = slices.Clone(m.Providers)
			a.Manifest = &m
		}
		out[i] = a
	}
	return out
}

// InstalledApps returns copies of descriptors in dependency order.
func (a *Application) InstalledApps() []App { return cloneApps(a.installed) }
func (a *Application) Command(name string) (Command, bool) {
	command, ok := a.commands[name]
	return command, ok
}
func (a *Application) CommandNames() []string {
	names := make([]string, 0, len(a.commands))
	for name := range a.commands {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Resources exposes an app-owned filesystem. No implicit overrides or static URL
// are created; the caller chooses the renderer and which files to serve.
func (a *Application) Resources(name string) (fs.FS, bool) {
	for _, app := range a.installed {
		if app.Name == name && app.Resources != nil {
			return app.Resources, true
		}
	}
	return nil, false
}

// Check runs configuration checks without starting services or changing schemas.
func (a *Application) Check(ctx context.Context) error {
	messages, err := a.SystemChecks(ctx, false)
	for _, message := range messages {
		if message.Severity == Error {
			if message.cause != nil {
				err = errors.Join(err, fmt.Errorf("check %s: %w", message.ID, message.cause))
			} else {
				err = errors.Join(err, fmt.Errorf("check %s: %s", message.ID, message.Message))
			}
		}
	}
	return err
}

// CheckDatabase is called before any package migrations are applied. An empty
// provider represents an application with no database configured.
func (a *Application) CheckDatabase(provider string) error {
	for _, app := range a.installed {
		if app.Manifest == nil || len(app.Manifest.Providers) == 0 {
			continue
		}
		if !slices.Contains(app.Manifest.Providers, provider) {
			return fmt.Errorf("app %s requires one of database providers %v; configured %q", app.Name, app.Manifest.Providers, provider)
		}
	}
	return nil
}

// IsBuildCommand reports offline tooling that must not start runtime services.
func (a *Application) IsBuildCommand(name string) bool { return a.buildCommands[name] }

// ComponentRegistry validates exported component contracts without runtime startup.
// Resolve its typed definitions and pass them explicitly into route constructors.
func ComponentRegistry(apps []App) (*ui.Registry, error) {
	var libraries []ui.Library
	var overrides []ui.Export
	for _, app := range apps {
		for _, name := range app.ComponentAssets {
			if app.Static == nil {
				return nil, fmt.Errorf("component asset %s:%s: missing static filesystem", app.Name, name)
			}
			info, err := fs.Stat(app.Static, name)
			if err != nil {
				return nil, fmt.Errorf("component asset %s:%s: %w", app.Name, name, err)
			}
			if info.IsDir() {
				return nil, fmt.Errorf("component asset %s:%s is a directory", app.Name, name)
			}
		}
		libraries = append(libraries, ui.Library{Namespace: app.Name, Components: app.Components})
		if len(app.ComponentOverrides) > 0 && (app.Name != "project" || app.Manifest != nil) {
			return nil, fmt.Errorf("component overrides belong to the local project app")
		}
		overrides = append(overrides, app.ComponentOverrides...)
	}
	return ui.NewRegistry(libraries, overrides)
}

// Model declares an app-owned runtime Go model and its explicit PostgreSQL table.
// Table is a single unqualified SQL identifier. No naming strategy is inferred.
// Type is a named struct type, never a mutable model instance or a factory.
// This metadata does not describe historical schema state or invoke AutoMigrate.
type Model struct {
	Name  string
	Table string
	Type  reflect.Type
}

// Permission declares a custom action for an app-owned model. The accounts
// package records it as an exact model.action permission after migrations.
type Permission struct{ Model, Action string }

func (p Permission) Name() string { return p.Model + "." + p.Action }

// ModelOf constructs metadata without running constructors or model methods.
// Invalid type arguments are rejected when the registry is validated.
func ModelOf[T any](name, table string) Model {
	return Model{Name: name, Table: table, Type: reflect.TypeFor[T]()}
}

// RegisteredModel preserves the namespace owning a model declaration.
type RegisteredModel struct {
	App string
	Model
}

// ModelRegistry validates exclusive ownership of names, tables and Go types.
// Results follow app/declaration order and are detached from input slices.
// It is safe to use offline; it neither connects to a database nor calls GORM.
func ModelRegistry(apps []App) ([]RegisteredModel, error) {
	var result []RegisteredModel
	names := map[string]bool{}
	tables := map[string]string{}
	types := map[reflect.Type]string{}
	for _, app := range apps {
		for _, model := range app.Models {
			key := app.Name + ":" + model.Name
			if !appLabel.MatchString(app.Name) || !contributionLabel.MatchString(model.Name) {
				return nil, fmt.Errorf("model %q: invalid app or model name", key)
			}
			if names[key] {
				return nil, fmt.Errorf("duplicate model %s", key)
			}
			names[key] = true
			if model.Type == nil || model.Type.Kind() != reflect.Struct || model.Type.Name() == "" || model.Type.PkgPath() == "" {
				return nil, fmt.Errorf("model %s: type must be a named Go struct", key)
			}
			if len(model.Table) == 0 || len(model.Table) > 63 {
				return nil, fmt.Errorf("model %s: table must be an unqualified PostgreSQL identifier of at most 63 bytes", key)
			}
			for i, c := range model.Table {
				if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && c >= '0' && c <= '9') {
					return nil, fmt.Errorf("model %s: invalid table %q", key, model.Table)
				}
			}
			if owner, ok := tables[model.Table]; ok {
				return nil, fmt.Errorf("model %s: table %s already owned by %s", key, model.Table, owner)
			}
			if owner, ok := types[model.Type]; ok {
				return nil, fmt.Errorf("model %s: Go type already owned by %s", key, owner)
			}
			tables[model.Table], types[model.Type] = key, key
			result = append(result, RegisteredModel{App: app.Name, Model: model})
		}
	}
	return slices.Clip(result), nil
}

// Models returns the validated runtime model catalog in dependency order.
func (a *Application) Models() []RegisteredModel {
	models, _ := ModelRegistry(a.installed)
	return models
}

// resolvePackageSettings rejects colliding environment keys, then resolves
// each app's settings in dependency order. Invalid values are kept for check
// and Start to report; declaration errors fail construction.
func resolvePackageSettings(apps []App, lookup func(string) (string, bool)) error {
	owners := map[string]string{}
	for _, key := range settings.CoreKeys() {
		owners[key] = "project settings"
	}
	for _, app := range apps {
		if app.Settings == nil {
			continue
		}
		if _, reserved := app.SystemChecks["settings"]; reserved {
			return fmt.Errorf("app %s: system check name %q is reserved for package settings", app.Name, "settings")
		}
		fields, err := app.Settings.PackageFields(app.Name)
		if err != nil {
			return err
		}
		for _, field := range fields {
			if owner, taken := owners[field.Key]; taken {
				return fmt.Errorf("app %s setting %s: environment key %s is already used by %s", app.Name, field.Name, field.Key, owner)
			}
			owners[field.Key] = "app " + app.Name
		}
	}
	for _, app := range apps {
		if app.Settings != nil {
			// Invalid values are reported by SystemChecks and block Start;
			// reusing one instance under another app name fails here.
			if err := app.Settings.ResolvePackage(app.Name, lookup); err != nil && err != app.Settings.PackageErr() {
				return err
			}
		}
	}
	return nil
}

// AppSettings describes one installed app's package settings.
type AppSettings struct {
	App    string           `json:"app"`
	Fields []settings.Field `json:"fields"`
}

// PackageSettings describes installed apps' settings in dependency order.
// Secret values are redacted.
func (a *Application) PackageSettings() []AppSettings {
	var out []AppSettings
	for _, app := range a.installed {
		if app.Settings == nil {
			continue
		}
		fields, err := app.Settings.PackageFields(app.Name)
		if err != nil {
			continue // New rejected invalid declarations.
		}
		out = append(out, AppSettings{App: app.Name, Fields: fields})
	}
	return out
}

// validateDatabasePlacement rejects ambiguous table ownership and relations
// whose two tables cannot share one PostgreSQL connection.
func validateDatabasePlacement(s settings.Settings, apps []App) error {
	configured := s.DatabaseConfigs()
	owners := make(map[string]string)
	for _, app := range apps {
		alias := app.DatabaseAlias
		if alias == "" {
			alias = "default"
		}
		if _, ok := configured[alias]; !ok {
			return fmt.Errorf("app %s uses undeclared database alias %q", app.Name, alias)
		}
		for _, model := range app.Models {
			if prior, ok := owners[model.Table]; ok && prior != alias {
				return fmt.Errorf("model table %s is routed to both %s and %s", model.Table, prior, alias)
			}
			owners[model.Table] = alias
		}
	}
	for _, app := range apps {
		alias := app.DatabaseAlias
		if alias == "" {
			alias = "default"
		}
		for _, model := range app.Models {
			parsed, err := schema.Parse(reflect.New(model.Type).Interface(), &sync.Map{}, schema.NamingStrategy{})
			if err != nil {
				return fmt.Errorf("parse model %s.%s: %w", app.Name, model.Name, err)
			}
			for _, relation := range parsed.Relationships.Relations {
				if relation.FieldSchema == nil {
					continue
				}
				target := relation.FieldSchema.Table
				if other, ok := owners[target]; ok && other != alias {
					return fmt.Errorf("relation %s.%s crosses database aliases %s and %s", model.Table, relation.Name, alias, other)
				}
				if relation.JoinTable != nil {
					if other, ok := owners[relation.JoinTable.Table]; ok && other != alias {
						return fmt.Errorf("many-to-many relation %s.%s crosses database aliases", model.Table, relation.Name)
					}
				}
			}
		}
	}
	return nil
}
