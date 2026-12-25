package codegenbench

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/internal/scaffold"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
)

func TestB3CatalogManual(t *testing.T) {
	t.Parallel()
	db, stats := setupB3DB(t)
	h := buildBenchApp(t, db, stats, func(s *security.Sessions) ([]urls.Route, error) {
		return NewB3Manual(B3Config{
			DB:        db,
			CSRFToken: s.CSRFToken,
			IsAuth: func(r *http.Request) bool {
				id, _ := s.Get(r.Context(), "uid").(int64)
				return id > 0
			},
			CanManage: func(r *http.Request) bool {
				id, _ := s.Get(r.Context(), "uid").(int64)
				role, _ := s.Get(r.Context(), "role").(string)
				return id > 0 && role == "manager"
			},
			LoginURL: "/accounts/login",
		})
	})

	anon := apptest.NewClient(h.App)
	viewer := loginClient(t, h.App, 99, 0, "viewer")
	manager := loginClient(t, h.App, 1, 0, "manager")

	apptest.AssertCRUD(t, apptest.CRUDSpec{
		BasePath:            "/products/",
		AnonClient:          anon,
		UnauthorizedClient:  viewer,
		Client:              manager,
		CreateForm:          url.Values{"name": {"Widget Pro"}, "sku": {"WGT-001"}, "price_cents": {"1999"}, "description": {"Durable widget"}, "published": {"on"}},
		UpdateForm:          url.Values{"name": {"Widget Pro v2"}, "sku": {"WGT-001"}, "price_cents": {"2499"}, "description": {"Updated widget"}, "published": {"on"}},
		InvalidForm:         url.Values{"name": {""}, "sku": {"WGT-001"}, "price_cents": {"1999"}},
		ExpectCreatedText:   "Widget Pro",
		ExpectUpdatedText:   "Widget Pro v2",
		CheckOptimisticLock: true,
		MaxQueries:          8,
		QueryStats:          stats,
	})

	// Verify publish action + CSRF.
	created := manager.SubmitForm(t, "/products/new", "/products/new", url.Values{
		"name": {"Draft SKU"}, "sku": {"DRF-1"}, "price_cents": {"500"}, "description": {"Pending"},
	}).Status(t, http.StatusSeeOther)
	loc := created.HTTP.Header.Get("Location")
	manager.PostForm(t, loc+"/publish", nil).Status(t, http.StatusForbidden)
	csrf := manager.CSRFToken(t, loc)
	manager.PostForm(t, loc+"/publish", url.Values{"csrf_token": {csrf}}).Status(t, http.StatusSeeOther)
	manager.Get(t, loc).Status(t, http.StatusOK).Contains(t, "Publish completed.")

	smoke := apptest.DefaultSmokeOptions()
	smoke.IgnorePrefixes = []string{"/accounts/"}
	apptest.AssertSiteSmokeWithOptions(t, manager, smoke, "/products/")
}

const catalogProductModelsSrc = `package catalog

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
)

type Product struct {
	ID          int64  ` + "`gorm:\"primaryKey\"`" + `
	Name        string ` + "`gorm:\"size:200;not null\"`" + `
	SKU         string ` + "`gorm:\"size:64;not null\"`" + `
	PriceCents  int64  ` + "`gorm:\"not null\"`" + `
	Description string ` + "`gorm:\"type:text\"`" + `
	Published   bool
	Version     int64 ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Product) TableName() string { return "catalog_products" }

func Models() []cicadel.Model {
	return []cicadel.Model{cicadel.ModelOf[Product]("product", "catalog_products")}
}
`

