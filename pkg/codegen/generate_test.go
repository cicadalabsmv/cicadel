package codegen_test

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/codegen"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/workflows"
	"github.com/cicadalabsmv/cicadel/internal/scaffold"
	"github.com/cicadalabsmv/cicadel/internal/verify"
)

func setupSampleApp(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	appDir := filepath.Join(root, "apps", "books")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	models := `package books

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
)

type Book struct {
	ID        int64     ` + "`gorm:\"primaryKey\"`" + `
	Title     string    ` + "`gorm:\"size:200;not null\"`" + `
	Author    string    ` + "`gorm:\"size:120;not null\"`" + `
	Pages     int       ` + "`gorm:\"not null\"`" + `
	Published bool
	Summary   string    ` + "`gorm:\"type:text\"`" + `
	Version   int64     ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Book) TableName() string { return "books_books" }

func Models() []cicadel.Model {
	return []cicadel.Model{cicadel.ModelOf[Book]("book", "books_books")}
}
`
	if err := os.WriteFile(filepath.Join(appDir, "models.go"), []byte(models), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGenerateCRUDDryRunForceAndJSON(t *testing.T) {
	t.Parallel()
	root := setupSampleApp(t)

	// DryRun creates no files on disk.
	dryOpts := codegen.DefaultCRUDOptions("books:Book")
	dryOpts.ProjectRoot = root
	dryOpts.Admin = true
	dryOpts.API = true
	dryOpts.Actions = []string{"publish", "archive"}
	dryOpts.DryRun = true

	dryReport, err := codegen.GenerateCRUD(dryOpts)
	if err != nil {
		t.Fatalf("GenerateCRUD dry-run: %v", err)
	}
	if !dryReport.DryRun || len(dryReport.Files) < 4 {
		t.Fatalf("unexpected dry-run report: %+v", dryReport)
	}
	if _, err := os.Stat(filepath.Join(root, "apps/books/views_book.go")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote views_book.go to disk")
	}

	var buf bytes.Buffer
	if err := dryReport.WriteJSON(&buf); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	var decoded codegen.GenerateReport
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("decode JSON report: %v\n%s", err, buf.String())
	}
	if decoded.Generator != "crud" || decoded.Target != "books:Book" || len(decoded.EditGuide) == 0 || len(decoded.NextCommands) == 0 {
		t.Fatalf("incomplete JSON report: %+v", decoded)
	}
	if !strings.Contains(dryReport.Format(), "Edit guide:") {
		t.Fatalf("Format() missing edit guide:\n%s", dryReport.Format())
	}

	// Real generation creates all files.
	opts := dryOpts
	opts.DryRun = false
	report, err := codegen.GenerateCRUD(opts)
	if err != nil {
		t.Fatalf("GenerateCRUD: %v", err)
	}
	for _, f := range report.Files {
		if f.Action != "created" {
			t.Errorf("expected created action for %s, got %s", f.Path, f.Action)
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(f.Path))); err != nil {
			t.Errorf("missing generated file %s: %v", f.Path, err)
		}
	}

	// Second run without Force skips existing files cleanly.
	sentinel := "package books\n\n// custom user edit\n"
	viewsPath := filepath.Join(root, "apps/books/views_book.go")
	if err := os.WriteFile(viewsPath, []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}
	skipReport, err := codegen.GenerateCRUD(opts)
	if err != nil {
		t.Fatalf("GenerateCRUD skip: %v", err)
	}
	for _, f := range skipReport.Files {
		if f.Action != "skipped" {
			t.Errorf("expected skipped action for %s, got %s", f.Path, f.Action)
		}
	}
	gotViews, _ := os.ReadFile(viewsPath)
	if string(gotViews) != sentinel {
		t.Fatalf("GenerateCRUD overwrote existing file without --force")
	}

	// With Force: true, files are updated.
	opts.Force = true
	forceReport, err := codegen.GenerateCRUD(opts)
	if err != nil {
		t.Fatalf("GenerateCRUD force: %v", err)
	}
	for _, f := range forceReport.Files {
		if f.Action != "updated" {
			t.Errorf("expected updated action for %s, got %s", f.Path, f.Action)
		}
	}
	gotViewsAfter, _ := os.ReadFile(viewsPath)
	if string(gotViewsAfter) == sentinel {
		t.Fatalf("GenerateCRUD --force did not update views_book.go")
	}
}

