package management

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/inspectdb"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"golang.org/x/mod/modfile"
)

// AppReport summarizes one installed app without exposing secret setting values.
type AppReport struct {
	Name            string           `json:"name"`
	Local           bool             `json:"local"`
	Module          string           `json:"module,omitempty"`
	Version         string           `json:"version,omitempty"`
	API             int              `json:"api,omitempty"`
	DatabaseAlias   string           `json:"database_alias,omitempty"`
	DependsOn       []string         `json:"depends_on,omitempty"`
	Settings        []settings.Field `json:"settings,omitempty"`
	Events          []string         `json:"events,omitempty"`
	Subscriptions   []string         `json:"subscriptions,omitempty"`
	Models          []string         `json:"models,omitempty"`
	HasMigrations   bool             `json:"has_migrations,omitempty"`
	HasMigrationDir bool             `json:"has_migration_dir,omitempty"`
	RouteCount      int              `json:"route_count"`
	Commands        []string         `json:"commands,omitempty"`
}

// RouteReport describes one registered HTTP route and its owning app.
type RouteReport struct {
	Method           string            `json:"method"`
	Path             string            `json:"path"`
	Name             string            `json:"name"`
	App              string            `json:"app"`
	Parameters       []urls.RouteParam `json:"parameters,omitempty"`
	LoginNotRequired bool              `json:"login_not_required,omitempty"`
	Workflow         *workflows.Spec   `json:"workflow,omitempty"`
}

// AppMigrationStatus describes recorded and optional live migration state for one app.
type AppMigrationStatus struct {
	App               string   `json:"app"`
	Alias             string   `json:"alias"`
	Recorded          int      `json:"recorded"`
	Applied           *int     `json:"applied,omitempty"`
	Pending           *int     `json:"pending,omitempty"`
	Head              int64    `json:"head,omitempty"`
	PendingMigrations []string `json:"pending_migrations,omitempty"`
	Error             string   `json:"error,omitempty"`
}

// MigrationSummary summarizes migration status across all migration-enabled apps.
type MigrationSummary struct {
	Mode              string               `json:"mode"`
	DatabaseAvailable bool                 `json:"database_available"`
	DatabaseError     string               `json:"database_error,omitempty"`
	Apps              []AppMigrationStatus `json:"apps"`
}

// APISummary describes API routes detected on the application router.
type APISummary struct {
	Prefixes    []string      `json:"prefixes,omitempty"`
	OpenAPIPath string        `json:"openapi_path,omitempty"`
	DocsPath    string        `json:"docs_path,omitempty"`
	Routes      []RouteReport `json:"routes"`
}

// SettingsSummary describes non-secret core configuration and redacted package settings.
type SettingsSummary struct {
	Debug               bool                  `json:"debug"`
	Address             string                `json:"address"`
	StaticURL           string                `json:"static_url"`
	AllowedHosts        []string              `json:"allowed_hosts,omitempty"`
	DatabaseAliases     []string              `json:"database_aliases"`
	SecretKeyConfigured bool                  `json:"secret_key_configured"`
	CacheConfigured     bool                  `json:"cache_configured"`
	PackageSettings     []cicadel.AppSettings `json:"package_settings,omitempty"`
}

// ProjectManifest is the compact, secret-redacted project snapshot emitted by describe --json.
type ProjectManifest struct {
	Module         string                  `json:"module,omitempty"`
	CicadelVersion string                  `json:"cicadel_version"`
	Apps           []AppReport             `json:"apps"`
	Routes         []RouteReport           `json:"routes"`
	Models         []inspectdb.ModelReport `json:"models"`
	Migrations     MigrationSummary        `json:"migrations"`
	API            *APISummary             `json:"api,omitempty"`
	Settings       SettingsSummary         `json:"settings"`
	Commands       []string                `json:"commands"`
}

