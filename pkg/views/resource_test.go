package views_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/cicadalabsmv/cicadel/pkg/pgsearch"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type resCategory struct {
	ID       int64  `gorm:"primaryKey"`
	TenantID int64  `gorm:"not null"`
	Name     string `gorm:"not null"`
}

func (resCategory) TableName() string { return "views_res_categories" }

type resTask struct {
	ID         int64     `gorm:"primaryKey"`
	TenantID   int64     `gorm:"not null"`
	OwnerID    int64     `gorm:"not null"`
	CategoryID *int64    `gorm:""`
	Title      string    `gorm:"not null"`
	Status     string    `gorm:"not null;default:'open'"`
	Active     bool      `gorm:"not null;default:true"`
	DueDate    time.Time `gorm:""`
	Notes      string    `gorm:"not null;default:''"`
	Version    int64     `gorm:"not null;default:1"`
	CreatedAt  time.Time `gorm:"autoCreateTime"`
}

func (resTask) TableName() string { return "views_res_tasks" }

func resourceIntegrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	f := postgres.New(t)
	ddl := `
	CREATE TABLE views_res_categories (
		id BIGSERIAL PRIMARY KEY,
		tenant_id BIGINT NOT NULL,
		name TEXT NOT NULL
	);
	CREATE TABLE views_res_tasks (
		id BIGSERIAL PRIMARY KEY,
		tenant_id BIGINT NOT NULL,
		owner_id BIGINT NOT NULL,
		category_id BIGINT REFERENCES views_res_categories(id),
		title TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'open',
		active BOOLEAN NOT NULL DEFAULT TRUE,
		due_date TIMESTAMPTZ NOT NULL DEFAULT '0001-01-01 00:00:00+00',
		notes TEXT NOT NULL DEFAULT '',
		version BIGINT NOT NULL DEFAULT 1,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);`
	if err := f.DB.Exec(ddl).Error; err != nil {
		t.Fatal(err)
	}
	return f.DB
}

