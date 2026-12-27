package management

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/events"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

type introspectPost struct {
	ID    int64  `gorm:"primaryKey"`
	Title string `gorm:"type:text;not null"`
	Slug  string `gorm:"type:text;uniqueIndex"`
}

func (introspectPost) TableName() string { return "introspect_posts" }

type introspectSettings struct {
	Endpoint string `setting:"ENDPOINT"`
	APIKey   string `setting:"API_KEY,secret,env=EXT_API_KEY"`
}

func buildIntrospectApp(t *testing.T, env map[string]string) *cicadel.Application {
	t.Helper()
	s := settings.Defaults()
	s.Debug = true
	s.Address = "127.0.0.1:9000"
	s.AllowedHosts = []string{"example.test"}
	s.SecretKey = "super-secret-signing-key-never-leak-123456"
	s.DatabaseURL = "postgres://dbuser:super-secret-db-pass@127.0.0.1:5432/appdb?sslmode=disable"
	s.CacheURL = "redis://:super-secret-redis-pass@127.0.0.1:6379/0"
	var err error
	s, err = settings.LoadWith(s, func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	published := events.New[struct{}]("blog", "published")
	migDir := t.TempDir()
	_, err = migrations.Generate(migrations.Definition{
		Name:      "blog",
		Directory: migDir,
		Models:    []any{&introspectPost{}},
	}, migrations.Options{Name: "initial"})
	if err != nil {
		t.Fatal(err)
	}

	app, err := cicadel.New(s, []cicadel.App{
		{
			Name: "project",
			Routes: []urls.Route{
				urls.Path("GET", "/", "home", okHandler),
				urls.Path("GET", "/api/v1/openapi.json", "api:openapi", okHandler),
				urls.Path("GET", "/api/v1/docs/", "api:docs", okHandler),
				urls.Path("GET", "/api/v1/posts/{id:int}/", "api:posts:detail", okHandler),
			},
		},
		{
			Name:     "blog",
			Models:   []cicadel.Model{cicadel.ModelOf[introspectPost]("post", "introspect_posts")},
			Settings: settings.NewPackage(introspectSettings{Endpoint: "https://api.example.test"}),
			Events:   []events.Declaration{published},
			Routes: urls.Include("/blog", "blog",
				urls.LoginNotRequired(urls.Path("GET", "/", "index", okHandler)),
				urls.Path("GET", "/posts/{slug:slug}", "detail", okHandler),
				urls.Path("GET", "/files/{rest...}", "files", okHandler),
			),
			MigrationDirectory: migDir,
			Commands: map[string]cicadel.Command{
				"reindex": func(context.Context, []string) error { return nil },
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestIntrospectionOfflineAndFallbackFlags(t *testing.T) {
	if !IsOfflineCommand([]string{"routes", "--skip-db"}) || !IsOfflineCommand([]string{"describe", "--skip-db"}) {
		t.Fatal("routes/describe --skip-db must be offline")
	}
	if IsOfflineCommand([]string{"routes"}) || IsOfflineCommand([]string{"describe"}) {
		t.Fatal("routes/describe without --skip-db should allow DB lookup with fallback")
	}
	if !IsIntrospectionCommand([]string{"routes"}) || !IsIntrospectionCommand([]string{"describe", "--json"}) {
		t.Fatal("IsIntrospectionCommand must match routes and describe")
	}
	if IsIntrospectionCommand([]string{"migrate"}) || IsIntrospectionCommand(nil) {
		t.Fatal("IsIntrospectionCommand matched non-introspection command")
	}
}

func TestRoutesCommandTextJSONAndFilter(t *testing.T) {
	app := buildIntrospectApp(t, map[string]string{"EXT_API_KEY": "secret-api-key-value"})
	var out bytes.Buffer
	m := Manager{
		App:         app,
		Output:      &out,
		DatabaseErr: errors.New("postgres://u:secret-pw@localhost:5432/db connection refused"),
	}

	if err := m.Run(t.Context(), []string{"routes", "--json"}); err != nil {
		t.Fatal(err)
	}
	var routes []RouteReport
	if err := json.Unmarshal(out.Bytes(), &routes); err != nil {
		t.Fatalf("routes json: %v\n%s", err, out.String())
	}
	if len(routes) != 7 {
		t.Fatalf("got %d routes, want 7: %+v", len(routes), routes)
	}
	var foundIndex, foundDetail, foundFiles bool
	for _, r := range routes {
		if r.Name == "blog:index" {
			foundIndex = true
			if !r.LoginNotRequired {
				t.Fatalf("expected blog:index LoginNotRequired=true: %+v", r)
			}
		}
		if r.Name == "blog:detail" {
			foundDetail = true
			if r.LoginNotRequired {
				t.Fatalf("expected blog:detail LoginNotRequired=false: %+v", r)
			}
			if r.App != "blog" || len(r.Parameters) != 1 || r.Parameters[0].Name != "slug" || r.Parameters[0].Converter != "slug" {
				t.Fatalf("unexpected blog:detail route: %+v", r)
			}
		}
		if r.Name == "blog:files" {
			foundFiles = true
			if !r.Parameters[0].Wildcard || r.Parameters[0].Converter != "path" {
				t.Fatalf("unexpected blog:files route: %+v", r)
			}
		}
	}
	if !foundIndex || !foundDetail || !foundFiles {
		t.Fatalf("missing expected routes in %+v", routes)
	}

	// Filter by app.
	out.Reset()
	if err := m.Run(t.Context(), []string{"routes", "--json", "--app", "blog"}); err != nil {
		t.Fatal(err)
	}
	var filtered []RouteReport
	if err := json.Unmarshal(out.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 3 {
		t.Fatalf("filtered routes = %d, want 3", len(filtered))
	}
	for _, r := range filtered {
		if r.App != "blog" {
			t.Fatalf("unexpected app %q in filtered routes", r.App)
		}
	}

	// Text output.
	out.Reset()
	if err := m.Run(t.Context(), []string{"routes", "--app", "blog"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "/blog/posts/{slug:slug}") || !strings.Contains(out.String(), "params=slug:slug") || !strings.Contains(out.String(), "login_not_required") {
		t.Fatalf("unexpected routes text:\n%s", out.String())
	}

	// Unknown app fails with usage error (exit code 2).
	out.Reset()
	err := m.Run(t.Context(), []string{"routes", "--app", "missing"})
	if ExitCode(err) != 2 {
		t.Fatalf("unknown app exit code = %d (%v), want 2", ExitCode(err), err)
	}
}

func TestAppsJSONRedactsSecretsAndKeepsText(t *testing.T) {
	app := buildIntrospectApp(t, map[string]string{"EXT_API_KEY": "secret-api-key-value"})
	var out bytes.Buffer
	m := Manager{App: app, Output: &out}

	if err := m.Run(t.Context(), []string{"apps", "--json"}); err != nil {
		t.Fatal(err)
	}
	raw := out.String()
	if strings.Contains(raw, "secret-api-key-value") {
		t.Fatalf("apps --json leaked secret value:\n%s", raw)
	}
	var reports []AppReport
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatalf("apps json: %v\n%s", err, raw)
	}
	if len(reports) != 2 {
		t.Fatalf("got %d apps, want 2", len(reports))
	}
	blog := reports[1]
	if blog.Name != "blog" || !blog.Local || blog.RouteCount != 3 || !blog.HasMigrationDir {
		t.Fatalf("unexpected blog report: %+v", blog)
	}
	if len(blog.Settings) != 2 || blog.Settings[1].Value != settings.Redacted || blog.Settings[1].Source != "conventional" {
		t.Fatalf("unexpected blog settings: %+v", blog.Settings)
	}
}

func TestDescribeCommandJSONTextAndSecretRedaction(t *testing.T) {
	app := buildIntrospectApp(t, map[string]string{"EXT_API_KEY": "secret-api-key-value"})
	var out bytes.Buffer
	m := Manager{
		App:         app,
		Output:      &out,
		DatabaseErr: errors.New("dial error postgres://dbuser:super-secret-db-pass@127.0.0.1:5432/appdb"),
	}

	if err := m.Run(t.Context(), []string{"describe", "--json"}); err != nil {
		t.Fatal(err)
	}
	raw := out.String()
	for _, secret := range []string{"super-secret-signing-key-never-leak-123456", "super-secret-db-pass", "super-secret-redis-pass", "secret-api-key-value"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("describe --json leaked secret %q:\n%s", secret, raw)
		}
	}

	var manifest ProjectManifest
	if err := json.Unmarshal(out.Bytes(), &manifest); err != nil {
		t.Fatalf("describe json: %v\n%s", err, raw)
	}
	if manifest.CicadelVersion == "" {
		t.Fatal("expected cicadel_version")
	}
	if len(manifest.Apps) != 2 || len(manifest.Routes) != 7 || len(manifest.Models) != 1 {
		t.Fatalf("unexpected counts: apps=%d routes=%d models=%d", len(manifest.Apps), len(manifest.Routes), len(manifest.Models))
	}
	var sawPublicBlogIndex bool
	for _, r := range manifest.Routes {
		if r.Name == "blog:index" && r.LoginNotRequired {
			sawPublicBlogIndex = true
		}
	}
	if !sawPublicBlogIndex {
		t.Fatalf("describe --json missing login_not_required on blog:index: %+v", manifest.Routes)
	}
	if manifest.Models[0].Table != "introspect_posts" || len(manifest.Models[0].Columns) < 3 {
		t.Fatalf("unexpected model report: %+v", manifest.Models[0])
	}
	if manifest.Migrations.Mode != "offline" || manifest.Migrations.DatabaseAvailable {
		t.Fatalf("expected offline migration summary, got %+v", manifest.Migrations)
	}
	if len(manifest.Migrations.Apps) != 1 || manifest.Migrations.Apps[0].App != "blog" || manifest.Migrations.Apps[0].Recorded != 1 || manifest.Migrations.Apps[0].Head != 1 {
		t.Fatalf("unexpected migration app summary: %+v", manifest.Migrations.Apps)
	}
	if manifest.API == nil || len(manifest.API.Prefixes) != 1 || manifest.API.Prefixes[0] != "/api/v1/" || manifest.API.OpenAPIPath != "/api/v1/openapi.json" {
		t.Fatalf("unexpected API summary: %+v", manifest.API)
	}
	if !manifest.Settings.SecretKeyConfigured || !manifest.Settings.CacheConfigured {
		t.Fatalf("expected SecretKeyConfigured and CacheConfigured true: %+v", manifest.Settings)
	}
	if len(manifest.Commands) == 0 {
		t.Fatal("expected available commands")
	}

	// Text mode.
	out.Reset()
	if err := m.Run(t.Context(), []string{"describe"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "cicadel:") || !strings.Contains(out.String(), "routes: 7") {
		t.Fatalf("unexpected describe text:\n%s", out.String())
	}

	// Builtin help covers all new/updated commands.
	for _, cmd := range []string{"apps", "routes", "describe"} {
		out.Reset()
		if err := m.Run(t.Context(), []string{"help", cmd}); err != nil {
			t.Fatalf("help %s: %v", cmd, err)
		}
		if !strings.Contains(out.String(), cmd) {
			t.Fatalf("help %s output %q", cmd, out.String())
		}
	}
}

func TestDescribeLiveMigrationStatus(t *testing.T) {
	fixture := postgres.New(t)
	s := settings.Defaults()
	s.Debug = true
	s.DatabaseURL = fixture.URL

	migDir := t.TempDir()
	res, err := migrations.Generate(migrations.Definition{
		Name:      "notes",
		Directory: migDir,
		Models:    []any{&introspectPost{}},
	}, migrations.Options{Name: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	migFS := fstest.MapFS{
		"00001_initial.sql": &fstest.MapFile{Data: []byte(res.SQL)},
	}
	app, err := cicadel.New(s, []cicadel.App{{
		Name:       "notes",
		Models:     []cicadel.Model{cicadel.ModelOf[introspectPost]("post", "introspect_posts")},
		Migrations: migFS,
	}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	m := Manager{App: app, DB: fixture.DB, Output: &out}

	if err := m.Run(t.Context(), []string{"describe", "--json"}); err != nil {
		t.Fatal(err)
	}
	var before ProjectManifest
	if err := json.Unmarshal(out.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	if before.Migrations.Mode != "live" || !before.Migrations.DatabaseAvailable {
		t.Fatalf("expected live migrations, got %+v", before.Migrations)
	}
	if len(before.Migrations.Apps) != 1 || before.Migrations.Apps[0].Pending == nil || *before.Migrations.Apps[0].Pending != 1 {
		t.Fatalf("expected 1 pending migration, got %+v", before.Migrations.Apps)
	}

	if err := m.Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := m.Run(t.Context(), []string{"describe", "--json"}); err != nil {
		t.Fatal(err)
	}
	var after ProjectManifest
	if err := json.Unmarshal(out.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if *after.Migrations.Apps[0].Applied != 1 || *after.Migrations.Apps[0].Pending != 0 {
		t.Fatalf("expected 1 applied and 0 pending after migrate, got %+v", after.Migrations.Apps[0])
	}
}