func (m Manager) apps(_ context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("apps", flag.ContinueOnError)
	flags.SetOutput(output)
	jsonOutput := flags.Bool("json", false, "emit structured JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if flags.NArg() != 0 {
		return usage("apps takes no positional arguments")
	}
	if *jsonOutput {
		reports := m.collectApps()
		enc := json.NewEncoder(output)
		enc.SetIndent("", "  ")
		return enc.Encode(reports)
	}
	described := map[string][]settings.Field{}
	for _, d := range m.App.PackageSettings() {
		described[d.App] = d.Fields
	}
	for _, app := range m.App.InstalledApps() {
		if e := writeAppLine(output, app); e != nil {
			return e
		}
		// Settings lines show keys and redacted values, never secrets.
		for _, field := range described[app.Name] {
			source := field.Source
			if source == "conventional" {
				source += " " + field.Env
			}
			if _, e := fmt.Fprintf(output, "  %s=%q (%s)\n", field.Key, field.Value, source); e != nil {
				return e
			}
		}
		for _, event := range app.Events {
			if _, e := fmt.Fprintf(output, "  emits %s\n", event.Name()); e != nil {
				return e
			}
		}
		for _, subscription := range app.Subscriptions {
			if _, e := fmt.Fprintf(output, "  handles %s\n", subscription.Event().Name()); e != nil {
				return e
			}
		}
	}
	return nil
}

func (m Manager) collectApps() []AppReport {
	described := map[string][]settings.Field{}
	for _, d := range m.App.PackageSettings() {
		described[d.App] = d.Fields
	}
	installed := m.App.InstalledApps()
	reports := make([]AppReport, 0, len(installed))
	for _, app := range installed {
		rep := AppReport{
			Name:            app.Name,
			Local:           app.Manifest == nil,
			DatabaseAlias:   app.DatabaseAlias,
			DependsOn:       append([]string(nil), app.DependsOn...),
			Settings:        append([]settings.Field(nil), described[app.Name]...),
			HasMigrations:   app.Migrations != nil || app.MigrationDirectory != "",
			HasMigrationDir: app.MigrationDirectory != "",
		}
		if app.Manifest != nil {
			rep.Module = app.Manifest.Module
			rep.Version = app.Manifest.Version
			rep.API = app.Manifest.API
		}
		for _, event := range app.Events {
			rep.Events = append(rep.Events, event.Name())
		}
		for _, sub := range app.Subscriptions {
			rep.Subscriptions = append(rep.Subscriptions, sub.Event().Name())
		}
		for _, model := range app.Models {
			rep.Models = append(rep.Models, model.Name)
		}
		for _, r := range app.Routes {
			if !strings.HasPrefix(r.Method, "@") {
				rep.RouteCount++
			}
		}
		var cmds []string
		for name := range app.Commands {
			cmds = append(cmds, app.Name+":"+name)
		}
		for name := range app.BuildCommands {
			cmds = append(cmds, app.Name+":"+name)
		}
		sort.Strings(cmds)
		rep.Commands = cmds
		reports = append(reports, rep)
	}
	return reports
}

func (m Manager) routes(_ context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("routes", flag.ContinueOnError)
	flags.SetOutput(output)
	jsonOutput := flags.Bool("json", false, "emit structured JSON")
	appFilter := flags.String("app", "", "filter routes by owning app name")
	_ = flags.Bool("skip-db", false, "inspect routes without opening PostgreSQL")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if flags.NArg() != 0 {
		return usage("routes takes no positional arguments")
	}
	routes, err := m.collectRoutes(*appFilter)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(output)
		enc.SetIndent("", "  ")
		return enc.Encode(routes)
	}
	if len(routes) == 0 {
		_, err := fmt.Fprintln(output, "No routes registered.")
		return err
	}
	for _, r := range routes {
		appLabel := r.App
		if appLabel == "" {
			appLabel = "-"
		}
		var params []string
		for _, p := range r.Parameters {
			if p.Converter != "" {
				params = append(params, p.Name+":"+p.Converter)
			} else {
				params = append(params, p.Name)
			}
		}
		extra := ""
		if len(params) > 0 {
			extra = " params=" + strings.Join(params, ",")
		}
		if r.LoginNotRequired {
			extra += " login_not_required"
		}
		if r.Workflow != nil {
			if r.Workflow.ID != "" {
				extra += " workflow=" + r.Workflow.ID
			} else if r.Workflow.Internal {
				extra += " workflow=internal"
			}
		}
		if _, err := fmt.Fprintf(output, "%-6s %-35s name=%s app=%s%s\n", r.Method, r.Path, r.Name, appLabel, extra); err != nil {
			return err
		}
	}
	return nil
}