const catalogAppGoSrc = `package catalog

import (
	"embed"
	"io/fs"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

//go:embed all:migrations
var migrations embed.FS

//go:embed all:static
var public embed.FS

func New(db *gorm.DB, service *accounts.Service, browser *accounts.Browser) (cicadel.App, error) {
	source, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return cicadel.App{}, err
	}
	files, err := fs.Sub(public, "static")
	if err != nil {
		return cicadel.App{}, err
	}
	var routes []urls.Route
	var mw []cicadel.Middleware
	if db != nil && browser != nil {
		crudRoutes, err := ProductURLs(ProductCRUDConfig{
			DB:        db,
			Service:   service,
			Browser:   browser,
			CSRFToken: browser.CSRFToken,
		})
		if err != nil {
			return cicadel.App{}, err
		}
		routes = append(routes, crudRoutes...)
		routes = append(routes, CatalogPortalPageRoute(CatalogPortalPageConfig{CSRFToken: browser.CSRFToken}))
		mw = append(mw, browser.Middleware)
	}
	return cicadel.App{
		Name:               "catalog",
		Routes:             routes,
		Middleware:         mw,
		Migrations:         source,
		MigrationDirectory: "apps/catalog/migrations",
		Models:             Models(),
		Permissions:        []cicadel.Permission{{Model: "catalog_product", Action: "publish"}},
		Static:             files,
	}, nil
}
`

const catalogFullAppGoSrc = `package catalog

import (
	"embed"
	"io/fs"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

//go:embed all:migrations
var migrations embed.FS

//go:embed all:static
var public embed.FS

type Deps struct {
	DB       *gorm.DB
	Accounts *accounts.Service
	Browser  *accounts.Browser
	Admin    *admin.Site
	API      *api.Registry
}

func New(deps Deps) (cicadel.App, error) {
	source, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return cicadel.App{}, err
	}
	files, err := fs.Sub(public, "static")
	if err != nil {
		return cicadel.App{}, err
	}
	var routes []urls.Route
	var mw []cicadel.Middleware
	if deps.DB != nil && deps.Browser != nil {
		crudRoutes, err := ProductURLs(ProductCRUDConfig{
			DB:        deps.DB,
			Service:   deps.Accounts,
			Browser:   deps.Browser,
			CSRFToken: deps.Browser.CSRFToken,
		})
		if err != nil {
			return cicadel.App{}, err
		}
		routes = append(routes, crudRoutes...)
		routes = append(routes, CatalogPortalPageRoute(CatalogPortalPageConfig{CSRFToken: deps.Browser.CSRFToken}))
		mw = append(mw, deps.Browser.Middleware)
	}
	if deps.Admin != nil && deps.DB != nil {
		if err := RegisterProductAdmin(deps.Admin, deps.DB, deps.Accounts); err != nil {
			return cicadel.App{}, err
		}
	}
	if deps.API != nil {
		if err := RegisterProductAPI(deps.API, deps.DB, deps.Accounts); err != nil {
			return cicadel.App{}, err
		}
	}
	return cicadel.App{
		Name:               "catalog",
		Routes:             routes,
		Middleware:         mw,
		Migrations:         source,
		MigrationDirectory: "apps/catalog/migrations",
		Models:             Models(),
		Permissions:        []cicadel.Permission{{Model: "catalog_product", Action: "publish"}},
		Static:             files,
	}, nil
}
`

