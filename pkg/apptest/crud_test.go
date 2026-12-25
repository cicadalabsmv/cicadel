package apptest_test

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type crudTask struct {
	ID      int64  `gorm:"primaryKey"`
	Title   string `gorm:"type:varchar(120);not null"`
	Notes   string `gorm:"type:text;not null;default:''"`
	Version int64  `gorm:"not null;default:1"`
}

func (crudTask) TableName() string { return "crud_test_tasks" }

func buildCRUDTestApp(t *testing.T, db *gorm.DB, sessions *security.Sessions) *cicadel.Application {
	t.Helper()
	migDir := filepath.Join(t.TempDir(), "tasks")
	if _, err := migrations.Generate(migrations.Definition{
		Name:      "tasks",
		Directory: migDir,
		Models:    []any{crudTask{}},
	}, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	migApp := cicadel.App{
		Name:       "tasks",
		Migrations: os.DirFS(migDir),
		Models:     []cicadel.Model{cicadel.ModelOf[crudTask]("task", "crud_test_tasks")},
	}
	apptest.Migrate(t, db, migApp)

	role := func(r *http.Request) string {
		v, _ := sessions.Get(r.Context(), "role").(string)
		return v
	}
	allowList := func(r *http.Request) bool { return role(r) == "admin" }
	allowObj := func(r *http.Request, _ *crudTask) bool { return role(r) == "admin" }
	requireAuth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if role(r) == "" {
				_ = response.Redirect(w, r, "/accounts/login?next="+url.QueryEscape(r.URL.RequestURI()))
				return
			}
			next(w, r)
		}
	}

	formCfg := model.Config[crudTask]{
		VersionField: "Version",
		Fields: []model.Field{
			{Name: "Title", Required: true, MaxRunes: 120},
			{Name: "Notes", MaxRunes: 1000},
		},
	}

	renderForm := func(title string) func(http.ResponseWriter, *http.Request, int, views.FormState[crudTask]) error {
		return func(w http.ResponseWriter, r *http.Request, status int, state views.FormState[crudTask]) error {
			csrf := sessions.CSRFToken(r.Context())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_, err := fmt.Fprintf(w,
				`<!doctype html><html><head><title>%s</title></head><body>`+
					`<form method="post">`+
					`<input type="hidden" name="csrf_token" value="%s">`+
					`<input type="hidden" name="_version" value="%s">`+
					`<input type="text" name="title" value="%s">`+
					`<textarea name="notes">%s</textarea>`+
					`</form></body></html>`,
				html.EscapeString(title),
				html.EscapeString(csrf),
				html.EscapeString(state.Version),
				html.EscapeString(state.Values.Get("title")),
				html.EscapeString(state.Values.Get("notes")),
			)
			return err
		}
	}

	noopScope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }

	listH, err := views.List[crudTask](views.ListConfig[crudTask]{
		DB:         db,
		Scope:      noopScope,
		Authorize:  allowList,
		Pagination: paginate.Options{PerPage: 20},
		Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[crudTask]) error {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			var links strings.Builder
			for _, item := range page.Items {
				fmt.Fprintf(&links, `<a href="/tasks/%d">%s</a>`, item.ID, html.EscapeString(item.Title))
			}
			_, err := fmt.Fprintf(w, `<!doctype html><html><head><title>Tasks</title></head><body><a href="/tasks/new">New</a>%s</body></html>`, links.String())
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	detailH, err := views.Detail[crudTask](views.DetailConfig[crudTask]{
		DB:        db,
		Scope:     noopScope,
		Authorize: allowObj,
		Render: func(w http.ResponseWriter, r *http.Request, item *crudTask) error {
			csrf := sessions.CSRFToken(r.Context())
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, err := fmt.Fprintf(w,
				`<!doctype html><html><head><title>%s</title></head><body>`+
					`<h1>%s</h1><p>%s</p>`+
					`<a href="/tasks/%d/edit">Edit</a>`+
					`<form method="post" action="/tasks/%d/delete"><input type="hidden" name="csrf_token" value="%s"></form>`+
					`</body></html>`,
				html.EscapeString(item.Title),
				html.EscapeString(item.Title),
				html.EscapeString(item.Notes),
				item.ID,
				item.ID,
				html.EscapeString(csrf),
			)
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	createH, err := views.Create[crudTask](views.CreateConfig[crudTask]{
		DB:           db,
		Form:         formCfg,
		Authorize:    allowObj,
		SuccessURL:   func(_ *http.Request, item *crudTask) string { return fmt.Sprintf("/tasks/%d", item.ID) },
		FlashSuccess: "Task created.",
		Render:       renderForm("New Task"),
	})
	if err != nil {
		t.Fatal(err)
	}

	updateH, err := views.Update[crudTask](views.UpdateConfig[crudTask]{
		DB:           db,
		Scope:        noopScope,
		Form:         formCfg,
		Authorize:    allowObj,
		SuccessURL:   func(_ *http.Request, item *crudTask) string { return fmt.Sprintf("/tasks/%d", item.ID) },
		FlashSuccess: "Task updated.",
		Render:       renderForm("Edit Task"),
	})
	if err != nil {
		t.Fatal(err)
	}

	deleteH, err := views.Delete[crudTask](views.DeleteConfig[crudTask]{
		DB:           db,
		Scope:        noopScope,
		VersionField: "Version",
		Authorize:    allowObj,
		SuccessURL:   func(*http.Request, *crudTask) string { return "/tasks/" },
		FlashSuccess: "Task deleted.",
	})
	if err != nil {
		t.Fatal(err)
	}

	messages := flash.New(sessions)
	return apptest.New(t, apptest.Settings(), []cicadel.App{{
		Name: "tasks",
		Routes: []urls.Route{
			urls.Path("POST", "/test-login", "test_login", func(w http.ResponseWriter, r *http.Request) {
				sessions.Put(r.Context(), "role", r.FormValue("role"))
				w.WriteHeader(http.StatusNoContent)
			}),
			urls.Path("GET", "/accounts/login", "login", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>Login</title></head><body><form method="post"><input type="hidden" name="csrf_token" value="%s"></form></body></html>`, sessions.CSRFToken(r.Context()))
			}),
			urls.Path("GET", "/tasks/", "tasks:list", requireAuth(listH)),
			urls.Path("GET", "/tasks/new", "tasks:new", requireAuth(createH)),
			urls.Path("POST", "/tasks/new", "tasks:create", requireAuth(createH)),
			urls.Path("GET", "/tasks/{id:int}", "tasks:detail", requireAuth(detailH)),
			urls.Path("GET", "/tasks/{id:int}/edit", "tasks:edit", requireAuth(updateH)),
			urls.Path("POST", "/tasks/{id:int}/edit", "tasks:update", requireAuth(updateH)),
			urls.Path("GET", "/tasks/{id:int}/delete", "tasks:delete_get", requireAuth(deleteH)),
			urls.Path("POST", "/tasks/{id:int}/delete", "tasks:delete", requireAuth(deleteH)),
		},
	}}, sessions.LoadAndSave, messages.Middleware, sessions.CSRF)
}

func TestAssertCRUDFullLifecycleOnPostgres(t *testing.T) {
	t.Parallel()
	fixture := postgres.New(t)
	db, queries := postgres.Capture(fixture.DB)
	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	app := buildCRUDTestApp(t, db, sessions)

	anon := apptest.NewClient(app)

	limited := apptest.NewClient(app)
	tok := limited.CSRFToken(t, "/accounts/login")
	limited.PostForm(t, "/test-login", url.Values{"role": {"limited"}, "csrf_token": {tok}}).Status(t, http.StatusNoContent)

	admin := apptest.NewClient(app)
	tok = admin.CSRFToken(t, "/accounts/login")
	admin.PostForm(t, "/test-login", url.Values{"role": {"admin"}, "csrf_token": {tok}}).Status(t, http.StatusNoContent)

	apptest.AssertCRUD(t, apptest.CRUDSpec{
		BasePath:            "/tasks/",
		AnonClient:          anon,
		UnauthorizedClient:  limited,
		Client:              admin,
		CreateForm:          url.Values{"title": {"Ship CRUD checks"}, "notes": {"First draft"}},
		UpdateForm:          url.Values{"title": {"Ship CRUD checks v2"}, "notes": {"Updated draft"}},
		InvalidForm:         url.Values{"title": {""}, "notes": {"Missing title"}},
		ExpectCreatedText:   "Ship CRUD checks",
		ExpectUpdatedText:   "Ship CRUD checks v2",
		CheckOptimisticLock: true,
		MaxQueries:          3,
		Queries:             queries,
	})

	// Site smoke on the authenticated admin client passes cleanly as well.
	apptest.AssertSiteSmoke(t, admin, "/tasks/", "/tasks/new")

	// Verify MaxQueries budget failure is caught when budget is impossibly tight (MaxQueries: 1 on list which runs count+select = 2).
	// Set MaxQueries=1 on a list that runs 2 queries; expect Errorf to be recorded.
	// Wait: AssertCRUD with MaxQueries=1 against a real list that runs 2 queries:
	spy := &smokeSpy{TB: t}
	// Provide a separate wrapper that uses a clean testing.TB? Note smokeSpy embeds nil TB for Fatal;
	// let's ensure t.Context() works on spy by embedding t.
	spy.TB = t
	apptest.AssertCRUD(spy, apptest.CRUDSpec{
		BasePath:   "/tasks/",
		Client:     admin,
		CreateForm: url.Values{"title": {"Budget Check"}, "notes": {"n"}},
		UpdateForm: url.Values{"title": {"Budget Check 2"}, "notes": {"n"}},
		MaxQueries: 1,
		DB:         db,
	})
	if len(spy.errors) == 0 || !strings.Contains(strings.Join(spy.errors, "\n"), "GORM queries, maximum 1") {
		t.Fatalf("expected MaxQueries=1 violation, got errors: %v", spy.errors)
	}
}
