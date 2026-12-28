package scaffold

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
)

// AppWithCRUD creates a vertical-slice web CRUD app (models.go, views.go using
// views.NewResource[MODEL], app.go, migrations/, and apptest.AssertCRUD tests)
// and wires it into project/apps.go via project.Deps.
func AppWithCRUD(dest, name, modelName string) error {
	return scaffoldVerticalApp(dest, name, modelName, false)
}

// AppWithFullstack creates a vertical-slice web CRUD + JSON API app (same as
// AppWithCRUD plus api.go wired into OpenAPI and API assertions in app_test.go).
func AppWithFullstack(dest, name, modelName string) error {
	return scaffoldVerticalApp(dest, name, modelName, true)
}

func scaffoldVerticalApp(dest, name, modelName string, fullstack bool) error {
	mode := "crud"
	if fullstack {
		mode = "fullstack"
	}
	if !token.IsIdentifier(name) || token.Lookup(name).IsKeyword() || !appIdentifier(name) {
		return fmt.Errorf("app name must be a lowercase Go identifier")
	}
	if !validModelName(modelName) {
		return fmt.Errorf("model name must be an exported Go identifier")
	}
	root, rel, module, err := findStandardProject(dest, mode)
	if err != nil {
		return err
	}
	appPath := module + "/" + filepath.ToSlash(rel)
	appsPath := filepath.Join(root, "project", "apps.go")
	appsBytes, err := os.ReadFile(appsPath)
	if err != nil {
		return err
	}
	appsSource := string(appsBytes)
	if !strings.Contains(appsSource, "// CICADEL_APPS") {
		return fmt.Errorf("standard project CICADEL_APPS insertion point missing")
	}

	singularSnake := camelToSnake(modelName)
	pluralSnake := pluralizeSnake(singularSnake)
	singularTitle := splitTitleLabel(modelName)
	pluralTitle := pluralizeTitle(singularTitle)
	appTitle := snakeToTitle(name)
	tableName := name + "_" + pluralSnake
	permModel := name + "_" + singularSnake
	prefix := "/" + pluralSnake
	apiResourceName := pluralSnake
	if name != pluralSnake {
		apiResourceName = name + "-" + pluralSnake
	}
	migrationDir := strconv.Quote(filepath.ToSlash(filepath.Join(rel, "migrations")))
	workflowID := strings.ToUpper(name) + "-01"
	pluralLower := strings.ToLower(pluralTitle)

	repl := strings.NewReplacer(
		"MODULE/apps/APP", appPath,
		"MODULE", module,
		"MIGRATION_DIRECTORY", migrationDir,
		"WORKFLOW_ID", workflowID,
		"PLURAL_LOWER", pluralLower,
		"APP_TITLE", appTitle,
		"APP", name,
		"MODEL", modelName,
		"SINGULAR_SNAKE", singularSnake,
		"PLURAL_SNAKE", pluralSnake,
		"SINGULAR_TITLE", singularTitle,
		"PLURAL_TITLE", pluralTitle,
		"TABLE_NAME", tableName,
		"PERM_MODEL", permModel,
		"RESOURCE_NAME", apiResourceName,
		"PREFIX", prefix,
	)

	files := map[string]string{
		"models.go":   repl.Replace(crudModelsTemplate),
		"views.go":    repl.Replace(crudViewsTemplate),
		"app.go":      repl.Replace(crudAppTemplate(fullstack)),
		"app_test.go": repl.Replace(crudTestTemplate(fullstack)),
		"migrations/README.md": fmt.Sprintf(
			"This app is registered in project/apps.go. Review the initial SQL for %s and run go run manage.go migrate. Keep all: in the embed pattern so recorded metadata is included.\n",
			name,
		),
		"static/.gitkeep": "",
	}
	if fullstack {
		files["api.go"] = repl.Replace(crudAPITemplate)
	}
	// Ship a reviewable initial history so tests never depend on an
	// unrecorded schema or a running application database.
	state, err := migrations.Snapshot([]any{starterResource{}}, nil)
	if err != nil {
		return err
	}
	state.Tables[0].Name = tableName
	initial, err := migrations.Record(migrations.Definition{Name: name, Directory: filepath.Join(dest, "migrations")}, state, migrations.Options{Name: "initial", DryRun: true})
	if err != nil {
		return err
	}
	files["migrations/"+filepath.Base(initial.Path)] = initial.SQL
	if err := formatGo(files); err != nil {
		return err
	}
	if err := writeTree(dest, files); err != nil {
		return err
	}

	appInsert := name + `App, err := ` + name + `.New(` + name + `.Deps{
		DB:       deps.DB,
		Accounts: deps.Accounts,
		Browser:  deps.Browser,
		Sessions: deps.Sessions,
		Admin:    deps.Admin,
		API:      deps.API,
		Shell:    deps.Shell,
		Logger:   deps.Logger,
	})
	if err != nil {
		return nil, err
	}
	apps = append(apps, ` + name + `App)
	// CICADEL_APPS`
	appsUpdated := strings.Replace(appsSource, "// CICADEL_APPS", appInsert, 1)
	appsUpdated = addImport(appsUpdated, appPath)
	formattedApps, err := format.Source([]byte(appsUpdated))
	if err != nil {
		return err
	}
	if err := os.WriteFile(appsPath, formattedApps, 0644); err != nil {
		return err
	}
	if _, err := workflows.Generate(workflows.GenerateOptions{Dir: root}); err != nil {
		return err
	}

	return nil
}