func TestB3CatalogGeneratorPortalCodegen(t *testing.T) {
	dsn := apptest.RequireEnv(t, "CICADEL_TEST_DATABASE_URL")
	fixture := postgres.New(t)

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "catalogsite")
	if err := scaffold.Project(dest, "example.com/catalogsite"); err != nil {
		t.Fatalf("scaffold.Project: %v", err)
	}
	if err := scaffold.App(filepath.Join(dest, "apps", "catalog"), "catalog"); err != nil {
		t.Fatalf("scaffold.App: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dest, "apps", "catalog", "models.go"), []byte(catalogProductModelsSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. codegen.InspectModel on Product.
	info, err := codegen.InspectModel(dest, "catalog", "Product")
	if err != nil {
		t.Fatalf("InspectModel: %v", err)
	}
	if info.TableName != "catalog_products" || info.PrimaryKey != "ID" || info.VersionField != "Version" {
		t.Fatalf("unexpected ModelInfo: %+v", info)
	}
	fieldByName := map[string]codegen.FieldInfo{}
	for _, f := range info.Fields {
		fieldByName[f.Name] = f
	}
	for _, name := range []string{"Name", "SKU", "PriceCents", "Description", "Published", "Version"} {
		if _, ok := fieldByName[name]; !ok {
			t.Fatalf("missing inspected field %s", name)
		}
	}
	if fieldByName["PriceCents"].Widget != "number" || !fieldByName["PriceCents"].Required {
		t.Fatalf("unexpected PriceCents metadata: %+v", fieldByName["PriceCents"])
	}
	if fieldByName["Description"].Widget != "textarea" {
		t.Fatalf("unexpected Description metadata: %+v", fieldByName["Description"])
	}
	if fieldByName["Published"].Widget != "checkbox" || !fieldByName["Version"].SkipForm {
		t.Fatalf("unexpected Published/Version metadata: %+v / %+v", fieldByName["Published"], fieldByName["Version"])
	}

	// 2. codegen.GenerateCRUD: DryRun, real write, non-overwrite skip, Force overwrite, and GenerateReport validation.
	crudOpts := codegen.DefaultCRUDOptions("catalog:Product")
	crudOpts.ProjectRoot = dest
	crudOpts.Admin = true
	crudOpts.API = true
	crudOpts.Actions = []string{"publish"}
	crudOpts.DryRun = true

	dryRep, err := codegen.GenerateCRUD(crudOpts)
	if err != nil {
		t.Fatalf("GenerateCRUD dry-run: %v", err)
	}
	if !dryRep.DryRun || len(dryRep.Files) != 4 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	if _, err := os.Stat(filepath.Join(dest, "apps/catalog/views_product.go")); !os.IsNotExist(err) {
		t.Fatal("dry-run unexpectedly created views_product.go")
	}

	crudOpts.DryRun = false
	crudRep, err := codegen.GenerateCRUD(crudOpts)
	if err != nil {
		t.Fatalf("GenerateCRUD: %v", err)
	}
	var jsonBuf bytes.Buffer
	if err := crudRep.WriteJSON(&jsonBuf); err != nil {
		t.Fatal(err)
	}
	var decoded codegen.GenerateReport
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("decode GenerateReport JSON: %v", err)
	}
	if decoded.Generator != "crud" || decoded.Target != "catalog:Product" || len(decoded.EditGuide) == 0 || len(decoded.NextCommands) == 0 {
		t.Fatalf("incomplete GenerateReport: %+v", decoded)
	}
	if !strings.Contains(crudRep.Format(), "Edit guide:") {
		t.Fatalf("Format() missing Edit guide")
	}

	// Non-overwrite by default -> skipped; Force: true -> updated.
	skipRep, err := codegen.GenerateCRUD(crudOpts)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range skipRep.Files {
		if f.Action != "skipped" {
			t.Fatalf("expected skipped without Force for %s, got %s", f.Path, f.Action)
		}
	}
	crudOpts.Force = true
	forceRep, err := codegen.GenerateCRUD(crudOpts)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range forceRep.Files {
		if f.Action != "updated" {
			t.Fatalf("expected updated with Force for %s, got %s", f.Path, f.Action)
		}
	}

	// Determinism check: generate into a second clean temp dir and compare byte-for-byte.
	detRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(detRoot, "apps", "catalog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(detRoot, "apps", "catalog", "models.go"), []byte(catalogProductModelsSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	detOpts := crudOpts
	detOpts.ProjectRoot = detRoot
	detOpts.Force = false
	if _, err := codegen.GenerateCRUD(detOpts); err != nil {
		t.Fatalf("determinism GenerateCRUD: %v", err)
	}
	for _, f := range crudRep.Files {
		a, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(detRoot, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("non-deterministic output in %s", f.Path)
		}
	}

	// Verify views_product.go uses unified views.NewResource with fail-closed Scope/Policy guards.
	viewsSrc, err := os.ReadFile(filepath.Join(dest, "apps/catalog/views_product.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(viewsSrc), "views.NewResource(") || !strings.Contains(string(viewsSrc), "accounts.WebPolicy[") || !strings.Contains(string(viewsSrc), "ProductScope") || !strings.Contains(string(viewsSrc), "ProductPolicy") {
		t.Fatal("generated views_product.go missing unified resource or fail-closed Scope/Policy guards")
	}

	// 3. codegen.GenerateComponent + codegen.GeneratePage.
	compRep, err := codegen.GenerateComponent(codegen.ComponentOptions{
		ProjectRoot: dest,
		Target:      "catalog:ProductCard",
		PropsSpec:   "Title:string,SKU:string,PriceCents:int64,Published:bool",
		SlotsSpec:   "Header,Children",
		Kind:        "card",
	})
	if err != nil {
		t.Fatalf("GenerateComponent: %v", err)
	}
	if len(compRep.Files) != 4 {
		t.Fatalf("GenerateComponent files = %d, want 4", len(compRep.Files))
	}

	pageRep, err := codegen.GeneratePage(codegen.PageOptions{
		ProjectRoot: dest,
		Target:      "catalog:CatalogPortal",
		Shell:       "app",
		Route:       "/catalog/portal",
	})
	if err != nil {
		t.Fatalf("GeneratePage: %v", err)
	}
	if len(pageRep.Files) != 4 {
		t.Fatalf("GeneratePage files = %d, want 4", len(pageRep.Files))
	}

	// Verify gofmt clean across all generated Go files.
	if out, err := exec.Command("gofmt", "-l", filepath.Join(dest, "apps", "catalog")).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("gofmt -l apps/catalog: %v\n%s", err, out)
	}

	// 4. Wire the generated catalog app into the temp project and run real PostgreSQL tests.
	if err := os.WriteFile(filepath.Join(dest, "apps/catalog/app.go"), []byte(catalogFullAppGoSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	appTestGo := `package catalog

import (
	"net/http"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

func TestIndex(t *testing.T) {
	t.Parallel()
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "catalog", Routes: URLs()}})
	apptest.NewClient(app).Get(t, "/catalog/").Status(t, http.StatusOK).JSON(t, ` + "`" + `{"app":"catalog"}` + "`" + `)
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps/catalog/app_test.go"), []byte(appTestGo), 0o644); err != nil {
		t.Fatal(err)
	}
	projectAppsGo := `package project

import (
	"example.com/catalogsite/apps/catalog"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/formsets"
	"gorm.io/gorm"
)

var _ = registerAppsWithDeps(InstalledAppsWithDeps)

func InstalledApps(db *gorm.DB) ([]cicadel.App, error) {
	return InstalledAppsWithDeps(Deps{DB: db})
}

func InstalledAppsWithDeps(deps Deps) ([]cicadel.App, error) {
	catApp, err := catalog.New(catalog.Deps{
		DB:       deps.DB,
		Accounts: deps.Accounts,
		Browser:  deps.Browser,
		Admin:    deps.Admin,
		API:      deps.API,
	})
	if err != nil {
		return nil, err
	}
	return []cicadel.App{formsets.App(), catApp}, nil
}
`
	if err := os.WriteFile(filepath.Join(dest, "project/apps.go"), []byte(projectAppsGo), 0o644); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"GOWORK=off",
		"CICADEL_DEBUG=true",
		"CICADEL_SECURE_COOKIES=false",
		"CICADEL_ALLOWED_HOSTS=localhost,127.0.0.1,testserver",
		"DATABASE_URL="+fixture.URL,
		"CICADEL_TEST_DATABASE_URL="+dsn,
	)
	runGo := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dest
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	runGo("mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel="+repoRoot,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(repoRoot, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(repoRoot, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(repoRoot, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(repoRoot, "contrib/accounts"),
	)
	runGo("mod", "tidy")
	runGo("run", "manage.go", "makemigrations", "catalog", "--name", "initial")
	runGo("run", "manage.go", "migrate")
	runGo("test", "-race", "-count=1", "./apps/catalog/...")
}