func (m Manager) collectRoutes(appFilter string) ([]RouteReport, error) {
	installed := m.App.InstalledApps()
	knownApps := make(map[string]bool, len(installed))
	ownerByName := map[string]string{}
	ownerByMethodPath := map[string]string{}
	for _, app := range installed {
		knownApps[app.Name] = true
		for _, r := range app.Routes {
			if strings.HasPrefix(r.Method, "@") {
				continue
			}
			ownerByName[r.Name] = app.Name
			ownerByMethodPath[r.Method+" "+r.Path] = app.Name
		}
	}
	if appFilter != "" && !knownApps[appFilter] {
		return nil, usage("unknown app %q", appFilter)
	}
	var raw []urls.RouteInfo
	if m.App.Router != nil {
		raw = m.App.Router.Routes()
	}
	routes := make([]RouteReport, 0, len(raw))
	for _, r := range raw {
		owner := ownerByName[r.Name]
		if owner == "" {
			if ns, _, ok := strings.Cut(r.Name, ":"); ok && knownApps[ns] {
				owner = ns
			} else {
				owner = ownerByMethodPath[r.Method+" "+r.Path]
			}
		}
		if appFilter != "" && owner != appFilter {
			continue
		}
		routes = append(routes, RouteReport{
			Method:           r.Method,
			Path:             r.Path,
			Name:             r.Name,
			App:              owner,
			Parameters:       urls.ParseParams(r.Path),
			LoginNotRequired: r.LoginNotRequired,
			Workflow:         r.Workflow,
		})
	}
	return routes, nil
}

func (m Manager) describe(ctx context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("describe", flag.ContinueOnError)
	flags.SetOutput(output)
	jsonOutput := flags.Bool("json", false, "emit structured JSON")
	skipDB := flags.Bool("skip-db", false, "describe project without opening PostgreSQL")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError{err}
	}
	if flags.NArg() != 0 {
		return usage("describe takes no positional arguments")
	}
	manifest, err := m.buildManifest(ctx, *skipDB)
	if err != nil {
		return err
	}
	if *jsonOutput {
		enc := json.NewEncoder(output)
		enc.SetIndent("", "  ")
		return enc.Encode(manifest)
	}
	return writeManifestText(output, manifest)
}

func (m Manager) buildManifest(ctx context.Context, skipDB bool) (ProjectManifest, error) {
	modulePath, cicadelVersion := detectModuleAndVersion()
	apps := m.collectApps()
	routes, err := m.collectRoutes("")
	if err != nil {
		return ProjectManifest{}, err
	}
	models, err := inspectdb.InspectModels(ctx, m.App.Models(), nil, "")
	if err != nil {
		return ProjectManifest{}, err
	}
	if models == nil {
		models = []inspectdb.ModelReport{}
	}
	migrationSummary := m.collectMigrationSummary(ctx, skipDB)
	apiSummary := summarizeAPI(routes)

	dbConfigs := m.App.Settings.DatabaseConfigs()
	aliases := make([]string, 0, len(dbConfigs))
	for name := range dbConfigs {
		aliases = append(aliases, name)
	}
	sort.Strings(aliases)

	settingsSummary := SettingsSummary{
		Debug:               m.App.Settings.Debug,
		Address:             m.App.Settings.Address,
		StaticURL:           m.App.Settings.StaticURL,
		AllowedHosts:        append([]string(nil), m.App.Settings.AllowedHosts...),
		DatabaseAliases:     aliases,
		SecretKeyConfigured: m.App.Settings.SecretKey != "",
		CacheConfigured:     m.App.Settings.CacheURL != "",
		PackageSettings:     m.App.PackageSettings(),
	}

	return ProjectManifest{
		Module:         modulePath,
		CicadelVersion: cicadelVersion,
		Apps:           apps,
		Routes:         routes,
		Models:         models,
		Migrations:     migrationSummary,
		API:            apiSummary,
		Settings:       settingsSummary,
		Commands:       m.CommandNames(),
	}, nil
}