func findStandardProject(dest, mode string) (root, rel, moduleName string, err error) {
	absolute, err := filepath.Abs(dest)
	if err != nil {
		return "", "", "", err
	}
	root = filepath.Dir(absolute)
	for {
		if _, statErr := os.Stat(filepath.Join(root, "go.mod")); statErr == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			return "", "", "", fmt.Errorf("startapp --%s requires a standard project", mode)
		}
		root = parent
	}
	rel, err = filepath.Rel(root, absolute)
	if err != nil {
		return "", "", "", err
	}
	if rel == "." || strings.HasPrefix(rel, "..") {
		return "", "", "", fmt.Errorf("app directory %q must be inside project root %q", dest, root)
	}
	modData, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", "", "", fmt.Errorf("startapp --%s requires a standard project: %w", mode, err)
	}
	first, _, _ := strings.Cut(string(modData), "\n")
	moduleName = strings.TrimSpace(strings.TrimPrefix(first, "module "))
	if moduleName == "" || moduleName == first {
		return "", "", "", fmt.Errorf("project go.mod has no module")
	}
	return root, rel, moduleName, nil
}

func addImport(source, pkgPath string) string {
	quoted := strconv.Quote(pkgPath)
	if strings.Contains(source, quoted) {
		return source
	}
	if strings.Contains(source, "import (") {
		return strings.Replace(source, "import (", "import (\n\t"+quoted, 1)
	}
	return strings.Replace(source, "import ", "import (\n\t"+quoted+"\n)\n// ", 1)
}