func TestGenerateCRUDUnifiedResourceAndFixes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	appDir := filepath.Join(root, "apps", "tasks")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	models := `package tasks

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
)

type Project struct {
	ID        int64     ` + "`gorm:\"primaryKey\"`" + `
	Name      string    ` + "`gorm:\"size:120;not null\"`" + `
	CreatedAt time.Time
}

type Task struct {
	ID        int64     ` + "`gorm:\"primaryKey\"`" + `
	OwnerID   int64     ` + "`gorm:\"not null\"`" + `
	ProjectID int64     ` + "`gorm:\"not null\"`" + `
	Project   Project
	Title     string    ` + "`gorm:\"type:varchar(200);not null\"`" + `
	Notes     string    ` + "`gorm:\"type:text;not null;default:''\"`" + `
	Done      bool      ` + "`gorm:\"not null;default:false\"`" + `
	Version   int       ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Project) TableName() string { return "tasks_projects" }
func (Task) TableName() string    { return "tasks_tasks" }

func Models() []cicadel.Model {
	return []cicadel.Model{
		cicadel.ModelOf[Project]("project", "tasks_projects"),
		cicadel.ModelOf[Task]("task", "tasks_tasks"),
	}
}
`
	if err := os.WriteFile(filepath.Join(appDir, "models.go"), []byte(models), 0o644); err != nil {
		t.Fatal(err)
	}

	// Multi-model target with --prefix must fail.
	badOpts := codegen.DefaultCRUDOptions("tasks:Project,Task")
	badOpts.ProjectRoot = root
	badOpts.Prefix = "/custom"
	if _, err := codegen.GenerateCRUD(badOpts); err == nil {
		t.Fatal("expected error when --prefix is combined with multiple models")
	}

	// Multi-model comma-separated target with admin, api, and multiple actions.
	opts := codegen.DefaultCRUDOptions("tasks:Project,Task")
	opts.ProjectRoot = root
	opts.Admin = true
	opts.API = true
	opts.Actions = []string{"complete,snooze"}
	report, err := codegen.GenerateCRUD(opts)
	if err != nil {
		t.Fatalf("GenerateCRUD multi-model: %v", err)
	}
	if report.Target != "tasks:Project,Task" {
		t.Fatalf("Target = %q, want tasks:Project,Task", report.Target)
	}
	if len(report.Files) != 8 {
		t.Fatalf("len(Files) = %d, want 8 (4 per model): %+v", len(report.Files), report.Files)
	}

	// Every generated Go file must parse cleanly.
	fset := token.NewFileSet()
	for _, f := range report.Files {
		full := filepath.Join(root, filepath.FromSlash(f.Path))
		if _, err := parser.ParseFile(fset, full, nil, parser.AllErrors); err != nil {
			t.Fatalf("generated file %s failed to parse: %v", f.Path, err)
		}
	}

	viewsSrcBytes, err := os.ReadFile(filepath.Join(appDir, "views_task.go"))
	if err != nil {
		t.Fatal(err)
	}
	viewsSrc := string(viewsSrcBytes)
	for _, want := range []string{
		"views.NewResource(views.ResourceConfig[Task]{",
		`VersionField: "Version"`,
		"Searchable: true",
		"Filterable: true",
		"Sortable: true",
		`Name:       "complete"`,
		`Name:       "snooze"`,
		`"gorm.io/gorm/clause"`,
		"item.Version++",
		"tx.Omit(clause.Associations).Save(item).Error",
	} {
		if !strings.Contains(viewsSrc, want) {
			t.Errorf("views_task.go missing %q", want)
		}
	}
	if strings.Contains(viewsSrc, "return tx.Save(item).Error") {
		t.Errorf("views_task.go custom action must use tx.Omit(clause.Associations).Save(item)")
	}
	// OwnerID and Version must not appear as editable form fields.
	if strings.Contains(viewsSrc, `Name:  "OwnerID"`) || strings.Contains(viewsSrc, `Name:  "Version"`) {
		t.Errorf("views_task.go should exclude OwnerID and Version from editable fields")
	}
	// Notes has default:'' so it must not be marked Required: true.
	notesIdx := strings.Index(viewsSrc, `"Notes"`)
	if notesIdx < 0 {
		t.Fatal("views_task.go missing Notes field")
	}
	notesBlock := viewsSrc[notesIdx:min(len(viewsSrc), notesIdx+220)]
	if strings.Contains(notesBlock, "Required: true") {
		t.Errorf("Notes field with default:'' should not be Required: true:\n%s", notesBlock)
	}

	// Admin uses admin.RegisterResource bridge.
	adminSrcBytes, err := os.ReadFile(filepath.Join(appDir, "admin_task.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(adminSrcBytes), "admin.RegisterResource(site, res,") {
		t.Errorf("admin_task.go should use admin.RegisterResource bridge")
	}

	// API uses api.RegisterWebResource bridge, pointer DTO fields for PATCH zero-value clearing,
	// excludes OwnerID/Version from TaskInput, and never clobbers registry authenticators.
	apiSrcBytes, err := os.ReadFile(filepath.Join(appDir, "api_task.go"))
	if err != nil {
		t.Fatal(err)
	}
	apiSrc := string(apiSrcBytes)
	if !strings.Contains(apiSrc, "api.RegisterWebResource(registry, res,") {
		t.Errorf("api_task.go should use api.RegisterWebResource bridge")
	}
	if strings.Contains(apiSrc, "SetAuthenticators(") {
		t.Errorf("api_task.go must not call SetAuthenticators (clobbers deps.API authenticators):\n%s", apiSrc)
	}
	if strings.Contains(apiSrc, "if db == nil {") {
		t.Errorf("api_task.go must not skip offline registration when db == nil:\n%s", apiSrc)
	}
	inputStart := strings.Index(apiSrc, "type TaskInput struct")
	inputEnd := strings.Index(apiSrc, "type TaskOutput struct")
	if inputStart < 0 || inputEnd < inputStart {
		t.Fatalf("missing TaskInput/TaskOutput in api_task.go")
	}
	inputStruct := apiSrc[inputStart:inputEnd]
	if strings.Contains(inputStruct, "OwnerID") || strings.Contains(inputStruct, "Version") {
		t.Errorf("TaskInput should exclude OwnerID and Version:\n%s", inputStruct)
	}
	for _, want := range []string{
		"Title     *string",
		"Notes     *string",
		"Done      *bool",
		"ProjectID *int64",
	} {
		if !strings.Contains(inputStruct, want) {
			t.Errorf("TaskInput should use pointer fields for PATCH zero-value clearing; missing %q:\n%s", want, inputStruct)
		}
	}
	if !strings.Contains(apiSrc, "if in.Done != nil {\n\t\t\t\tm.Done = *in.Done") ||
		!strings.Contains(apiSrc, "if in.Notes != nil {\n\t\t\t\tm.Notes = *in.Notes") {
		t.Errorf("api_task.go Apply should dereference pointer fields so false/\"\"/0 can be patched:\n%s", apiSrc)
	}
	if strings.Contains(inputStruct, "Notes") && strings.Contains(inputStruct[strings.Index(inputStruct, "Notes"):], `api:"required`) {
		// Check only the Notes line itself
		for _, line := range strings.Split(inputStruct, "\n") {
			if strings.Contains(line, "Notes") && strings.Contains(line, "required") {
				t.Errorf("TaskInput.Notes with default:'' should not be required: %s", line)
			}
		}
	}

	// Edit guide must point to single-point wiring in project/apps.go (InstalledAppsWithDeps).
	var guideText strings.Builder
	for _, h := range report.EditGuide {
		guideText.WriteString(h.File + " " + h.Section + ": " + h.Instruction + "\n")
	}
	guideStr := guideText.String()
	for _, want := range []string{"project/apps.go", "InstalledAppsWithDeps(deps Deps)", "deps.Admin", "deps.API"} {
		if !strings.Contains(guideStr, want) {
			t.Errorf("edit_guide missing %q:\n%s", want, guideStr)
		}
	}
	for _, forbidden := range []string{"project/admin.go", "project/api.go"} {
		if strings.Contains(guideStr, forbidden) {
			t.Errorf("edit_guide still references legacy %q:\n%s", forbidden, guideStr)
		}
	}

	// Generated test includes both Project and Task in migrations, wraps each action in t.Run,
	// uses accountstest.NewService, and marks FK sample placeholders with TODO(codegen).
	testSrcBytes, err := os.ReadFile(filepath.Join(appDir, "task_crud_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	testSrc := string(testSrcBytes)
	for _, want := range []string{
		"Project{}, Task{}",
		`cicadel.ModelOf[Project]("project", "tasks_projects")`,
		`cicadel.ModelOf[Task]("task", "tasks_tasks")`,
		`t.Run("action_complete",`,
		`t.Run("action_snooze",`,
		"accountstest.NewService(t, db)",
		"TODO(codegen): replace with a seeded foreign-key ID",
	} {
		if !strings.Contains(testSrc, want) {
			t.Errorf("task_crud_test.go missing %q", want)
		}
	}
}

func TestGenerateComponentAndPageOptions(t *testing.T) {
	t.Parallel()
	root := setupSampleApp(t)

	for _, kind := range []string{"default", "card", "table", "form", "modal", "page"} {
		name := "Item" + strings.ToUpper(kind[:1]) + kind[1:]
		rep, err := codegen.GenerateComponent(codegen.ComponentOptions{
			ProjectRoot: root,
			Target:      "books:" + name,
			PropsSpec:   "Title:string,Count:int,Active:bool",
			SlotsSpec:   "Header,Children",
			Kind:        kind,
		})
		if err != nil {
			t.Fatalf("GenerateComponent(%s): %v", kind, err)
		}
		if len(rep.Files) != 4 {
			t.Fatalf("GenerateComponent(%s) files = %d, want 4", kind, len(rep.Files))
		}
	}

	if _, err := codegen.GenerateComponent(codegen.ComponentOptions{
		ProjectRoot: root,
		Target:      "books:BadComp",
		Kind:        "unknown",
	}); err == nil {
		t.Fatal("expected error for unknown component kind")
	}

	for _, shell := range []string{"app", "auth", "marketing"} {
		name := "Home" + strings.ToUpper(shell[:1]) + shell[1:]
		rep, err := codegen.GeneratePage(codegen.PageOptions{
			ProjectRoot: root,
			Target:      "books:" + name,
			Shell:       shell,
			Route:       "/books/" + shell,
		})
		if err != nil {
			t.Fatalf("GeneratePage(%s): %v", shell, err)
		}
		if len(rep.Files) != 4 {
			t.Fatalf("GeneratePage(%s) files = %d, want 4", shell, len(rep.Files))
		}
		pageGoPath := filepath.Join(root, "apps", "books", "page_home_"+shell+".go")
		pageGoBytes, err := os.ReadFile(pageGoPath)
		if err != nil {
			t.Fatalf("read %s: %v", pageGoPath, err)
		}
		if !strings.Contains(string(pageGoBytes), `w.Header().Set("Cache-Control", "no-store")`) {
			t.Errorf("generated %s page handler missing Cache-Control: no-store:\n%s", shell, string(pageGoBytes))
		}
		if !strings.Contains(string(pageGoBytes), `urls.LoginNotRequired`) {
			t.Errorf("generated %s page route missing LoginNotRequired comment:\n%s", shell, string(pageGoBytes))
		}
		if len(rep.EditGuide) == 0 || !strings.Contains(rep.EditGuide[0].Instruction, "urls.LoginNotRequired") {
			t.Errorf("generated %s page edit guide missing urls.LoginNotRequired hint: %+v", shell, rep.EditGuide)
		}
		pageTestPath := filepath.Join(root, "apps", "books", "page_home_"+shell+"_test.go")
		pageTestBytes, err := os.ReadFile(pageTestPath)
		if err != nil {
			t.Fatalf("read %s: %v", pageTestPath, err)
		}
		if !strings.Contains(string(pageTestBytes), `Header(t, "Cache-Control", "no-store")`) {
			t.Errorf("generated %s page test missing Cache-Control assertion:\n%s", shell, string(pageTestBytes))
		}
	}

	if _, err := codegen.GeneratePage(codegen.PageOptions{
		ProjectRoot: root,
		Target:      "books:BadPage",
		Shell:       "invalid",
	}); err == nil {
		t.Fatal("expected error for unknown page shell")
	}
}

func TestEndToEndGeneratedProjectCRUDAndVerify(t *testing.T) {
	dsn := apptest.RequireEnv(t, "CICADEL_TEST_DATABASE_URL")
	fixture := postgres.New(t)

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "e2eapp")

	// Build the cicadel CLI binary and test the full CLI workflow end-to-end.
	cli := filepath.Join(t.TempDir(), "cicadel")
	buildCLI := exec.CommandContext(t.Context(), "go", "build", "-o", cli, "./cmd/cicadel")
	buildCLI.Dir = repoRoot
	if out, err := buildCLI.CombinedOutput(); err != nil {
		t.Fatalf("build cicadel CLI: %v\n%s", err, out)
	}

	runCLI := func(dir string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), cli, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cicadel %v: %v\n%s", args, err, out)
		}
		return out
	}

	runCLI(repoRoot, "startproject", dest, "example.com/bookshop")
	runCLI(dest, "startapp", "books")

	// Author two models (Author + Book) in apps/books/models.go to verify multi-model generation.
	bookModels := `package books

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
)

type Author struct {
	ID        int64  ` + "`gorm:\"primaryKey\"`" + `
	Name      string ` + "`gorm:\"size:120;not null\"`" + `
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Book struct {
	ID        int64  ` + "`gorm:\"primaryKey\"`" + `
	Title     string ` + "`gorm:\"size:200;not null\"`" + `
	Author    string ` + "`gorm:\"size:120;not null\"`" + `
	Pages     int    ` + "`gorm:\"not null\"`" + `
	Rating    int    ` + "`gorm:\"not null;default:0\"`" + `
	Published bool
	Summary   string ` + "`gorm:\"type:text\"`" + `
	Version   int64  ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Author) TableName() string { return "books_authors" }
func (Book) TableName() string   { return "books_books" }

func Models() []cicadel.Model {
	return []cicadel.Model{
		cicadel.ModelOf[Author]("author", "books_authors"),
		cicadel.ModelOf[Book]("book", "books_books"),
	}
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps/books/models.go"), []byte(bookModels), 0o644); err != nil {
		t.Fatal(err)
	}

	// Run cicadel generate crud for TWO models in the same app, plus component and page via CLI with --json.
	crudJSON := runCLI(dest, "generate", "crud", "books:Author,Book", "--admin", "--api", "--actions", "publish", "--tests", "--json")
	var crudRep codegen.GenerateReport
	if err := json.Unmarshal(crudJSON, &crudRep); err != nil {
		t.Fatalf("decode crud JSON: %v\n%s", err, crudJSON)
	}
	if crudRep.Generator != "crud" || len(crudRep.Files) != 8 {
		t.Fatalf("unexpected crud report: %+v", crudRep)
	}

	compJSON := runCLI(dest, "generate", "component", "books:BookCard", "--props", "Title:string,Pages:int,Published:bool", "--slots", "Header,Children", "--kind", "card", "--json")
	var compRep codegen.GenerateReport
	if err := json.Unmarshal(compJSON, &compRep); err != nil {
		t.Fatalf("decode component JSON: %v\n%s", err, compJSON)
	}

	pageJSON := runCLI(dest, "generate", "page", "books:Catalog", "--shell", "app", "--route", "/books/catalog", "--json")
	var pageRep codegen.GenerateReport
	if err := json.Unmarshal(pageJSON, &pageRep); err != nil {
		t.Fatalf("decode page JSON: %v\n%s", err, pageJSON)
	}

	// Wire generated routes/admin/API cleanly in apps/books/app.go via single-point project.Deps.
	appGo := `package books

import (
	"embed"
	"io/fs"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/accounts"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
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
		for _, fn := range []func() ([]urls.Route, error){
			func() ([]urls.Route, error) {
				return AuthorURLs(AuthorCRUDConfig{
					DB:        deps.DB,
					Service:   deps.Accounts,
					Browser:   deps.Browser,
					CSRFToken: deps.Browser.CSRFToken,
				})
			},
			func() ([]urls.Route, error) {
				return BookURLs(BookCRUDConfig{
					DB:        deps.DB,
					Service:   deps.Accounts,
					Browser:   deps.Browser,
					CSRFToken: deps.Browser.CSRFToken,
				})
			},
		} {
			r, err := fn()
			if err != nil {
				return cicadel.App{}, err
			}
			routes = append(routes, r...)
		}
		routes = append(routes, CatalogPageRoute(CatalogPageConfig{CSRFToken: deps.Browser.CSRFToken}))
		mw = append(mw, deps.Browser.Middleware)
	}
	if deps.Admin != nil && deps.DB != nil {
		if err := RegisterAuthorAdmin(deps.Admin, deps.DB, deps.Accounts); err != nil {
			return cicadel.App{}, err
		}
		if err := RegisterBookAdmin(deps.Admin, deps.DB, deps.Accounts); err != nil {
			return cicadel.App{}, err
		}
	}
	if deps.API != nil {
		if err := RegisterAuthorAPI(deps.API, deps.DB, deps.Accounts); err != nil {
			return cicadel.App{}, err
		}
		if err := RegisterBookAPI(deps.API, deps.DB, deps.Accounts); err != nil {
			return cicadel.App{}, err
		}
	}
	return cicadel.App{
		Name:               "books",
		Routes:             routes,
		Middleware:         mw,
		Migrations:         source,
		MigrationDirectory: "apps/books/migrations",
		Models:             Models(),
		Permissions: []cicadel.Permission{
			{Model: "books_author", Action: "publish"},
			{Model: "books_book", Action: "publish"},
		},
		Static: files,
	}, nil
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps/books/app.go"), []byte(appGo), 0o644); err != nil {
		t.Fatal(err)
	}
	appTestGo := `package books

import (
	"net/http"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

func TestIndex(t *testing.T) {
	t.Parallel()
	app := apptest.New(t, apptest.Settings(), []cicadel.App{{Name: "books", Routes: URLs()}})
	apptest.NewClient(app).Get(t, "/books/").Status(t, http.StatusOK).JSON(t, ` + "`" + `{"app":"books"}` + "`" + `)
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps/books/app_test.go"), []byte(appTestGo), 0o644); err != nil {
		t.Fatal(err)
	}

	// Verify multi-model API registration preserves cookie auth and PATCH clears zero values ("", false, 0).
	apiPatchTestGo := `package books_test