func TestResourceConfigValidation(t *testing.T) {
	db := offlineDB(t)
	noopScope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	allowAll := views.PolicyFunc[note](func(*http.Request, views.Operation, *note) bool { return true })
	csrf := func(context.Context) string { return "tok" }
	validFields := []views.Field{{Name: "Title", Required: true}}

	base := views.ResourceConfig[note]{
		DB:        db,
		Scope:     noopScope,
		Policy:    allowAll,
		CSRFToken: csrf,
		Prefix:    "/notes",
		Namespace: "notes",
		Fields:    validFields,
	}

	cases := []struct {
		name   string
		mutate func(*views.ResourceConfig[note])
	}{
		{"non-PostgreSQL DB", func(c *views.ResourceConfig[note]) { c.DB = &gorm.DB{} }},
		{"nil Scope", func(c *views.ResourceConfig[note]) { c.Scope = nil }},
		{"nil Policy and Authorize", func(c *views.ResourceConfig[note]) { c.Policy = nil; c.Authorize = nil }},
		{"empty Prefix", func(c *views.ResourceConfig[note]) { c.Prefix = "" }},
		{"relative Prefix", func(c *views.ResourceConfig[note]) { c.Prefix = "notes" }},
		{"protocol-relative Prefix", func(c *views.ResourceConfig[note]) { c.Prefix = "//evil.test/notes" }},
		{"bad Namespace", func(c *views.ResourceConfig[note]) { c.Namespace = "bad ns" }},
		{"missing CSRFToken", func(c *views.ResourceConfig[note]) { c.CSRFToken = nil }},
		{"LoginURL without IsAuthenticated", func(c *views.ResourceConfig[note]) { c.LoginURL = "/login" }},
		{"unsafe LoginURL", func(c *views.ResourceConfig[note]) {
			c.LoginURL = "https://evil.example/login"
			c.IsAuthenticated = func(*http.Request) bool { return false }
		}},
		{"empty Fields", func(c *views.ResourceConfig[note]) { c.Fields = nil }},
		{"unknown Field", func(c *views.ResourceConfig[note]) { c.Fields = []views.Field{{Name: "Nope"}} }},
		{"bad Widget", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title", Widget: "script"}}
		}},
		{"ReadOnly and Required", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "ID", ReadOnly: true, Required: true}, {Name: "Title"}}
		}},
		{"only ReadOnly fields", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "ID", ReadOnly: true}}
		}},
		{"duplicate Field Name", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title"}, {Name: "Title"}}
		}},
		{"duplicate Field Input", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title", Input: "x"}, {Name: "Body", Input: "x"}}
		}},
		{"reserved _version Input", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title", Input: "_version"}}
		}},
		{"Filterable collision with q", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title", Input: "q", Filterable: true, Choices: []forms.Choice{{Value: "a", Label: "A"}}}}
		}},
		{"Filterable without choices", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title", Filterable: true}}
		}},
		{"Searchable non-string", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title"}, {Name: "OwnerID", Searchable: true}}
		}},
		{"invalid DefaultOrder", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "-NoSuchColumn" }},
		{"multi-field DefaultOrder unknown token", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "-Title,NoSuchColumn" }},
		{"DefaultOrder trailing comma", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "-Title," }},
		{"DefaultOrder leading comma", func(c *views.ResourceConfig[note]) { c.DefaultOrder = ",Title" }},
		{"DefaultOrder double comma", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "-Title,,ID" }},
		{"DefaultOrder whitespace only", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "   " }},
		{"DefaultOrder bare dash", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "-" }},
		{"DefaultOrder space after dash", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "- Title" }},
		{"DefaultOrder double dash", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "--Title" }},
		{"DefaultOrder duplicate column", func(c *views.ResourceConfig[note]) { c.DefaultOrder = "-Title,title" }},
		{"bad Action name", func(c *views.ResourceConfig[note]) {
			c.Actions = []views.Action[note]{{Name: "Bad Name", Run: func(context.Context, *gorm.DB, *note) error { return nil }}}
		}},
		{"reserved Action name", func(c *views.ResourceConfig[note]) {
			c.Actions = []views.Action[note]{{Name: "edit", Run: func(context.Context, *gorm.DB, *note) error { return nil }}}
		}},
		{"Action nil Run", func(c *views.ResourceConfig[note]) {
			c.Actions = []views.Action[note]{{Name: "publish"}}
		}},
		{"Action bad Tone", func(c *views.ResourceConfig[note]) {
			c.Actions = []views.Action[note]{{Name: "publish", Tone: kit.Tone("neon"), Run: func(context.Context, *gorm.DB, *note) error { return nil }}}
		}},
		{"Related nil Scope", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{{Name: "Title"}, {Name: "OwnerID", Related: views.RelatedFor(views.RelatedConfig[resCategory]{})}}
		}},
		{"Related and Choices both set", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{
				{Name: "Title"},
				{
					Name:    "OwnerID",
					Choices: []forms.Choice{{Value: "1", Label: "One"}},
					Related: views.RelatedFor(views.RelatedConfig[resCategory]{Scope: noopScope}),
				},
			}
		}},
		{"Related type mismatch", func(c *views.ResourceConfig[note]) {
			c.Fields = []views.Field{
				{Name: "Title", Related: views.RelatedFor(views.RelatedConfig[resCategory]{Scope: noopScope})},
			}
		}},
		{"invalid pgsearch vector", func(c *views.ResourceConfig[note]) {
			c.Search = pgsearch.Vector{TSVectorColumn: "bad;col"}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			if _, err := views.NewResource(cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestFormStateFields(t *testing.T) {
	fields := []views.Field{
		{Name: "Title", Input: "title", Label: "Task title", Help: "Keep it brief", Required: true, MaxRunes: 120},
		{Name: "Notes", Input: "notes", Label: "Notes", Widget: "textarea"},
		{Name: "Status", Input: "status", Label: "Status", Widget: "select", Choices: []forms.Choice{{Value: "open", Label: "Open"}, {Value: "done", Label: "Done"}}},
		{Name: "Active", Input: "active", Label: "Active", Widget: "checkbox"},
		{Name: "ID", Input: "id", Label: "ID", ReadOnly: true},
	}
	vals := url.Values{
		"title":  {"Write tests"},
		"notes":  {"Body text"},
		"status": {"done"},
		"active": {"on"},
		"id":     {"42"},
	}
	errs := model.Errors{"title": "Too short"}

	props := views.BuildFieldProps(fields, vals, errs)
	if len(props) != 5 {
		t.Fatalf("len(props)=%d, want 5", len(props))
	}
	if props[0].Name != "title" || props[0].Value != "Write tests" || props[0].Error != "Too short" || props[0].Help != "Keep it brief" || !props[0].Required || props[0].MaxLength != 120 {
		t.Fatalf("unexpected title FieldProps: %+v", props[0])
	}
	if props[1].Type != "text" || !props[1].Multiline || props[1].Value != "Body text" {
		t.Fatalf("textarea should map to Type=text Multiline=true: %+v", props[1])
	}
	if props[2].Type != "select" || len(props[2].Choices) != 2 || props[2].Value != "done" {
		t.Fatalf("unexpected select FieldProps: %+v", props[2])
	}
	if props[3].Type != "checkbox" || !props[3].Checked {
		t.Fatalf("unexpected checkbox FieldProps: %+v", props[3])
	}
	if !props[4].Disabled || props[4].Required {
		t.Fatalf("ReadOnly should map to Disabled=true Required=false: %+v", props[4])
	}

	// Verify standalone views.Create populates FormState.Fields().
	db := offlineDB(t)
	var gotFieldsCount int
	h, err := views.Create[note](views.CreateConfig[note]{
		DB: db,
		Form: model.Config[note]{
			Fields: []model.Field{{Name: "Title", Required: true}, {Name: "Locked"}},
		},
		Authorize:  func(*http.Request, *note) bool { return true },
		SuccessURL: func(*http.Request, *note) string { return "/notes" },
		Render: func(w http.ResponseWriter, _ *http.Request, status int, state views.FormState[note]) error {
			gotFieldsCount = len(state.Fields())
			if status == http.StatusOK && (gotFieldsCount != 2 || state.Fields()[1].Type != "checkbox") {
				return fmt.Errorf("unexpected FormState.Fields: %+v", state.Fields())
			}
			w.WriteHeader(status)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/notes/new", nil))
	if rec.Code != http.StatusOK || gotFieldsCount != 2 {
		t.Fatalf("Create FormState.Fields() code=%d count=%d", rec.Code, gotFieldsCount)
	}
}

func TestResourcePolicyPresetsAndTenantScope(t *testing.T) {
	reqAnon := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUser1 := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUser1.Header.Set("X-User", "1")
	reqUser2 := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUser2.Header.Set("X-User", "2")
	uid := func(r *http.Request) int64 {
		n, _ := strconv.ParseInt(r.Header.Get("X-User"), 10, 64)
		return n
	}

	// PolicyAuthenticated fail-closed on nil.
	if views.PolicyAuthenticated[note](nil).Allows(reqUser1, views.ActionList, nil) {
		t.Fatal("nil predicate must deny")
	}
	authPol := views.PolicyAuthenticated[note](func(r *http.Request) bool { return uid(r) > 0 })
	if authPol.Allows(reqAnon, views.ActionList, nil) || !authPol.Allows(reqUser1, views.ActionList, nil) {
		t.Fatal("PolicyAuthenticated mismatch")
	}

	// PolicyOwner.
	ownerPol := views.PolicyOwner[note](uid, func(n *note) int64 { return n.OwnerID })
	if ownerPol.Allows(reqAnon, views.ActionList, nil) {
		t.Fatal("PolicyOwner allowed anonymous")
	}
	if !ownerPol.Allows(reqUser1, views.ActionCreate, nil) {
		t.Fatal("PolicyOwner denied authenticated create pre-check")
	}
	if !ownerPol.Allows(reqUser1, views.ActionUpdate, &note{OwnerID: 1}) {
		t.Fatal("PolicyOwner denied owner")
	}
	if ownerPol.Allows(reqUser2, views.ActionUpdate, &note{OwnerID: 1}) {
		t.Fatal("PolicyOwner allowed non-owner")
	}

	// PolicyPublicReadAuthWrite.
	pubPol := views.PolicyPublicReadAuthWrite[note](func(r *http.Request, n *note) bool {
		return uid(r) > 0 && (n == nil || n.OwnerID == uid(r))
	})
	if !pubPol.Allows(reqAnon, views.ActionList, nil) || !pubPol.Allows(reqAnon, views.ActionView, &note{OwnerID: 1}) {
		t.Fatal("PolicyPublicReadAuthWrite denied public read")
	}
	if pubPol.Allows(reqAnon, views.ActionCreate, nil) || pubPol.Allows(reqUser2, views.ActionDelete, &note{OwnerID: 1}) {
		t.Fatal("PolicyPublicReadAuthWrite allowed unauthorized write")
	}
	if !pubPol.Allows(reqUser1, views.ActionUpdate, &note{OwnerID: 1}) {
		t.Fatal("PolicyPublicReadAuthWrite denied authorized owner write")
	}

	// TenantScope against real PostgreSQL.
	db := resourceIntegrationDB(t)
	db.Create(&resCategory{TenantID: 10, Name: "T10"})
	db.Create(&resCategory{TenantID: 20, Name: "T20"})

	scope := views.TenantScope[resCategory](func(r *http.Request) int64 {
		n, _ := strconv.ParseInt(r.Header.Get("X-Tenant"), 10, 64)
		return n
	})
	var got []resCategory
	reqT10 := httptest.NewRequest(http.MethodGet, "/", nil)
	reqT10.Header.Set("X-Tenant", "10")
	if err := scope(reqT10, db.Model(&resCategory{})).Find(&got).Error; err != nil || len(got) != 1 || got[0].Name != "T10" {
		t.Fatalf("TenantScope tenant 10 got=%+v err=%v", got, err)
	}
	// Missing/zero tenant fails closed (0 rows).
	got = nil
	if err := scope(reqAnon, db.Model(&resCategory{})).Find(&got).Error; err != nil || len(got) != 0 {
		t.Fatalf("TenantScope anonymous leaked rows: %+v err=%v", got, err)
	}
	// Invalid SQL identifier fails closed (0 rows).
	badScope := views.TenantScope[resCategory](func(*http.Request) int64 { return 10 }, "bad;col")
	got = nil
	if err := badScope(reqT10, db.Model(&resCategory{})).Find(&got).Error; err != nil || len(got) != 0 {
		t.Fatalf("TenantScope invalid column should match 0 rows: %+v err=%v", got, err)
	}
}

func TestResourcePostgresLifecycle(t *testing.T) {
	rawDB := resourceIntegrationDB(t)
	stats := &observability.QueryStats{}
	qLogger := observability.NewQueryLogger(slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	db := rawDB.Session(&gorm.Session{Logger: qLogger})

	// Seed categories for Tenant 1 and Tenant 2.
	t1Cats := make([]resCategory, 5)
	for i := range t1Cats {
		t1Cats[i] = resCategory{TenantID: 1, Name: fmt.Sprintf("Cat-%d", i+1)}
	}
	if err := db.Create(&t1Cats).Error; err != nil {
		t.Fatal(err)
	}
	t2Cat := resCategory{TenantID: 2, Name: "SecretTenant2Cat"}
	if err := db.Create(&t2Cat).Error; err != nil {
		t.Fatal(err)
	}

	sessions := security.NewSessions(memstore.NewWithCleanupInterval(0), true)
	messages := flash.New(sessions)

	userIDFromSession := func(r *http.Request) int64 {
		id, _ := sessions.Get(r.Context(), "uid").(int64)
		return id
	}
	tenantIDFromSession := func(r *http.Request) int64 {
		tid, _ := sessions.Get(r.Context(), "tid").(int64)
		return tid
	}
	roleFromSession := func(r *http.Request) string {
		role, _ := sessions.Get(r.Context(), "role").(string)
		return role
	}

	statusChoices := []forms.Choice{
		{Value: "open", Label: "Open"},
		{Value: "done", Label: "Done"},
	}

	var failBeforeDelete atomic.Bool
	var failAction atomic.Bool

	res, err := views.NewResource(views.ResourceConfig[resTask]{
		DB:           db,
		Shell:        kit.ShellConfig{Brand: "Tracker", BrandHref: "/tasks/"},
		CSRFToken:    sessions.CSRFToken,
		Prefix:       "/tasks",
		Namespace:    "tasks",
		Title:        "Tasks",
		Singular:     "Task",
		VersionField: "Version",
		Scope:        views.TenantScope[resTask](tenantIDFromSession),
		Policy: views.PolicyFunc[resTask](func(r *http.Request, op views.Operation, obj *resTask) bool {
			uid := userIDFromSession(r)
			if uid <= 0 || roleFromSession(r) != "editor" {
				return false
			}
			if obj != nil && obj.OwnerID != uid {
				return false
			}
			_ = op
			return true
		}),
		LoginURL:        "/accounts/login",
		IsAuthenticated: func(r *http.Request) bool { return userIDFromSession(r) > 0 },
		DefaultOrder:    "-id",
		PerPage:         20,
		Seed: func(r *http.Request) resTask {
			return resTask{
				TenantID: tenantIDFromSession(r),
				OwnerID:  userIDFromSession(r),
				Status:   "open",
				Active:   true,
			}
		},
		BeforeDelete: func(_ context.Context, _ *gorm.DB, _ *resTask) error {
			if failBeforeDelete.Load() {
				return errors.New("before delete abort")
			}
			return nil
		},
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true, InList: true, InDetail: true},
			{Name: "Title", Label: "Title", Required: true, MaxRunes: 100, InList: true, InDetail: true, Searchable: true, Sortable: true},
			{
				Name:       "CategoryID",
				Input:      "category_id",
				Label:      "Category",
				InList:     true,
				InDetail:   true,
				Filterable: true,
				Related: views.RelatedFor(views.RelatedConfig[resCategory]{
					Scope: views.TenantScope[resCategory](tenantIDFromSession),
					Label: func(c *resCategory) string { return c.Name },
				}),
			},
			{
				Name:       "Status",
				Label:      "Status",
				Widget:     "select",
				Choices:    statusChoices,
				InList:     true,
				InDetail:   true,
				Filterable: true,
				Sortable:   true,
				Badge: func(v any) kit.Tone {
					if v == "done" {
						return kit.ToneSuccess
					}
					return kit.ToneBrand
				},
			},
			{Name: "Active", Label: "Active", Widget: "checkbox", InList: true, InDetail: true, Filterable: true},
			{Name: "DueDate", Label: "Due date", Widget: "date", InDetail: true},
			{Name: "Notes", Label: "Notes", Widget: "textarea", MaxRunes: 2000, InDetail: true, Searchable: true},
		},
		Actions: []views.Action[resTask]{
			{
				Name:    "complete",
				Label:   "Mark complete",
				Tone:    kit.ToneSuccess,
				Confirm: "Mark this task complete?",
				Flash:   "Task completed.",
				Run: func(_ context.Context, tx *gorm.DB, task *resTask) error {
					if failAction.Load() {
						return errors.New("action failed")
					}
					task.Status = "done"
					return tx.Save(task).Error
				},
			},
			{
				Name:       "archive_done",
				Label:      "Deactivate completed",
				Tone:       kit.ToneWarning,
				Collection: true,
				Flash:      "Completed tasks deactivated.",
				Run: func(_ context.Context, tx *gorm.DB, _ *resTask) error {
					return tx.Model(&resTask{}).Where("status = ? AND tenant_id = ?", "done", 1).Update("active", false).Error
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	routes := append(res.Routes(),
		urls.Path("POST", "/test-login", "test_login", func(w http.ResponseWriter, r *http.Request) {
			uid, _ := strconv.ParseInt(r.FormValue("uid"), 10, 64)
			tid, _ := strconv.ParseInt(r.FormValue("tid"), 10, 64)
			sessions.Put(r.Context(), "uid", uid)
			sessions.Put(r.Context(), "tid", tid)
			sessions.Put(r.Context(), "role", r.FormValue("role"))
			w.WriteHeader(http.StatusNoContent)
		}),
		urls.Path("GET", "/accounts/login", "login", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<!doctype html><html><head><title>Login</title></head><body><form method="post"><input type="hidden" name="csrf_token" value="%s"></form></body></html>`, sessions.CSRFToken(r.Context()))
		}),
	)

	queryStatsMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(observability.WithQueryStats(r.Context(), stats)))
		})
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{{
		Name:   "tasks",
		Routes: routes,
	}}, queryStatsMW, sessions.LoadAndSave, messages.Middleware, sessions.CSRF)

	anon := apptest.NewClient(app)
	limited := apptest.NewClient(app)
	tok := limited.CSRFToken(t, "/accounts/login")
	limited.PostForm(t, "/test-login", url.Values{"uid": {"99"}, "tid": {"1"}, "role": {"viewer"}, "csrf_token": {tok}}).Status(t, http.StatusNoContent)

	editor := apptest.NewClient(app)
	tok = editor.CSRFToken(t, "/accounts/login")
	editor.PostForm(t, "/test-login", url.Values{"uid": {"1"}, "tid": {"1"}, "role": {"editor"}, "csrf_token": {tok}}).Status(t, http.StatusNoContent)

	t.Run("apptest.AssertCRUD full lifecycle with optimistic lock", func(t *testing.T) {
		catID := strconv.FormatInt(t1Cats[0].ID, 10)
		apptest.AssertCRUD(t, apptest.CRUDSpec{
			BasePath:            "/tasks/",
			AnonClient:          anon,
			UnauthorizedClient:  limited,
			Client:              editor,
			CreateForm:          url.Values{"title": {"Ship resources"}, "category_id": {catID}, "status": {"open"}, "active": {"on"}, "due_date": {"2026-12-10"}, "notes": {"First draft"}},
			UpdateForm:          url.Values{"title": {"Ship resources v2"}, "category_id": {catID}, "status": {"done"}, "active": {"on"}, "due_date": {"2026-12-12"}, "notes": {"Updated"}},
			InvalidForm:         url.Values{"title": {""}, "status": {"open"}},
			ExpectCreatedText:   "Ship resources",
			ExpectUpdatedText:   "Ship resources v2",
			CheckOptimisticLock: true,
			MaxQueries:          8,
			QueryStats:          stats,
		})
	})

	t.Run("Login redirect GET vs POST vs htmx", func(t *testing.T) {
		r := anon.Get(t, "/tasks/?q=abc")
		r.Status(t, http.StatusSeeOther)
		if loc := r.HTTP.Header.Get("Location"); !strings.Contains(loc, "/accounts/login?next=") {
			t.Fatalf("expected login redirect with next, got %q", loc)
		}

		// htmx request gets 200 with HX-Redirect.
		hres := anon.Request(t, http.MethodGet, "/tasks/", nil, http.Header{"HX-Request": {"true"}})
		hres.Status(t, http.StatusOK)
		if hres.HTTP.Header.Get("HX-Redirect") != "/accounts/login?next=%2Ftasks%2F" {
			t.Fatalf("unexpected HX-Redirect: %q", hres.HTTP.Header.Get("HX-Redirect"))
		}
	})

	t.Run("Search, filter, sort, pagination, htmx partial, and N+1 query budget", func(t *testing.T) {
		// Seed 20 tasks across 5 categories for Tenant 1 + 1 special LIKE character task + 1 Tenant 2 task.
		for i := range 20 {
			cid := t1Cats[i%len(t1Cats)].ID
			status := "open"
			if i%2 == 0 {
				status = "done"
			}
			if err := db.Create(&resTask{
				TenantID:   1,
				OwnerID:    1,
				CategoryID: &cid,
				Title:      fmt.Sprintf("BatchTask-%02d", i+1),
				Status:     status,
				Active:     i%3 != 0,
				Notes:      "batch",
				Version:    1,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Create(&resTask{
			TenantID: 1, OwnerID: 1, CategoryID: &t1Cats[0].ID, Title: "100%_literal_match", Status: "open", Version: 1,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&resTask{
			TenantID: 2, OwnerID: 2, CategoryID: &t2Cat.ID, Title: "Tenant2SecretTask", Status: "open", Version: 1,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// Verify N+1 elimination: 20 rows across 5 categories on one page must execute <= 4 queries total!
		stats.Reset()
		listResp := editor.Get(t, "/tasks/").Status(t, http.StatusOK)
		listResp.NotContains(t, "Tenant2SecretTask")
		listResp.NotContains(t, "SecretTenant2Cat")
		listResp.Contains(t, "Cat-1").Contains(t, "Cat-5")
		if qCount := stats.Snapshot().Count; qCount > 4 {
			t.Fatalf("N+1 detected: 20-row list with Related field ran %d queries (want <= 4)", qCount)
		}

		// Cross-tenant CategoryID rejected with 422.
		editor.SubmitForm(t, "/tasks/new", "/tasks/new", url.Values{
			"title":       {"CrossTenantFK"},
			"category_id": {strconv.FormatInt(t2Cat.ID, 10)},
			"status":      {"open"},
		}).Status(t, http.StatusUnprocessableEntity)

		// Escaped ILIKE search: "100%_" must match ONLY "100%_literal_match", not "BatchTask-01".
		searchResp := editor.Get(t, "/tasks/?q=100%25_").Status(t, http.StatusOK)
		searchResp.Contains(t, "100%_literal_match").NotContains(t, "BatchTask-01")

		// htmx partial swap returns only results fragment, not full AppShell.
		partial := editor.Request(t, http.MethodGet, "/tasks/?q=BatchTask-01", nil, http.Header{
			"HX-Request":      {"true"},
			"HX-Request-Type": {"partial"},
		}).Status(t, http.StatusOK)
		partial.Contains(t, `id="tasks-results"`).Contains(t, "BatchTask-01").NotContains(t, "<!doctype html>")
		if vary := strings.ToLower(strings.Join(partial.HTTP.Header.Values("Vary"), ",")); !strings.Contains(vary, "hx-request") {
			t.Fatalf("missing HX-Request Vary header: %q", vary)
		}

		// Filter + Sort + Bad query params (400 / 404).
		editor.Get(t, "/tasks/?status=done&o=title").Status(t, http.StatusOK).Contains(t, "BatchTask-01")
		editor.Get(t, "/tasks/?status=bogus").Status(t, http.StatusBadRequest)
		editor.Get(t, "/tasks/?o=notes").Status(t, http.StatusBadRequest)
		editor.Get(t, "/tasks/?page=0").Status(t, http.StatusBadRequest)
		editor.Get(t, "/tasks/?page=99").Status(t, http.StatusNotFound)
	})

	t.Run("Member and Collection Actions + Rollback + htmx Redirect", func(t *testing.T) {
		var target resTask
		if err := db.Where("title = ?", "100%_literal_match").First(&target).Error; err != nil {
			t.Fatal(err)
		}
		actionURL := fmt.Sprintf("/tasks/%d/complete", target.ID)

		// Missing CSRF -> 403.
		editor.PostForm(t, actionURL, nil).Status(t, http.StatusForbidden)

		// Rollback on Run error -> 500 and DB unchanged.
		csrfTok := editor.CSRFToken(t, fmt.Sprintf("/tasks/%d", target.ID))
		failAction.Store(true)
		editor.PostForm(t, actionURL, url.Values{"csrf_token": {csrfTok}}).Status(t, http.StatusInternalServerError)
		failAction.Store(false)
		var reloaded resTask
		db.First(&reloaded, target.ID)
		if reloaded.Status != "open" {
			t.Fatalf("expected rollback to open, got %q", reloaded.Status)
		}

		// Valid member action -> 303 + flash + status updated to "done".
		csrfTok = editor.CSRFToken(t, fmt.Sprintf("/tasks/%d", target.ID))
		editor.PostForm(t, actionURL, url.Values{"csrf_token": {csrfTok}}).Status(t, http.StatusSeeOther)
		db.First(&reloaded, target.ID)
		if reloaded.Status != "done" {
			t.Fatalf("expected status done, got %q", reloaded.Status)
		}
		// Flash appears on detail page.
		editor.Get(t, fmt.Sprintf("/tasks/%d", target.ID)).Status(t, http.StatusOK).Contains(t, "Task completed.")

		// Collection action -> 303 + flash + updates done tasks.
		csrfTok = editor.CSRFToken(t, "/tasks/")
		editor.PostForm(t, "/tasks/actions/archive_done", url.Values{"csrf_token": {csrfTok}}).Status(t, http.StatusSeeOther)
		db.First(&reloaded, target.ID)
		if reloaded.Active {
			t.Fatal("expected collection action to deactivate completed task")
		}
		editor.Get(t, "/tasks/").Status(t, http.StatusOK).Contains(t, "Completed tasks deactivated.")

		// htmx POST create -> 200 with HX-Redirect.
		csrfTok = editor.CSRFToken(t, "/tasks/new")
		hxCreate := editor.Request(t, http.MethodPost, "/tasks/new", strings.NewReader(url.Values{
			"csrf_token": {csrfTok},
			"title":      {"HTMX Created Task"},
			"status":     {"open"},
		}.Encode()), http.Header{
			"Content-Type": {"application/x-www-form-urlencoded"},
			"HX-Request":   {"true"},
		}).Status(t, http.StatusOK)
		if redir := hxCreate.HTTP.Header.Get("HX-Redirect"); !strings.HasPrefix(redir, "/tasks/") {
			t.Fatalf("expected HX-Redirect to /tasks/<id>, got %q", redir)
		}

		// Delete confirmation + BeforeDelete rollback + stale version 409 + valid delete.
		delConfirmURL := fmt.Sprintf("/tasks/%d/delete", target.ID)
		delPage := editor.Get(t, delConfirmURL).Status(t, http.StatusOK)
		delPage.Contains(t, "Confirm deletion").Contains(t, "100%_literal_match")
		delCSRF := editor.CSRFToken(t, delConfirmURL)
		// Stale version -> 409.
		editor.PostForm(t, delConfirmURL, url.Values{"csrf_token": {delCSRF}, "_version": {"999"}}).Status(t, http.StatusConflict)
		// BeforeDelete failure -> 500 and row stays.
		failBeforeDelete.Store(true)
		editor.PostForm(t, delConfirmURL, url.Values{"csrf_token": {delCSRF}, "_version": {"1"}}).Status(t, http.StatusInternalServerError)
		failBeforeDelete.Store(false)
		var count int64
		db.Model(&resTask{}).Where("id = ?", target.ID).Count(&count)
		if count != 1 {
			t.Fatalf("expected row to remain after BeforeDelete rollback, count=%d", count)
		}
		// Valid delete -> 303 + deleted.
		editor.PostForm(t, delConfirmURL, url.Values{"csrf_token": {delCSRF}, "_version": {"1"}}).Status(t, http.StatusSeeOther)
		db.Model(&resTask{}).Where("id = ?", target.ID).Count(&count)
		if count != 0 {
			t.Fatalf("expected row to be deleted, count=%d", count)
		}

		// Site smoke check across list + create + detail links.
		apptest.AssertSiteSmoke(t, editor, "/tasks/")
	})
}

func TestResourcePGSearchAndTiers(t *testing.T) {
	db := resourceIntegrationDB(t)
	if err := db.Create(&resTask{TenantID: 1, OwnerID: 1, Title: "PostgreSQL full text indexing", Notes: "tsvector search", Version: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&resTask{TenantID: 1, OwnerID: 1, Title: "Static file caching", Notes: "CDN headers", Version: 1}).Error; err != nil {
		t.Fatal(err)
	}

	allow := views.PolicyFunc[resTask](func(*http.Request, views.Operation, *resTask) bool { return true })
	scope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	csrf := func(context.Context) string { return "static-csrf" }

	// Tier 1: Card + DetailExtra + pgsearch.Vector
	tier1Res, err := views.NewResource(views.ResourceConfig[resTask]{
		DB:        db,
		Scope:     scope,
		Policy:    allow,
		CSRFToken: csrf,
		Prefix:    "/cards",
		Namespace: "cards",
		Title:     "Cards",
		Search:    pgsearch.Vector{Columns: []pgsearch.Column{{Name: "title", Weight: pgsearch.WeightA}, {Name: "notes", Weight: pgsearch.WeightB}}},
		Fields:    []views.Field{{Name: "Title", Required: true, InList: true, InDetail: true}},
		Card: func(_ *http.Request, item *resTask) ui.Content {
			return kit.Card.Call(kit.CardProps{Title: item.Title}, kit.CardSlots{Children: ui.Text("CARD-SLOT:" + item.Notes)})
		},
		DetailExtra: func(_ *http.Request, item *resTask) ui.Content {
			return ui.Text("DETAIL-EXTRA:" + item.Title)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Tier 2: RenderList / RenderDetail / RenderForm / RenderDelete overrides
	tier2Res, err := views.NewResource(views.ResourceConfig[resTask]{
		DB:        db,
		Scope:     scope,
		Policy:    allow,
		Prefix:    "/custom",
		Namespace: "custom",
		Fields:    []views.Field{{Name: "Title", Required: true}},
		RenderList: func(w http.ResponseWriter, _ *http.Request, lc views.ListContext[resTask]) error {
			_, err := fmt.Fprintf(w, "T2-LIST:%d", len(lc.Items))
			return err
		},
		RenderDetail: func(w http.ResponseWriter, _ *http.Request, dc views.DetailContext[resTask]) error {
			_, err := fmt.Fprintf(w, "T2-DETAIL:%s", dc.DisplayValue("Title"))
			return err
		},
		RenderForm: func(w http.ResponseWriter, _ *http.Request, status int, fc views.FormContext[resTask]) error {
			w.WriteHeader(status)
			_, err := fmt.Fprintf(w, "T2-FORM:%d", len(fc.State.Fields()))
			return err
		},
		RenderDelete: func(w http.ResponseWriter, _ *http.Request, dc views.DetailContext[resTask]) error {
			_, err := fmt.Fprintf(w, "T2-DELETE:%s", dc.ID)
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Tier 3: compose routes alongside custom urls.Path.
	allRoutes := append(tier1Res.Routes(), tier2Res.Routes()...)
	allRoutes = append(allRoutes, urls.Path("GET", "/custom-ping", "ping", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "pong")
	}))
	router, err := urls.New(allRoutes...)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(router)
	defer srv.Close()

	// Verify Tier 1 CardGrid + pgsearch query + DetailExtra.
	res, err := http.Get(srv.URL + "/cards/?q=indexing")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), "CARD-SLOT:tsvector search") || strings.Contains(string(body), "Static file caching") {
		t.Fatalf("Tier 1 pgsearch list failed: status=%d body=%s", res.StatusCode, body)
	}

	var first resTask
	db.First(&first)
	res, err = http.Get(fmt.Sprintf("%s/cards/%d", srv.URL, first.ID))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(body), "DETAIL-EXTRA:"+first.Title) {
		t.Fatalf("Tier 1 DetailExtra missing: %s", body)
	}

	// Verify Tier 2 overrides + Tier 3 custom route.
	for path, want := range map[string]string{
		"/custom/":                          "T2-LIST:2",
		"/custom/new":                       "T2-FORM:1",
		fmt.Sprintf("/custom/%d", first.ID): "T2-DETAIL:" + first.Title,
		fmt.Sprintf("/custom/%d/delete", first.ID): fmt.Sprintf("T2-DELETE:%d", first.ID),
		"/custom-ping": "pong",
	} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 || string(b) != want {
			t.Fatalf("GET %s: status=%d got=%q want=%q", path, r.StatusCode, string(b), want)
		}
	}
}

func TestResourceAccessorsImmutable(t *testing.T) {
	db := offlineDB(t)
	scope := views.TenantScope[resTask](func(*http.Request) int64 { return 1 })
	policy := views.PolicyAuthenticated[resTask](func(*http.Request) bool { return true })
	choices := []forms.Choice{{Value: "open", Label: "Open"}, {Value: "done", Label: "Done"}}
	preload := []string{"Category"}
	nav := []kit.NavItem{{Label: "Tasks", Href: "/tasks/"}}
	cols := []pgsearch.Column{{Name: "title", Weight: pgsearch.WeightA}}

	res, err := views.NewResource(views.ResourceConfig[resTask]{
		DB:           db,
		CSRFToken:    func(context.Context) string { return "tok" },
		Prefix:       "/tasks/",
		Namespace:    "tasks",
		Title:        "Tasks",
		Singular:     "Task",
		VersionField: "Version",
		Preload:      preload,
		Scope:        scope,
		Policy:       policy,
		DefaultOrder: "-Title",
		Shell:        kit.ShellConfig{Brand: "Demo", Nav: nav},
		Search:       pgsearch.Vector{Columns: cols},
		Fields: []views.Field{
			{Name: "Title", Required: true, Searchable: true, Sortable: true},
			{Name: "Status", Choices: choices, Filterable: true},
		},
		Actions: []views.Action[resTask]{
			{Name: "archive", Run: func(context.Context, *gorm.DB, *resTask) error { return nil }},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mutating caller-owned slices after NewResource must not mutate res.
	choices[0].Value = "mutated"
	preload[0] = "Mutated"
	nav[0].Label = "Mutated"
	cols[0].Name = "mutated"

	cfg := res.Config()
	spec := res.Spec()
	fields := res.Fields()
	if cfg.Prefix != "/tasks" || spec.Title != "Tasks" || cfg.DB != db || res.DB() != db {
		t.Fatalf("unexpected resolved metadata: %+v", cfg)
	}
	if res.Scope() == nil || res.Policy() == nil || cfg.Policy == nil {
		t.Fatal("expected non-nil Scope and Policy")
	}
	if len(fields) != 2 || fields[0].Input != "title" || fields[1].Choices[0].Value != "open" {
		t.Fatalf("unexpected resolved fields or leaked caller mutation: %+v", fields)
	}
	if cfg.Preload[0] != "Category" || cfg.Shell.Nav[0].Label != "Tasks" || cfg.Search.Columns[0].Name != "title" {
		t.Fatalf("caller mutation leaked into Config(): %+v", cfg)
	}

	// Mutating copies returned by Config() / Fields() must not affect subsequent calls.
	fields[0].Name = "Corrupt"
	fields[1].Choices[0].Value = "corrupt"
	cfg.Fields[0].Label = "Corrupt"
	cfg.Actions[0].Name = "corrupt"
	cfg.Preload[0] = "Corrupt"

	again := res.Config()
	if again.Fields[0].Name != "Title" || again.Fields[0].Label != "Title" || again.Fields[1].Choices[0].Value != "open" || again.Actions[0].Name != "archive" || again.Preload[0] != "Category" {
		t.Fatalf("returned copies were not defensive: %+v", again)
	}

	// Nil receiver safety.
	var nilRes *views.Resource[resTask]
	if nilRes.Config().Title != "" || nilRes.Fields() != nil || nilRes.Scope() != nil || nilRes.Policy() != nil || nilRes.DB() != nil || nilRes.Routes() != nil {
		t.Fatal("nil Resource accessors must return zero values safely")
	}
}

type explicitPGModel struct {
	ID        int64  `gorm:"primaryKey"`
	OwnerID   int64  `gorm:"not null"`
	Title     string `gorm:"type:varchar(80);not null"`
	Body      string `gorm:"type:text"`
	Priority  int    `gorm:"type:integer"`
	Count     int64  `gorm:"type:bigint"`
	Published bool   `gorm:"type:boolean"`
	Version   int    `gorm:"type:bigint;not null"`
}

func TestNewResourceExplicitPostgresColumnTypesAndIntVersion(t *testing.T) {
	db := offlineDB(t)
	scope := views.TenantScope[explicitPGModel](func(*http.Request) int64 { return 1 })
	policy := views.PolicyAuthenticated[explicitPGModel](func(*http.Request) bool { return true })

	res, err := views.NewResource(views.ResourceConfig[explicitPGModel]{
		DB:           db,
		CSRFToken:    func(context.Context) string { return "tok" },
		Prefix:       "/articles/",
		Namespace:    "articles",
		Title:        "Articles",
		Singular:     "Article",
		VersionField: "Version",
		Scope:        scope,
		Policy:       policy,
		Fields: []views.Field{
			{
				Name:       "Title",
				Required:   true,
				Searchable: true,
				Filterable: true,
				Choices:    []forms.Choice{{Value: "hello", Label: "Hello"}},
			},
			{
				Name:       "Body",
				Searchable: true,
			},
			{
				Name:       "Priority",
				Filterable: true,
				Choices:    []forms.Choice{{Value: "1", Label: "High"}},
			},
			{
				Name:       "Count",
				Filterable: true,
				Choices:    []forms.Choice{{Value: "10", Label: "Ten"}},
			},
			{
				Name:       "Published",
				Filterable: true,
			},
		},
	})
	if err != nil {
		t.Fatalf("NewResource with explicit PostgreSQL column types and int VersionField failed: %v", err)
	}

	gotFields := res.Fields()
	if len(gotFields) != 5 {
		t.Fatalf("expected 5 fields, got %d", len(gotFields))
	}
	if gotFields[1].Widget != "text" {
		t.Fatalf("Body widget = %q, want text", gotFields[1].Widget)
	}
	if gotFields[4].Widget != "checkbox" {
		t.Fatalf("Published widget = %q, want checkbox", gotFields[4].Widget)
	}

	// Non-int/int64 VersionField must still be rejected.
	if _, err := views.NewResource(views.ResourceConfig[explicitPGModel]{
		DB:           db,
		CSRFToken:    func(context.Context) string { return "tok" },
		Prefix:       "/articles/",
		Namespace:    "articles",
		Title:        "Articles",
		Singular:     "Article",
		VersionField: "Title",
		Scope:        scope,
		Policy:       policy,
		Fields:       []views.Field{{Name: "Body"}},
	}); err == nil {
		t.Fatal("NewResource accepted non-int/int64 VersionField")
	}

	// views.Delete must also accept an int VersionField.
	if _, err := views.Delete(views.DeleteConfig[explicitPGModel]{
		DB:           db,
		Scope:        scope,
		Authorize:    func(*http.Request, *explicitPGModel) bool { return true },
		SuccessURL:   func(*http.Request, *explicitPGModel) string { return "/articles/" },
		VersionField: "Version",
	}); err != nil {
		t.Fatalf("views.Delete with int VersionField failed: %v", err)
	}
}

func TestResourceNilDBOfflineIntrospectionAndFailClosed(t *testing.T) {
	t.Parallel()

	scope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	policy := views.PolicyFunc[explicitPGModel](func(*http.Request, views.Operation, *explicitPGModel) bool { return true })

	// Nil DB with nil CSRFToken succeeds for offline route & metadata introspection.
	res, err := views.NewResource(views.ResourceConfig[explicitPGModel]{
		DB:           nil,
		Prefix:       "/articles",
		Namespace:    "articles",
		Title:        "Articles",
		Singular:     "Article",
		VersionField: "Version",
		Scope:        scope,
		Policy:       policy,
		Fields: []views.Field{
			{Name: "Title", Required: true, InList: true, Searchable: true, Sortable: true},
			{Name: "Published", Filterable: true},
		},
		Actions: []views.Action[explicitPGModel]{
			{
				Name: "archive",
				Run:  func(context.Context, *gorm.DB, *explicitPGModel) error { return nil },
			},
			{
				Name:       "reindex",
				Collection: true,
				Run:        func(context.Context, *gorm.DB, *explicitPGModel) error { return nil },
			},
		},
	})
	if err != nil {
		t.Fatalf("NewResource with nil DB failed: %v", err)
	}
	if res.DB() != nil {
		t.Fatalf("expected res.DB() == nil, got %v", res.DB())
	}
	if len(res.Fields()) != 2 {
		t.Fatalf("expected 2 resolved fields, got %d", len(res.Fields()))
	}

	routes := res.Routes()
	if len(routes) != 10 {
		t.Fatalf("expected 10 routes (8 CRUD + 2 actions), got %d", len(routes))
	}

	router, err := urls.New(routes...)
	if err != nil {
		t.Fatalf("urls.New: %v", err)
	}

	// Serving ANY route with DB == nil must fail closed with HTTP 503.
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/articles/"},
		{http.MethodGet, "/articles/new"},
		{http.MethodPost, "/articles/new"},
		{http.MethodGet, "/articles/1"},
		{http.MethodGet, "/articles/1/edit"},
		{http.MethodPost, "/articles/1/edit"},
		{http.MethodGet, "/articles/1/delete"},
		{http.MethodPost, "/articles/1/delete"},
		{http.MethodPost, "/articles/1/archive"},
		{http.MethodPost, "/articles/actions/reindex"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s with nil DB: status = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}

	// Field validation still runs identically when DB == nil.
	if _, err := views.NewResource(views.ResourceConfig[explicitPGModel]{
		DB:        nil,
		Prefix:    "/articles",
		Namespace: "articles",
		Scope:     scope,
		Policy:    policy,
		Fields:    []views.Field{{Name: "NonExistent"}},
	}); err == nil {
		t.Fatal("NewResource with nil DB accepted unknown field")
	}
}

func TestResourceMultiFieldDefaultOrderPostgres(t *testing.T) {
	db := resourceIntegrationDB(t)

	seed := []resTask{
		{TenantID: 1, OwnerID: 1, Title: "Alpha", Status: "open", Active: false},
		{TenantID: 1, OwnerID: 1, Title: "Zulu", Status: "open", Active: true},
		{TenantID: 1, OwnerID: 1, Title: "Bravo", Status: "done", Active: true},
		{TenantID: 1, OwnerID: 1, Title: "Charlie", Status: "open", Active: false},
		{TenantID: 1, OwnerID: 1, Title: "Bravo", Status: "open", Active: true},
	}
	for i := range seed {
		wantActive := seed[i].Active
		if err := db.Create(&seed[i]).Error; err != nil {
			t.Fatal(err)
		}
		if !wantActive {
			if err := db.Model(&seed[i]).Update("active", false).Error; err != nil {
				t.Fatal(err)
			}
			seed[i].Active = false
		}
	}

	bravoFirst := seed[2]
	bravoSecond := seed[4]
	zulu := seed[1]
	alpha := seed[0]
	charlie := seed[3]

	fetchOrder := func(t *testing.T, defaultOrder, rawQuery string) []string {
		t.Helper()
		var got []string
		res, err := views.NewResource(views.ResourceConfig[resTask]{
			DB:           db,
			CSRFToken:    func(context.Context) string { return "tok" },
			Prefix:       "/tasks",
			Namespace:    "tasks",
			Scope:        views.TenantScope[resTask](func(*http.Request) int64 { return 1 }),
			Policy:       views.PolicyFunc[resTask](func(*http.Request, views.Operation, *resTask) bool { return true }),
			DefaultOrder: defaultOrder,
			Fields: []views.Field{
				{Name: "Title", Required: true, Sortable: true},
				{Name: "Active", Sortable: true},
				{Name: "Status"},
			},
			RenderList: func(w http.ResponseWriter, _ *http.Request, ctx views.ListContext[resTask]) error {
				for _, item := range ctx.Items {
					got = append(got, fmt.Sprintf("%t:%s:%d", item.Active, item.Title, item.ID))
				}
				w.WriteHeader(http.StatusOK)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("NewResource(DefaultOrder=%q): %v", defaultOrder, err)
		}
		router, err := urls.New(res.Routes()...)
		if err != nil {
			t.Fatalf("urls.New: %v", err)
		}
		target := "/tasks/"
		if rawQuery != "" {
			target += "?" + rawQuery
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s (DefaultOrder=%q): status=%d", target, defaultOrder, rec.Code)
		}
		return got
	}

	fmtTask := func(task resTask) string {
		return fmt.Sprintf("%t:%s:%d", task.Active, task.Title, task.ID)
	}

	wantMulti := []string{
		fmtTask(bravoFirst),
		fmtTask(bravoSecond),
		fmtTask(zulu),
		fmtTask(alpha),
		fmtTask(charlie),
	}
	if got := fetchOrder(t, "-active,title", ""); strings.Join(got, ",") != strings.Join(wantMulti, ",") {
		t.Fatalf("DefaultOrder=-active,title:\n got: %v\nwant: %v", got, wantMulti)
	}
	if got := fetchOrder(t, "-Active, title", ""); strings.Join(got, ",") != strings.Join(wantMulti, ",") {
		t.Fatalf("DefaultOrder=-Active, title:\n got: %v\nwant: %v", got, wantMulti)
	}

	// Explicit query param ?o=-title overrides multi-field DefaultOrder.
	wantOverride := []string{
		fmtTask(zulu),
		fmtTask(charlie),
		fmtTask(bravoFirst),
		fmtTask(bravoSecond),
		fmtTask(alpha),
	}
	if got := fetchOrder(t, "-active,title", "o=-title"); strings.Join(got, ",") != strings.Join(wantOverride, ",") {
		t.Fatalf("DefaultOrder=-active,title with ?o=-title:\n got: %v\nwant: %v", got, wantOverride)
	}

	// Single-field DefaultOrder remains backward-compatible.
	if got := fetchOrder(t, "-title", ""); strings.Join(got, ",") != strings.Join(wantOverride, ",") {
		t.Fatalf("DefaultOrder=-title:\n got: %v\nwant: %v", got, wantOverride)
	}

	// Explicit PK descending in multi-field DefaultOrder does not duplicate PK ascending.
	wantPKDesc := []string{
		fmtTask(bravoSecond),
		fmtTask(bravoFirst),
		fmtTask(zulu),
		fmtTask(charlie),
		fmtTask(alpha),
	}
	if got := fetchOrder(t, "-active,-id", ""); strings.Join(got, ",") != strings.Join(wantPKDesc, ",") {
		t.Fatalf("DefaultOrder=-active,-id:\n got: %v\nwant: %v", got, wantPKDesc)
	}
}

type floatWidgetItem struct {
	ID       int64    `gorm:"primaryKey"`
	Title    string   `gorm:"not null"`
	Price    float64  `gorm:"not null"`
	Ratio    float32  `gorm:"not null"`
	Discount *float64 `gorm:""`
	Qty      int      `gorm:"not null"`
}

func (floatWidgetItem) TableName() string { return "views_float_widget_items" }

func TestViewsFloatStepInferenceAndRendering(t *testing.T) {
	db := offlineDB(t)

	// 1. views.BuildFieldProps forwards Step.
	props := views.BuildFieldProps([]views.Field{
		{Name: "Price", Input: "price", Widget: "number", Step: "any"},
		{Name: "Qty", Input: "qty", Widget: "number"},
	}, nil, nil)
	if len(props) != 2 || props[0].Step != "any" || props[1].Step != "" {
		t.Fatalf("BuildFieldProps Step mismatch: %+v", props)
	}

	// 2. views.Create infers step="any" for float columns and leaves int columns without step.
	var createProps []form.FieldProps
	createHandler, err := views.Create[floatWidgetItem](views.CreateConfig[floatWidgetItem]{
		DB: db,
		Form: model.Config[floatWidgetItem]{
			Fields: []model.Field{
				{Name: "Title", Required: true},
				{Name: "Price"},
				{Name: "Ratio"},
				{Name: "Discount"},
				{Name: "Qty"},
			},
		},
		Authorize:  func(*http.Request, *floatWidgetItem) bool { return true },
		SuccessURL: func(*http.Request, *floatWidgetItem) string { return "/items/" },
		Render: func(w http.ResponseWriter, _ *http.Request, status int, state views.FormState[floatWidgetItem]) error {
			createProps = state.Fields()
			w.WriteHeader(status)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	createHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/items/new", nil))
	if rec.Code != http.StatusOK || len(createProps) != 5 {
		t.Fatalf("status=%d fields=%+v", rec.Code, createProps)
	}
	if createProps[1].Type != "number" || createProps[1].Step != "any" {
		t.Errorf("Price FieldProps = %+v, want number step=any", createProps[1])
	}
	if createProps[2].Type != "number" || createProps[2].Step != "any" {
		t.Errorf("Ratio FieldProps = %+v, want number step=any", createProps[2])
	}
	if createProps[3].Type != "number" || createProps[3].Step != "any" {
		t.Errorf("Discount (*float64) FieldProps = %+v, want number step=any", createProps[3])
	}
	if createProps[4].Type != "number" || createProps[4].Step != "" {
		t.Errorf("Qty FieldProps = %+v, want number step=\"\"", createProps[4])
	}

	// 3. views.NewResource infers step="any" for float fields (both inferred and explicit Widget:"number"),
	// respects explicit Step, leaves int fields without step, and renders step="any" in HTML.
	res, err := views.NewResource(views.ResourceConfig[floatWidgetItem]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "csrf-tok" },
		Prefix:    "/items",
		Namespace: "items",
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:    views.PolicyFunc[floatWidgetItem](func(*http.Request, views.Operation, *floatWidgetItem) bool { return true }),
		Fields: []views.Field{
			{Name: "Title", Required: true},
			{Name: "Price"},
			{Name: "Ratio", Widget: "number"},
			{Name: "Discount", Step: "0.01"},
			{Name: "Qty"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved := res.Fields()
	if resolved[1].Step != "any" || resolved[2].Step != "any" || resolved[3].Step != "0.01" || resolved[4].Step != "" {
		t.Fatalf("resolved Resource field steps mismatch: %+v", resolved)
	}
	router, err := urls.New(res.Routes()...)
	if err != nil {
		t.Fatal(err)
	}
	formRec := httptest.NewRecorder()
	router.ServeHTTP(formRec, httptest.NewRequest(http.MethodGet, "/items/new", nil))
	if formRec.Code != http.StatusOK {
		t.Fatalf("GET /items/new status=%d: %s", formRec.Code, formRec.Body.String())
	}
	body := formRec.Body.String()
	inputTag := func(id string) string {
		t.Helper()
		idx := strings.Index(body, `id="`+id+`"`)
		if idx < 0 {
			t.Fatalf("missing input %s in:\n%s", id, body)
		}
		end := strings.Index(body[idx:], ">")
		if end < 0 {
			t.Fatalf("unterminated input %s", id)
		}
		return body[idx : idx+end+1]
	}
	if tag := inputTag("field-price"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="any"`) {
		t.Errorf("field-price want type=number step=any, got: %s", tag)
	}
	if tag := inputTag("field-ratio"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="any"`) {
		t.Errorf("field-ratio want type=number step=any, got: %s", tag)
	}
	if tag := inputTag("field-discount"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="0.01"`) {
		t.Errorf("field-discount want type=number step=0.01, got: %s", tag)
	}
	if tag := inputTag("field-qty"); !strings.Contains(tag, `type="number"`) || strings.Contains(tag, `step=`) {
		t.Errorf("field-qty want type=number without step, got: %s", tag)
	}
}

func TestResourceListHTMXScriptAndNoStoreHeaders(t *testing.T) {
	db := resourceIntegrationDB(t)
	task := resTask{TenantID: 1, OwnerID: 1, Title: "Browser Task", Status: "open", Active: true}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}

	res, err := views.NewResource(views.ResourceConfig[resTask]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "csrf-secret-tok" },
		Prefix:    "/tasks",
		Namespace: "tasks",
		Title:     "Tasks",
		Singular:  "Task",
		Scope:     views.TenantScope[resTask](func(*http.Request) int64 { return 1 }),
		Policy:    views.PolicyFunc[resTask](func(*http.Request, views.Operation, *resTask) bool { return true }),
		Fields: []views.Field{
			{Name: "Title", Required: true, InList: true, Searchable: true, Sortable: true},
			{Name: "Status", InList: true, Filterable: true, Choices: []forms.Choice{{Value: "open", Label: "Open"}, {Value: "done", Label: "Done"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. With cicadel.App{Name: "htmx", Static: htmx.Static()} mounted, list page loads hashed htmx script
	// and both list and detail responses send Cache-Control: no-store.
	appWithHTMX := apptest.New(t, apptest.Settings(), []cicadel.App{
		{Name: "htmx", Static: htmx.Static()},
		{Name: "tasks", Routes: res.Routes()},
	})
	client := apptest.NewClient(appWithHTMX)

	listResp := client.Get(t, "/tasks/").
		Status(t, http.StatusOK).
		Header(t, "Cache-Control", "no-store").
		Contains(t, "Browser Task")
	listBody := listResp.BodyString()
	scriptStart := strings.Index(listBody, `<script src="/static/htmx/`)
	if scriptStart < 0 {
		t.Fatalf("list page missing hashed /static/htmx/ script tag:\n%s", listBody)
	}
	srcStart := scriptStart + len(`<script src="`)
	srcEnd := strings.IndexByte(listBody[srcStart:], '"')
	if srcEnd < 0 {
		t.Fatalf("malformed script tag in list page:\n%s", listBody[scriptStart:])
	}
	scriptURL := listBody[srcStart : srcStart+srcEnd]
	if !strings.Contains(listBody[scriptStart:srcStart+srcEnd+25], `defer></script>`) {
		t.Fatalf("expected deferred htmx script tag, got: %s", listBody[scriptStart:min(len(listBody), scriptStart+120)])
	}
	// Serving the emitted hashed htmx URL must succeed with JS content.
	client.Get(t, scriptURL).
		Status(t, http.StatusOK).
		HeaderContains(t, "Content-Type", "javascript")

	// Partial HTMX list response must also send Cache-Control: no-store and omit full document <script>.
	partialResp := client.Request(t, http.MethodGet, "/tasks/?q=Browser", nil, http.Header{
		"HX-Request":      {"true"},
		"HX-Request-Type": {"partial"},
	}).
		Status(t, http.StatusOK).
		Header(t, "Cache-Control", "no-store").
		Contains(t, "Browser Task")
	if strings.Contains(partialResp.BodyString(), "<script") {
		t.Fatalf("partial list fragment should not include document <script>:\n%s", partialResp.BodyString())
	}

	// Detail page must send Cache-Control: no-store.
	client.Get(t, fmt.Sprintf("/tasks/%d", task.ID)).
		Status(t, http.StatusOK).
		Header(t, "Cache-Control", "no-store").
		Contains(t, "Browser Task")

	// 2. Standalone rendering without the htmx static app must still succeed cleanly.
	router, err := urls.New(res.Routes()...)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tasks/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("standalone list without htmx app failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("standalone list Cache-Control = %q, want no-store", got)
	}
	if !strings.Contains(rec.Body.String(), "Browser Task") {
		t.Fatalf("standalone list missing item: %s", rec.Body.String())
	}
}