func validModelName(s string) bool {
	if s == "" || len(s) > 64 || !token.IsIdentifier(s) || token.Lookup(s).IsKeyword() || !ast.IsExported(s) {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func camelToSnake(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		if unicode.IsUpper(r) {
			if i > 0 {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func splitTitleLabel(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte(' ')
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func snakeToTitle(s string) string {
	parts := strings.Split(s, "_")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func pluralizeSnake(s string) string {
	if strings.HasSuffix(s, "s") || strings.HasSuffix(s, "x") || strings.HasSuffix(s, "z") ||
		strings.HasSuffix(s, "ch") || strings.HasSuffix(s, "sh") {
		return s + "es"
	}
	if strings.HasSuffix(s, "y") && len(s) > 1 {
		prev := s[len(s)-2]
		if prev != 'a' && prev != 'e' && prev != 'i' && prev != 'o' && prev != 'u' {
			return s[:len(s)-1] + "ies"
		}
	}
	return s + "s"
}

func pluralizeTitle(s string) string {
	return pluralizeSnake(s)
}

// starterResource matches crudModelsTemplate. The generated project tests
// check that makemigrations sees no drift from the recorded snapshot.
type starterResource struct {
	ID        int64     `gorm:"primaryKey"`
	Title     string    `gorm:"not null"`
	Summary   string    `gorm:"not null;default:''"`
	Published bool      `gorm:"not null;default:false"`
	Version   int64     `gorm:"not null;default:1"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
	UpdatedAt time.Time `gorm:"autoUpdateTime"`
}

const crudModelsTemplate = `package APP

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
)

// MODEL is a database-backed resource model.
type MODEL struct {
	ID        int64     ` + "`gorm:\"primaryKey\"`" + `
	Title     string    ` + "`gorm:\"not null\"`" + `
	Summary   string    ` + "`gorm:\"not null;default:''\"`" + `
	Published bool      ` + "`gorm:\"not null;default:false\"`" + `
	Version   int64     ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt time.Time ` + "`gorm:\"autoCreateTime\"`" + `
	UpdatedAt time.Time ` + "`gorm:\"autoUpdateTime\"`" + `
}

func (MODEL) TableName() string {
	return "TABLE_NAME"
}

func Models() []cicadel.Model {
	return []cicadel.Model{
		cicadel.ModelOf[MODEL]("SINGULAR_SNAKE", "TABLE_NAME"),
	}
}
`

const crudViewsTemplate = `package APP

import (
	"context"
	"fmt"
	"net/http"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"gorm.io/gorm"
)

// MODELScope restricts MODEL queries to rows visible to the current request.
// TODO(codegen): filter by tenant or owner when adding TenantID/OwnerID columns.
func MODELScope(r *http.Request, q *gorm.DB) *gorm.DB {
	_ = r
	return q
}

// MODELPolicy enforces fail-closed object authorization for MODEL.
// Model-level permissions (PERM_MODEL.view/add/change/delete) are checked
// before object-level rules.
type MODELPolicy struct{}

func (MODELPolicy) Allows(_ context.Context, _ accounts.User, _ string, _ *MODEL) (bool, error) {
	// TODO(codegen): enforce object-level ownership or tenant rules.
	return true, nil
}

// NewMODELResource builds the declarative ui/kit CRUD resource for MODEL.
// It is the single source of truth bridged to web routes, /admin/, and /api/v1/.
// When deps.DB is nil (offline introspection), it constructs routes and schemas
// without connecting to PostgreSQL and fails closed with HTTP 503 if served.
func NewMODELResource(deps Deps) (*views.Resource[MODEL], error) {
	var csrfToken func(context.Context) string
	if deps.Browser != nil {
		csrfToken = deps.Browser.CSRFToken
	} else if deps.Sessions != nil {
		csrfToken = deps.Sessions.CSRFToken
	} else if deps.API != nil {
		csrfToken = func(context.Context) string { return "" }
	}
	if deps.DB != nil && csrfToken == nil {
		return nil, fmt.Errorf("APP: NewMODELResource requires Browser or Sessions")
	}
	shell := deps.Shell
	if shell.Brand == "" {
		shell.Brand = "APP_TITLE"
	}
	if shell.BrandHref == "" {
		shell.BrandHref = "/"
	}
	// cicadel:workflow WORKFLOW_ID role=member cadence=daily
	// As a member, I want to manage PLURAL_LOWER so that records stay accurate and up to date.
	// cicadel:deny Users without PERM_MODEL permissions receive HTTP 403; anonymous visitors redirect to /accounts/login.
	return views.NewResource(views.ResourceConfig[MODEL]{
		DB:           deps.DB,
		Shell:        shell,
		CSRFToken:    csrfToken,
		Prefix:       "PREFIX",
		Namespace:    "PERM_MODEL",
		Title:        "PLURAL_TITLE",
		Singular:     "SINGULAR_TITLE",
		VersionField: "Version",
		Workflow: &workflows.Spec{
			ID:                 "WORKFLOW_ID",
			Roles:              []string{"member"},
			Title:              "Manage PLURAL_TITLE",
			Story:              "As a member, I want to manage PLURAL_LOWER so that records stay accurate and up to date.",
			Cadence:            "daily",
			Module:             "APP",
			NegativeBoundaries: []string{"Users without PERM_MODEL permissions receive HTTP 403; anonymous visitors redirect to /accounts/login."},
		},
		Scope:        MODELScope,
		Policy:       accounts.WebPolicy[MODEL](deps.Accounts, "PERM_MODEL", MODELPolicy{}),
		LoginURL:     "/accounts/login",
		IsAuthenticated: func(r *http.Request) bool {
			return accounts.CurrentUser(r.Context()).IsAuthenticated()
		},
		DefaultOrder: "-created_at",
		Fields: []views.Field{
			{
				Name:       "Title",
				Label:      "Title",
				Required:   true,
				MaxRunes:   200,
				InList:     true,
				InDetail:   true,
				Searchable: true,
				Sortable:   true,
			},
			{
				Name:       "Summary",
				Label:      "Summary",
				Widget:     "textarea",
				MaxRunes:   2000,
				InDetail:   true,
				Searchable: true,
			},
			{
				Name:       "Published",
				Label:      "Published",
				Widget:     "checkbox",
				InList:     true,
				InDetail:   true,
				Filterable: true,
				Sortable:   true,
				Badge: func(v any) kit.Tone {
					if b, ok := v.(bool); ok && b {
						return kit.ToneSuccess
					}
					return kit.ToneNeutral
				},
			},
			{
				Name:     "CreatedAt",
				Label:    "Created",
				ReadOnly: true,
				InList:   true,
				InDetail: true,
				Sortable: true,
			},
			{
				Name:     "UpdatedAt",
				Label:    "Updated",
				ReadOnly: true,
				InDetail: true,
			},
		},
	})
}

// RegisterMODELAdmin bridges res into /admin/ via admin.RegisterResource,
// reusing its allowlisted fields, version lock, search, filters, and policy.
func RegisterMODELAdmin(site *admin.Site, res *views.Resource[MODEL]) error {
	return admin.RegisterResource(site, res, admin.ResourceBridge[MODEL]{
		Slug:            "PLURAL_SNAKE",
		PermissionModel: "PERM_MODEL",
		Title:           "PLURAL_TITLE",
		AdminScope:      MODELScope,
		Actions:         []admin.BulkAction[MODEL]{admin.DeleteSelected[MODEL]()},
	})
}
`

func crudAppTemplate(fullstack bool) string {
	apiAttach := ""
	if fullstack {
		apiAttach = `
		if deps.API != nil {
			if err := RegisterMODELAPI(deps.API, res); err != nil {
				return cicadel.App{}, err
			}
		}`
	}
	return `package APP

import (
	"embed"
	"io/fs"
	"log/slog"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

//go:embed all:migrations
var migrations embed.FS

// Files in static/ are published at /static/APP/ with content-hashed URLs.
// Resolve them in handlers with static.URL(r.Context(), "APP", name).
//
//go:embed all:static
var public embed.FS

// Deps supplies typed project dependencies to APP.New.
// In offline commands (DB == nil), New still registers routes and OpenAPI schemas
// via views.NewResource (which fail closed with HTTP 503 if served) alongside
// Name, Models, Migrations, and Static.
type Deps struct {
	DB       *gorm.DB
	Accounts *accounts.Service
	Browser  *accounts.Browser
	Sessions *security.Sessions
	Admin    *admin.Site
	API      *api.Registry
	Shell    kit.ShellConfig
	Logger   *slog.Logger
}

// New builds the APP cicadel.App with web CRUD routes, admin integration, and migrations.
func New(deps Deps) (cicadel.App, error) {
	source, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return cicadel.App{}, err
	}
	staticFiles, err := fs.Sub(public, "static")
	if err != nil {
		return cicadel.App{}, err
	}

	var routes []urls.Route
	if deps.DB == nil || deps.Browser != nil || deps.Sessions != nil || deps.API != nil {
		res, err := NewMODELResource(deps)
		if err != nil {
			return cicadel.App{}, err
		}
		webRoutes := res.Routes()
		if deps.Browser != nil {
			for i := range webRoutes {
				webRoutes[i].Handler = deps.Browser.Middleware(webRoutes[i].Handler)
			}
		}
		routes = append(routes, webRoutes...)
		if deps.Admin != nil {
			if err := RegisterMODELAdmin(deps.Admin, res); err != nil {
				return cicadel.App{}, err
			}
		}` + apiAttach + `
	}

	return cicadel.App{
		Name:               "APP",
		Routes:             routes,
		Migrations:         source,
		MigrationDirectory: MIGRATION_DIRECTORY,
		Models:             Models(),
		Static:             staticFiles,
	}, nil
}
`
}

const crudAPITemplate = `package APP

import (
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/views"
)

// MODELInput is the validated JSON request payload for MODEL.
type MODELInput struct {
	Title     string ` + "`json:\"title\" api:\"required,max=200\"`" + `
	Summary   string ` + "`json:\"summary\" api:\"max=2000\"`" + `
	Published bool   ` + "`json:\"published\"`" + `
}

// MODELOutput is the JSON projection for MODEL.
type MODELOutput struct {
	ID        int64     ` + "`json:\"id\"`" + `
	Title     string    ` + "`json:\"title\"`" + `
	Summary   string    ` + "`json:\"summary\"`" + `
	Published bool      ` + "`json:\"published\"`" + `
	Version   int64     ` + "`json:\"version\"`" + `
	CreatedAt time.Time ` + "`json:\"created_at\"`" + `
	UpdatedAt time.Time ` + "`json:\"updated_at\"`" + `
}

// RegisterMODELAPI bridges res into registry under /api/v1/RESOURCE_NAME/ via
// api.RegisterWebResource, reusing its scope, policy, and query allowlists.
func RegisterMODELAPI(registry *api.Registry, res *views.Resource[MODEL]) error {
	return api.RegisterWebResource(registry, res, api.ResourceBridge[MODEL, MODELInput, MODELOutput]{
		Prefix:           "/api/v1/",
		Name:             "RESOURCE_NAME",
		PermissionPrefix: "PERM_MODEL",
		Projection: api.Projection[MODEL, MODELOutput]{
			Map: func(m MODEL) MODELOutput {
				return MODELOutput{
					ID:        m.ID,
					Title:     m.Title,
					Summary:   m.Summary,
					Published: m.Published,
					Version:   m.Version,
					CreatedAt: m.CreatedAt,
					UpdatedAt: m.UpdatedAt,
				}
			},
		},
		Apply: func(m *MODEL, in MODELInput, partial bool) error {
			if !partial || in.Title != "" {
				m.Title = in.Title
			}
			if !partial || in.Summary != "" {
				m.Summary = in.Summary
			}
			if !partial || in.Published {
				m.Published = in.Published
			}
			return nil
		},
	})
}
`

func crudTestTemplate(fullstack bool) string {
	appImport := ""
	apiTests := ""
	if fullstack {
		appImport = "\n\t\"MODULE/apps/APP\""
		apiTests = `

func TestMODELAPI(t *testing.T) {
	h := apptest.StartProject(t, project.Build)
	service := accountstest.NewService(t, h.DB)

	anon := h.NewClient()
	anon.Get(t, "/api/v1/RESOURCE_NAME/").Status(t, http.StatusUnauthorized)

	unauthUser, err := service.Create(t.Context(), "apireader@example.test", "strong-password-1")
	if err != nil {
		t.Fatal(err)
	}
	unauthToken := accountstest.ScopedToken(t, service, unauthUser.ID, "PERM_MODEL.view")
	client := h.NewClient()
	client.Request(t, http.MethodGet, "/api/v1/RESOURCE_NAME/", nil, unauthToken).Status(t, http.StatusForbidden)

	editor, err := service.Create(t.Context(), "apieditor@example.test", "strong-password-2")
	if err != nil {
		t.Fatal(err)
	}
	perms := []string{"PERM_MODEL.view", "PERM_MODEL.add", "PERM_MODEL.change", "PERM_MODEL.delete"}
	token := accountstest.TokenFor(t, service, &editor, perms...)

	created := apptest.JSONRequest[APP.MODELOutput](t, client, http.MethodPost, "/api/v1/RESOURCE_NAME/", APP.MODELInput{
		Title:     "API SINGULAR_TITLE",
		Summary:   "Created via JSON API",
		Published: true,
	}, token)
	created.Status(t, http.StatusCreated)
	anon.Get(t, "/api/v1/openapi.json").Status(t, http.StatusSeeOther)
	docsClient := h.NewClient()
	accountstest.CookieLogin(t, docsClient, "apieditor@example.test", "strong-password-2")
	doc := docsClient.Get(t, "/api/v1/openapi.json").Status(t, http.StatusOK).Body
	created.OpenAPISchema(t, doc, http.MethodPost, "/api/v1/RESOURCE_NAME/")
	if created.Value.Title != "API SINGULAR_TITLE" || !created.Value.Published {
		t.Fatalf("unexpected created output: %+v", created.Value)
	}

	listed := apptest.WalkPages[APP.MODELOutput](t, client, "/api/v1/RESOURCE_NAME/", token)
	if len(listed) != 1 || listed[0].ID != created.Value.ID {
		t.Fatalf("unexpected list items: %+v", listed)
	}

	detailPath := "/api/v1/RESOURCE_NAME/" + strconv.FormatInt(created.Value.ID, 10) + "/"
	apptest.JSONRequest[APP.MODELOutput](t, client, http.MethodGet, detailPath, nil, token).Status(t, http.StatusOK)
	patched := apptest.JSONRequest[APP.MODELOutput](t, client, http.MethodPatch, detailPath, APP.MODELInput{
		Title: "Patched SINGULAR_TITLE",
	}, token)
	patched.Status(t, http.StatusOK)
	if patched.Value.Title != "Patched SINGULAR_TITLE" {
		t.Fatalf("unexpected patched output: %+v", patched.Value)
	}

	client.Request(t, http.MethodDelete, detailPath, nil, token).Status(t, http.StatusNoContent)
	client.Request(t, http.MethodGet, detailPath, nil, token).Status(t, http.StatusNotFound).JSON(t, ` + "`" + `{"code":"not_found","message":"Not found"}` + "`" + `)
}`
	}

	strconvImport := ""
	if fullstack {
		strconvImport = "\n\t\"strconv\""
	}

	return `package APP_test

import (
	"net/http"
	"net/url"` + strconvImport + `
	"testing"
` + appImport + `
	"MODULE/project"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
)

// cicadel:e2e WORKFLOW_ID
func TestMODELCRUD(t *testing.T) {
	_ = workflows.Link("WORKFLOW_ID")
	h := apptest.StartProject(t, project.Build)
	service := accountstest.NewService(t, h.DB)

	anon := h.NewClient()
	unauthorized := h.NewClient()
	accountstest.CreateAndLogin(t, unauthorized, service, "reader@example.test", "strong-password-1")

	authorized := h.NewClient()
	accountstest.CreateAndLogin(
		t,
		authorized,
		service,
		"editor@example.test",
		"strong-password-2",
		"PERM_MODEL.view",
		"PERM_MODEL.add",
		"PERM_MODEL.change",
		"PERM_MODEL.delete",
	)

	h.AssertCRUD(t, apptest.CRUDSpec{
		BasePath:            "PREFIX/",
		AnonClient:          anon,
		UnauthorizedClient:  unauthorized,
		Client:              authorized,
		CreateForm:          url.Values{"title": {"First SINGULAR_TITLE"}, "summary": {"Initial summary"}, "published": {"on"}},
		UpdateForm:          url.Values{"title": {"Updated SINGULAR_TITLE"}, "summary": {"Updated summary"}},
		InvalidForm:         url.Values{"title": {""}, "summary": {"Missing title"}},
		ExpectCreatedText:   "First SINGULAR_TITLE",
		ExpectUpdatedText:   "Updated SINGULAR_TITLE",
		CheckOptimisticLock: true,
		MaxQueries:          15,
	})

	// Verify search and filter query parameters on the list view.
	authorized.SubmitForm(t, "PREFIX/new", "PREFIX/new", url.Values{
		"title":     {"Searchable SINGULAR_TITLE"},
		"summary":   {"Filter check"},
		"published": {"on"},
	}).Status(t, http.StatusSeeOther)
	authorized.Get(t, "PREFIX/?q=Searchable&published=true").Status(t, http.StatusOK).Contains(t, "Searchable SINGULAR_TITLE")
}` + apiTests + "\n"
}