import (
	"net/http"
	"strconv"
	"testing"

	"example.com/bookshop/apps/books"
	"example.com/bookshop/project"
	"github.com/cicadalabsmv/cicadel/contrib/accounts/accountstest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
)

func TestMultiModelAPIAndPatchZeroValues(t *testing.T) {
	h := apptest.StartProject(t, project.Build)
	svc := accountstest.NewService(t, h.DB)

	browserClient := h.NewClient()
	user := accountstest.CreateAndLogin(
		t,
		browserClient,
		svc,
		"editor@example.test",
		"strong-password-1",
		"books_author.view", "books_author.add",
		"books_book.view", "books_book.add", "books_book.change",
	)
	token := accountstest.TokenFor(t, svc, &user,
		"books_author.view", "books_author.add",
		"books_book.view", "books_book.add", "books_book.change",
	)

	// Browser cookie auth must still work (not clobbered by per-model Register*API).
	browserClient.Request(t, http.MethodGet, "/api/v1/books-authors/", nil, http.Header{"Accept": {"application/json"}}).Status(t, http.StatusOK)
	browserClient.Request(t, http.MethodGet, "/api/v1/books/", nil, http.Header{"Accept": {"application/json"}}).Status(t, http.StatusOK)

	// Create a Book with non-zero optional fields, then PATCH them to "", false, and 0.
	apiClient := h.NewClient()
	title := "Initial Title"
	author := "Ada"
	pages := 320
	rating := 5
	published := true
	summary := "Non-empty summary"
	created := apptest.JSONRequest[books.BookOutput](t, apiClient, http.MethodPost, "/api/v1/books/", books.BookInput{
		Title:     &title,
		Author:    &author,
		Pages:     &pages,
		Rating:    &rating,
		Published: &published,
		Summary:   &summary,
	}, token)
	created.Status(t, http.StatusCreated)
	if !created.Value.Published || created.Value.Rating != 5 || created.Value.Summary != "Non-empty summary" {
		t.Fatalf("unexpected created book: %+v", created.Value)
	}

	emptySummary := ""
	notPublished := false
	zeroRating := 0
	detailPath := "/api/v1/books/" + strconv.FormatInt(created.Value.ID, 10) + "/"
	patched := apptest.JSONRequest[books.BookOutput](t, apiClient, http.MethodPatch, detailPath, books.BookInput{
		Summary:   &emptySummary,
		Published: &notPublished,
		Rating:    &zeroRating,
	}, token)
	patched.Status(t, http.StatusOK)
	if patched.Value.Title != "Initial Title" || patched.Value.Pages != 320 {
		t.Fatalf("omitted PATCH fields were unexpectedly modified: %+v", patched.Value)
	}
	if patched.Value.Summary != "" || patched.Value.Published || patched.Value.Rating != 0 {
		t.Fatalf("PATCH failed to clear zero values: %+v", patched.Value)
	}
}
`
	if err := os.WriteFile(filepath.Join(dest, "apps/books/api_patch_test.go"), []byte(apiPatchTestGo), 0o644); err != nil {
		t.Fatal(err)
	}

	// Single-point wiring in project/apps.go only (no edits to project/admin.go or project/api.go).
	projectAppsGo := `package project