func (m Manager) collectMigrationSummary(ctx context.Context, skipDB bool) MigrationSummary {
	summary := MigrationSummary{
		Mode: "offline",
		Apps: []AppMigrationStatus{},
	}
	if m.DatabaseErr != nil && !skipDB {
		summary.DatabaseError = sanitizeConnError(m.DatabaseErr.Error())
	}

	installed := m.App.InstalledApps()
	dbConfigs := m.App.Settings.DatabaseConfigs()
	aliases := make([]string, 0, len(dbConfigs))
	for alias := range dbConfigs {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	liveAvailable := false
	for _, alias := range aliases {
		var definitions []migrations.Definition
		var appOrder []string
		for _, app := range installed {
			placement := app.DatabaseAlias
			if placement == "" {
				placement = "default"
			}
			if placement != alias {
				continue
			}
			if app.Migrations == nil && app.MigrationDirectory == "" {
				continue
			}
			def := migrations.Definition{Name: app.Name, Alias: app.DatabaseAlias, Source: app.Migrations}
			if def.Source == nil && app.MigrationDirectory != "" {
				def.Directory = app.MigrationDirectory
			}
			definitions = append(definitions, def)
			appOrder = append(appOrder, app.Name)
		}
		if len(definitions) == 0 {
			// Still record whether default database is live when no migration apps are registered.
			if !skipDB && m.DatabaseErr == nil {
				if db, err := m.databaseFor(alias); err == nil && db != nil && db.Dialector.Name() == "postgres" {
					liveAvailable = true
				}
			}
			continue
		}
		catalog, err := migrations.Load(definitions...)
		if err != nil {
			for _, name := range appOrder {
				summary.Apps = append(summary.Apps, AppMigrationStatus{
					App:   name,
					Alias: alias,
					Error: sanitizeConnError(err.Error()),
				})
			}
			continue
		}

		recorded := map[string]int{}
		heads := map[string]int64{}
		for _, mig := range catalog.Ordered() {
			recorded[mig.Ref.App]++
			if mig.Ref.Version > heads[mig.Ref.App] {
				heads[mig.Ref.App] = mig.Ref.Version
			}
		}

		var statusMap map[string]struct {
			applied int
			pending int
			names   []string
		}
		var statusErr string
		aliasLive := false
		if !skipDB && m.DatabaseErr == nil {
			if db, dbErr := m.databaseFor(alias); dbErr == nil && db != nil && db.Dialector.Name() == "postgres" {
				if pool, poolErr := db.DB(); poolErr == nil {
					runner := migrations.Runner{DB: pool, Catalog: catalog}
					statuses, err := runner.Status(ctx)
					if err != nil {
						statusErr = sanitizeConnError(err.Error())
					} else {
						aliasLive = true
						liveAvailable = true
						statusMap = make(map[string]struct {
							applied int
							pending int
							names   []string
						})
						for _, st := range statuses {
							entry := statusMap[st.Migration.Ref.App]
							if st.Applied {
								entry.applied++
							} else {
								entry.pending++
								entry.names = append(entry.names, migrationLabel(st.Migration))
							}
							statusMap[st.Migration.Ref.App] = entry
						}
					}
				} else {
					statusErr = sanitizeConnError(poolErr.Error())
				}
			}
		}

		for _, name := range appOrder {
			entry := AppMigrationStatus{
				App:      name,
				Alias:    alias,
				Recorded: recorded[name],
				Head:     heads[name],
				Error:    statusErr,
			}
			if aliasLive {
				st := statusMap[name]
				a, p := st.applied, st.pending
				entry.Applied = &a
				entry.Pending = &p
				entry.PendingMigrations = st.names
			}
			summary.Apps = append(summary.Apps, entry)
		}
	}

	if liveAvailable {
		summary.Mode = "live"
		summary.DatabaseAvailable = true
	}
	return summary
}

var apiPrefixPattern = regexp.MustCompile(`^(/api/v[0-9]+/)`)

func summarizeAPI(routes []RouteReport) *APISummary {
	prefixSet := map[string]bool{}
	var apiRoutes []RouteReport
	var openAPIPath, docsPath string
	for _, r := range routes {
		if !strings.HasPrefix(r.Path, "/api/") {
			continue
		}
		apiRoutes = append(apiRoutes, r)
		if m := apiPrefixPattern.FindStringSubmatch(r.Path); len(m) == 2 {
			prefixSet[m[1]] = true
		}
		if strings.HasSuffix(r.Path, "/openapi.json") && openAPIPath == "" {
			openAPIPath = r.Path
		}
		if strings.HasSuffix(r.Path, "/docs/") && docsPath == "" {
			docsPath = r.Path
		}
	}
	if len(apiRoutes) == 0 {
		return nil
	}
	prefixes := make([]string, 0, len(prefixSet))
	for p := range prefixSet {
		prefixes = append(prefixes, p)
	}
	slices.Sort(prefixes)
	return &APISummary{
		Prefixes:    prefixes,
		OpenAPIPath: openAPIPath,
		DocsPath:    docsPath,
		Routes:      apiRoutes,
	}
}

func writeManifestText(output io.Writer, manifest ProjectManifest) error {
	if manifest.Module != "" {
		if _, err := fmt.Fprintf(output, "module: %s\n", manifest.Module); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(output, "cicadel: %s\n", manifest.CicadelVersion); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(output, "apps (%d):", len(manifest.Apps)); err != nil {
		return err
	}
	for _, app := range manifest.Apps {
		if _, err := fmt.Fprintf(output, " %s", app.Name); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(output, "\nroutes: %d\nmodels: %d\nmigrations: %s (%d apps)\n", len(manifest.Routes), len(manifest.Models), manifest.Migrations.Mode, len(manifest.Migrations.Apps)); err != nil {
		return err
	}
	if manifest.API != nil && len(manifest.API.Prefixes) > 0 {
		if _, err := fmt.Fprintf(output, "api: %s (%d routes)\n", strings.Join(manifest.API.Prefixes, ", "), len(manifest.API.Routes)); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(output, "commands: %s\n", strings.Join(manifest.Commands, ", "))
	return err
}

func detectModuleAndVersion() (modulePath, cicadelVersion string) {
	if data, err := os.ReadFile("go.mod"); err == nil {
		if f, err := modfile.Parse("go.mod", data, nil); err == nil {
			if f.Module != nil {
				modulePath = f.Module.Mod.Path
			}
			for _, req := range f.Require {
				if req.Mod.Path == "github.com/cicadalabsmv/cicadel" {
					cicadelVersion = req.Mod.Version
					break
				}
			}
		}
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if modulePath == "" && info.Main.Path != "" && info.Main.Path != "command-line-arguments" {
			modulePath = info.Main.Path
		}
		if cicadelVersion == "" {
			if info.Main.Path == "github.com/cicadalabsmv/cicadel" && info.Main.Version != "" && info.Main.Version != "(devel)" {
				cicadelVersion, _, _ = strings.Cut(info.Main.Version, "+")
			}
			for _, dep := range info.Deps {
				if dep.Path == "github.com/cicadalabsmv/cicadel" {
					v := dep.Version
					if dep.Replace != nil && dep.Replace.Version != "" && dep.Replace.Version != "(devel)" {
						v = dep.Replace.Version
					}
					if v != "" && v != "(devel)" {
						cicadelVersion = v
					}
					break
				}
			}
		}
	}
	if cicadelVersion == "" {
		cicadelVersion = "v0.6.0"
	}
	return modulePath, cicadelVersion
}

var dsnUserInfoPattern = regexp.MustCompile(`(?i)\b(postgres(?:ql)?|redis(?:s)?|amqps?|https?)://[^/\s@]+@`)

func sanitizeConnError(msg string) string {
	return dsnUserInfoPattern.ReplaceAllString(msg, "$1://"+settings.Redacted+"@")
}
