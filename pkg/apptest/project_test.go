package apptest_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/contrib/migrations"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type projItem struct {
	ID      int64  `gorm:"primaryKey"`
	Name    string `gorm:"type:varchar(120);not null"`
	Version int64  `gorm:"not null;default:1"`
}

func (projItem) TableName() string { return "proj_items" }

func makeProjectBuild(t *testing.T, synced *bool, closed *bool) apptest.BuildFunc {
	t.Helper()
	migDir := filepath.Join(t.TempDir(), "items")
	if _, err := migrations.Generate(migrations.Definition{
		Name:      "items",
		Directory: migDir,
		Models:    []any{projItem{}},
	}, migrations.Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}

	return func(ctx context.Context, _ ...string) (management.Manager, func(), error) {
		s, err := settings.Load(settings.Defaults())
		if err != nil {
			return management.Manager{}, nil, err
		}
		aliases, err := database.OpenAliases(ctx, s)
		if err != nil {
			return management.Manager{}, nil, err
		}
		db, err := aliases.For("default")
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}
		db.Logger = observability.NewAliasQueryLogger(nil, 200*time.Millisecond, "default")

		sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), s.SecureCookies)
		messages := flash.New(sessions)
		allowAll := func(*http.Request) bool { return true }
		allowObj := func(*http.Request, *projItem) bool { return true }
		scope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
		formCfg := model.Config[projItem]{
			VersionField: "Version",
			Fields:       []model.Field{{Name: "Name", Required: true, MaxRunes: 120}},
		}
		renderForm := func(title string) func(http.ResponseWriter, *http.Request, int, views.FormState[projItem]) error {
			return func(w http.ResponseWriter, r *http.Request, status int, state views.FormState[projItem]) error {
				csrf := sessions.CSRFToken(r.Context())
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(status)
				_, err := fmt.Fprintf(w,
					`<!doctype html><html><head><title>%s</title></head><body><form method="post">`+
						`<input type="hidden" name="csrf_token" value="%s">`+
						`<input type="hidden" name="_version" value="%s">`+
						`<input type="text" name="name" value="%s">`+
						`</form></body></html>`,
					html.EscapeString(title),
					html.EscapeString(csrf),
					html.EscapeString(state.Version),
					html.EscapeString(state.Values.Get("name")),
				)
				return err
			}
		}

		listH, err := views.List[projItem](views.ListConfig[projItem]{
			DB:         db,
			Scope:      scope,
			Authorize:  allowAll,
			Pagination: paginate.Options{PerPage: 20},
			Render: func(w http.ResponseWriter, r *http.Request, page paginate.Page[projItem]) error {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, err := fmt.Fprintf(w, `<!doctype html><html><head><title>Items</title></head><body>count=%d <a href="/items/new">New</a></body></html>`, page.Total)
				return err
			},
		})
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}
		detailH, err := views.Detail[projItem](views.DetailConfig[projItem]{
			DB:        db,
			Scope:     scope,
			Authorize: allowObj,
			Render: func(w http.ResponseWriter, r *http.Request, item *projItem) error {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, err := fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><h1>%s</h1></body></html>`,
					html.EscapeString(item.Name), html.EscapeString(item.Name))
				return err
			},
		})
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}
		createH, err := views.Create[projItem](views.CreateConfig[projItem]{
			DB:         db,
			Form:       formCfg,
			Authorize:  allowObj,
			SuccessURL: func(_ *http.Request, item *projItem) string { return fmt.Sprintf("/items/%d", item.ID) },
			Render:     renderForm("New Item"),
		})
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}
		updateH, err := views.Update[projItem](views.UpdateConfig[projItem]{
			DB:         db,
			Scope:      scope,
			Form:       formCfg,
			Authorize:  allowObj,
			SuccessURL: func(_ *http.Request, item *projItem) string { return fmt.Sprintf("/items/%d", item.ID) },
			Render:     renderForm("Edit Item"),
		})
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}
		deleteH, err := views.Delete[projItem](views.DeleteConfig[projItem]{
			DB:           db,
			Scope:        scope,
			VersionField: "Version",
			Authorize:    allowObj,
			SuccessURL:   func(*http.Request, *projItem) string { return "/items/" },
		})
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}

		app, err := cicadel.New(s, []cicadel.App{{
			Name:       "items",
			Migrations: os.DirFS(migDir),
			Models:     []cicadel.Model{cicadel.ModelOf[projItem]("item", "proj_items")},
			Routes: []urls.Route{
				urls.Path("GET", "/env", "env", func(w http.ResponseWriter, r *http.Request) {
					_, _ = fmt.Fprintf(w, "custom=%s debug=%v secure=%v", os.Getenv("CUSTOM_TEST_FLAG"), s.Debug, s.SecureCookies)
				}),
				urls.Path("GET", "/nplusone", "nplusone", func(w http.ResponseWriter, r *http.Request) {
					for range 4 {
						var n int64
						_ = db.WithContext(r.Context()).Model(&projItem{}).Count(&n).Error
					}
					w.WriteHeader(http.StatusOK)
				}),
				urls.Path("GET", "/items/", "items:list", listH),
				urls.Path("GET", "/items/new", "items:new", createH),
				urls.Path("POST", "/items/new", "items:create", createH),
				urls.Path("GET", "/items/{id:int}", "items:detail", detailH),
				urls.Path("GET", "/items/{id:int}/edit", "items:edit", updateH),
				urls.Path("POST", "/items/{id:int}/edit", "items:update", updateH),
				urls.Path("POST", "/items/{id:int}/delete", "items:delete", deleteH),
			},
		}}, sessions.LoadAndSave, messages.Middleware, sessions.CSRF)
		if err != nil {
			_ = aliases.Close()
			return management.Manager{}, nil, err
		}

		return management.Manager{
				App:       app,
				DB:        db,
				Databases: aliases,
				Commands: map[string]management.Command{
					"syncpermissions": func(context.Context, []string) error {
						if synced != nil {
							*synced = true
						}
						return nil
					},
				},
			}, func() {
				if closed != nil {
					*closed = true
				}
				_ = aliases.Close()
			}, nil
	}
}

func TestStartProjectLifecycleAndQueryBudgets(t *testing.T) {
	var synced, closed bool
	t.Run("runs migrate, syncpermissions, env overrides, AssertCRUD and AssertMaxQueries", func(t *testing.T) {
		h := apptest.StartProject(t, makeProjectBuild(t, &synced, &closed), apptest.ProjectOptions{
			Env: map[string]string{"CUSTOM_TEST_FLAG": "yes"},
		})
		if !synced {
			t.Fatal("syncpermissions was not invoked during StartProject")
		}
		if h.DB == nil || h.App == nil || h.DatabaseURL == "" || h.Database == nil {
			t.Fatalf("incomplete ProjectHarness: %+v", h)
		}

		h.Client().Get(t, "/env").Status(t, http.StatusOK).Contains(t, "custom=yes debug=true secure=false")

		// Separate cookie jars per NewClient call.
		c1, c2 := h.NewClient(), h.NewClient()
		tok1 := c1.CSRFToken(t, "/items/new")
		c2.PostForm(t, "/items/new", url.Values{"name": {"x"}, "csrf_token": {tok1}}).Status(t, http.StatusForbidden)

		// AssertCRUD via harness convenience method with MaxQueries check.
		h.AssertCRUD(t, apptest.CRUDSpec{
			BasePath:            "/items/",
			CreateForm:          url.Values{"name": {"Widget A"}},
			UpdateForm:          url.Values{"name": {"Widget B"}},
			InvalidForm:         url.Values{"name": {""}},
			ExpectCreatedText:   "Widget A",
			ExpectUpdatedText:   "Widget B",
			CheckOptimisticLock: true,
			MaxQueries:          3,
		})

		// AssertSiteSmoke on healthy pages.
		apptest.AssertSiteSmoke(t, h.Client(), "/items/", "/items/new")

		// AssertMaxQueries passes when within budget, and fails when exceeded.
		h.AssertMaxQueries(t, 3, func() {
			h.Client().Get(t, "/items/").Status(t, http.StatusOK)
		})
		spy := &smokeSpy{TB: t}
		h.AssertMaxQueries(spy, 2, func() {
			h.Client().Get(t, "/nplusone").Status(t, http.StatusOK)
		})
		if len(spy.errors) == 0 || !strings.Contains(spy.errors[0], "query budget exceeded") {
			t.Fatalf("expected AssertMaxQueries error, got %v", spy.errors)
		}
		if h.QueryStats().Snapshot().Count == 0 {
			t.Fatal("expected QueryStats to record requests")
		}
	})
	if !closed {
		t.Fatal("project closeFn was not called on cleanup")
	}

	t.Run("Project alias and SkipMigrate", func(t *testing.T) {
		var skipSynced bool
		h := apptest.Project(t, makeProjectBuild(t, &skipSynced, nil), apptest.ProjectOptions{
			SkipMigrate: true,
		})
		if skipSynced {
			t.Fatal("syncpermissions should not run when SkipMigrate is true")
		}
		if h.DB.Migrator().HasTable("proj_items") {
			t.Fatal("migrations ran despite SkipMigrate=true")
		}
	})

	t.Run("MaxQueriesPerRequest enforcement", func(t *testing.T) {
		spy := &smokeSpy{TB: t}
		h := apptest.StartProject(spy, makeProjectBuild(t, nil, nil), apptest.ProjectOptions{
			MaxQueriesPerRequest: 2,
		})
		h.Client().Get(t, "/items/").Status(t, http.StatusOK)
		if len(spy.errors) != 0 {
			t.Fatalf("unexpected query budget failure on /items/: %v", spy.errors)
		}
		h.Client().Get(t, "/nplusone").Status(t, http.StatusOK)
		if len(spy.errors) == 0 || !strings.Contains(spy.errors[0], "executed 4 GORM queries, maximum 2") {
			t.Fatalf("expected MaxQueriesPerRequest=2 violation, got %v", spy.errors)
		}
	})

	t.Run("FastTestPasswordHashing scoped to StartProject", func(t *testing.T) {
		if security.UseFastTestPasswordHashing() {
			t.Fatal("UseFastTestPasswordHashing() must be false before StartProject")
		}
		t.Run("inside", func(t *testing.T) {
			_ = apptest.StartProject(t, makeProjectBuild(t, nil, nil))
			if !security.UseFastTestPasswordHashing() {
				t.Fatal("UseFastTestPasswordHashing() must be true inside StartProject")
			}
		})
		if security.UseFastTestPasswordHashing() {
			t.Fatal("UseFastTestPasswordHashing() must be restored to false after StartProject cleanup")
		}
	})
}