import (
	"example.com/bookshop/apps/books"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/contrib/formsets"
	"gorm.io/gorm"
)

var _ = registerAppsWithDeps(InstalledAppsWithDeps)

func InstalledApps(db *gorm.DB) ([]cicadel.App, error) {
	return InstalledAppsWithDeps(Deps{DB: db})
}

func InstalledAppsWithDeps(deps Deps) ([]cicadel.App, error) {
	booksApp, err := books.New(books.Deps{
		DB:       deps.DB,
		Accounts: deps.Accounts,
		Browser:  deps.Browser,
		Admin:    deps.Admin,
		API:      deps.API,
	})
	if err != nil {
		return nil, err
	}
	return []cicadel.App{formsets.App(), booksApp}, nil
}
`
	if err := os.WriteFile(filepath.Join(dest, "project/apps.go"), []byte(projectAppsGo), 0o644); err != nil {
		t.Fatal(err)
	}

	// Ensure generated project uses local repository module replacements.
	env := append(os.Environ(),
		"GOWORK=off",
		"CICADEL_DEBUG=true",
		"CICADEL_SECURE_COOKIES=false",
		"CICADEL_ALLOWED_HOSTS=localhost,127.0.0.1,testserver",
		"DATABASE_URL="+fixture.URL,
		"CICADEL_TEST_DATABASE_URL="+dsn,
	)
	runGo := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...)
		cmd.Dir = dest
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %v failed: %v\n%s", args, err, out)
		}
		return out
	}

	runGo("mod", "edit",
		"-replace=github.com/cicadalabsmv/cicadel="+repoRoot,
		"-replace=github.com/cicadalabsmv/cicadel/contrib/migrations="+filepath.Join(repoRoot, "contrib/migrations"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/querygen="+filepath.Join(repoRoot, "contrib/querygen"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/formsets="+filepath.Join(repoRoot, "contrib/formsets"),
		"-replace=github.com/cicadalabsmv/cicadel/contrib/accounts="+filepath.Join(repoRoot, "contrib/accounts"),
	)
	runGo("mod", "tidy")

	// Verify generated code is gofmt-clean.
	if out, err := exec.Command("gofmt", "-l", filepath.Join(dest, "apps/books")).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("gofmt -l apps/books: %v\n%s", err, out)
	}

	// Generate and apply PostgreSQL migrations.
	runGo("run", "manage.go", "makemigrations", "books", "--name", "initial")
	runGo("run", "manage.go", "migrate")

	// Run go test -race ./... across the generated project.
	runGo("test", "-race", "-count=1", "./...")

	// Run cicadel verify --json on the generated project (use verify.Run inside dest with env).
	t.Setenv("GOWORK", "off")
	t.Setenv("CICADEL_DEBUG", "true")
	t.Setenv("CICADEL_SECURE_COOKIES", "false")
	t.Setenv("CICADEL_ALLOWED_HOSTS", "localhost,127.0.0.1,testserver")
	t.Setenv("DATABASE_URL", fixture.URL)
	t.Setenv("CICADEL_TEST_DATABASE_URL", dsn)
	_ = scaffold.Project // ensure scaffold package link remains valid

	verReport, err := verify.Run(t.Context(), verify.Options{
		Dir: dest,
	})
	if err != nil {
		t.Fatalf("verify.Run: %v", err)
	}
	if !verReport.OK {
		t.Fatalf("verify.Run failed: %+v", verReport)
	}
}

func TestGeneratedCRUDAndPagePassWorkflowsCheck(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	appDir := filepath.Join(root, "apps", "books")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	models := `package books

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
)

type Author struct {
	ID        int64  ` + "`gorm:\"primaryKey\"`" + `
	Name      string ` + "`gorm:\"size:120;not null\"`" + `
	CreatedAt time.Time
}

type Book struct {
	ID        int64  ` + "`gorm:\"primaryKey\"`" + `
	Title     string ` + "`gorm:\"size:200;not null\"`" + `
	Published bool
	Version   int64 ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt time.Time
}

func (Author) TableName() string { return "books_authors" }
func (Book) TableName() string   { return "books_books" }

func Models() []cicadel.Model {
	return []cicadel.Model{
		cicadel.ModelOf[Author]("author", "books_authors"),
		cicadel.ModelOf[Book]("book", "books_books"),
	}
}
`
	if err := os.WriteFile(filepath.Join(appDir, "models.go"), []byte(models), 0o644); err != nil {
		t.Fatal(err)
	}

	// Generate multi-model CRUD with admin, api, actions, and tests.
	crudOpts := codegen.DefaultCRUDOptions("books:Author,Book")
	crudOpts.ProjectRoot = root
	crudOpts.Admin = true
	crudOpts.API = true
	crudOpts.Actions = []string{"publish"}
	crudRep, err := codegen.GenerateCRUD(crudOpts)
	if err != nil {
		t.Fatalf("GenerateCRUD: %v", err)
	}
	foundWorkflowsCmd := false
	for _, cmd := range crudRep.NextCommands {
		if strings.Contains(cmd, "cicadel workflows generate") {
			foundWorkflowsCmd = true
			break
		}
	}
	if !foundWorkflowsCmd {
		t.Errorf("GenerateCRUD NextCommands missing cicadel workflows generate: %v", crudRep.NextCommands)
	}

	// Generate pages for all 3 shells (app -> member, auth/marketing -> public + LoginNotRequired).
	for _, tc := range []struct {
		name  string
		shell string
		route string
		role  string
	}{
		{name: "Dashboard", shell: "app", route: "/books/dashboard", role: "member"},
		{name: "SignIn", shell: "auth", route: "/books/signin", role: "public"},
		{name: "Landing", shell: "marketing", route: "/books/landing", role: "public"},
	} {
		if _, err := codegen.GeneratePage(codegen.PageOptions{
			ProjectRoot: root,
			Target:      "books:" + tc.name,
			Shell:       tc.shell,
			Route:       tc.route,
		}); err != nil {
			t.Fatalf("GeneratePage(%s): %v", tc.shell, err)
		}
	}

	// All generated Go files must be gofmt-clean.
	if out, err := exec.Command("gofmt", "-l", appDir).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("gofmt -l apps/books: %s %v", out, err)
	}

	// Strict workflows.Check must pass with zero errors and zero warnings.
	checkRep, err := workflows.Check(workflows.CheckOptions{
		Dir:    root,
		Strict: true,
	})
	if err != nil {
		t.Fatalf("workflows.Check: %v", err)
	}
	if !checkRep.OK || checkRep.Summary.Errors != 0 || checkRep.Summary.Warnings != 0 {
		t.Fatalf("workflows.Check failed: ok=%v summary=%+v findings=%+v", checkRep.OK, checkRep.Summary, checkRep.Findings)
	}
	// Expect 2 CRUD workflows + 3 page workflows = 5 total, all with full E2E coverage.
	if checkRep.Summary.Workflows != 5 || checkRep.Summary.CoverageFull != 5 {
		t.Fatalf("unexpected workflow summary: %+v", checkRep.Summary)
	}

	// Also verify inline-bridge CRUD (--views=false --admin --api --tests=false) passes workflows.Check cleanly.
	bridgeRoot := setupSampleApp(t)
	if _, err := codegen.GenerateCRUD(codegen.CRUDOptions{
		ProjectRoot: bridgeRoot,
		Target:      "books:Book",
		Views:       false,
		Admin:       true,
		API:         true,
		Tests:       false,
	}); err != nil {
		t.Fatalf("GenerateCRUD inline bridge: %v", err)
	}
	bridgeRep, err := workflows.Check(workflows.CheckOptions{
		Dir:    bridgeRoot,
		Strict: true,
	})
	if err != nil {
		t.Fatalf("workflows.Check(bridge): %v", err)
	}
	if !bridgeRep.OK || bridgeRep.Summary.Errors != 0 || bridgeRep.Summary.Warnings != 0 {
		t.Fatalf("workflows.Check(bridge) failed: ok=%v summary=%+v findings=%+v", bridgeRep.OK, bridgeRep.Summary, bridgeRep.Findings)
	}
}

func TestGenerateCRUDAndPageAutoRefreshWorkflowCatalog(t *testing.T) {
	t.Parallel()
	root := setupSampleApp(t)

	// Seed an existing agentdocs/workflows catalog directory as startproject does.
	if _, err := workflows.Generate(workflows.GenerateOptions{Dir: root}); err != nil {
		t.Fatalf("initial workflows.Generate: %v", err)
	}
	readmePath := filepath.Join(root, "agentdocs", "workflows", "README.md")
	initialReadme, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("read initial README.md: %v", err)
	}

	// Dry-run must NOT touch agentdocs/workflows.
	dryOpts := codegen.DefaultCRUDOptions("books:Book")
	dryOpts.ProjectRoot = root
	dryOpts.DryRun = true
	if _, err := codegen.GenerateCRUD(dryOpts); err != nil {
		t.Fatalf("GenerateCRUD dry-run: %v", err)
	}
	afterDryReadme, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterDryReadme) != string(initialReadme) {
		t.Fatal("GenerateCRUD dry-run modified agentdocs/workflows/README.md")
	}

	// Real GenerateCRUD refreshes agentdocs/workflows automatically so strict CheckDocs passes immediately.
	crudOpts := codegen.DefaultCRUDOptions("books:Book")
	crudOpts.ProjectRoot = root
	crudRep, err := codegen.GenerateCRUD(crudOpts)
	if err != nil {
		t.Fatalf("GenerateCRUD: %v", err)
	}
	if !strings.Contains(strings.Join(crudRep.Notes, "\n"), "refreshed workflow catalog:") {
		t.Errorf("expected GenerateCRUD notes to record workflow catalog refresh, got: %v", crudRep.Notes)
	}
	checkAfterCRUD, err := workflows.Check(workflows.CheckOptions{
		Dir:       root,
		Strict:    true,
		CheckDocs: true,
	})
	if err != nil {
		t.Fatalf("workflows.Check after GenerateCRUD: %v", err)
	}
	if !checkAfterCRUD.OK || checkAfterCRUD.Summary.Errors != 0 || checkAfterCRUD.Summary.Warnings != 0 {
		t.Fatalf("expected strict workflows.Check with CheckDocs=true to pass right after GenerateCRUD, got: ok=%v summary=%+v findings=%+v",
			checkAfterCRUD.OK, checkAfterCRUD.Summary, checkAfterCRUD.Findings)
	}

	// Real GeneratePage (adding a new public role) also refreshes agentdocs/workflows automatically.
	pageRep, err := codegen.GeneratePage(codegen.PageOptions{
		ProjectRoot: root,
		Target:      "books:Landing",
		Shell:       "marketing",
		Route:       "/books/landing",
	})
	if err != nil {
		t.Fatalf("GeneratePage: %v", err)
	}
	if !strings.Contains(strings.Join(pageRep.Notes, "\n"), "refreshed workflow catalog:") {
		t.Errorf("expected GeneratePage notes to record workflow catalog refresh, got: %v", pageRep.Notes)
	}
	if _, err := os.Stat(filepath.Join(root, "agentdocs", "workflows", "public.md")); err != nil {
		t.Fatalf("expected GeneratePage to auto-create agentdocs/workflows/public.md: %v", err)
	}
	checkAfterPage, err := workflows.Check(workflows.CheckOptions{
		Dir:       root,
		Strict:    true,
		CheckDocs: true,
	})
	if err != nil {
		t.Fatalf("workflows.Check after GeneratePage: %v", err)
	}
	if !checkAfterPage.OK || checkAfterPage.Summary.Errors != 0 || checkAfterPage.Summary.Warnings != 0 {
		t.Fatalf("expected strict workflows.Check with CheckDocs=true to pass right after GeneratePage, got: ok=%v summary=%+v findings=%+v",
			checkAfterPage.OK, checkAfterPage.Summary, checkAfterPage.Findings)
	}
}
