package admin_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type bridgeCategory struct {
	ID       int64  `gorm:"primaryKey"`
	TenantID int64  `gorm:"not null"`
	Name     string `gorm:"not null"`
}

func (bridgeCategory) TableName() string { return "admin_bridge_categories" }

type bridgeTask struct {
	ID         int64  `gorm:"primaryKey"`
	TenantID   int64  `gorm:"not null"`
	OwnerID    int64  `gorm:"not null"`
	CategoryID *int64 `gorm:""`
	Title      string `gorm:"not null"`
	Status     string `gorm:"not null;default:'open'"`
	Notes      string `gorm:"not null;default:''"`
	Version    int64  `gorm:"not null;default:1"`
}

func (bridgeTask) TableName() string { return "admin_bridge_tasks" }

type bridgeStaff struct{}

func (bridgeStaff) Member(r *http.Request) (admin.Member, bool) {
	switch r.Header.Get("X-Staff") {
	case "ada":
		return admin.Member{ID: 1, Name: "ada"}, true
	case "bob":
		return admin.Member{ID: 2, Name: "bob"}, true
	default:
		return admin.Member{}, false
	}
}

func (bridgeStaff) HasPermission(_ context.Context, m admin.Member, permission string) (bool, error) {
	switch m.ID {
	case 1:
		return strings.HasPrefix(permission, "bridge_tasks.") || strings.HasPrefix(permission, "tasks_task."), nil
	case 2:
		// Bob has view and update permissions on the model, so object policy denial can be verified.
		return permission == "bridge_tasks.view" || permission == "bridge_tasks.update", nil
	default:
		return false, nil
	}
}

func TestFromResourceValidation(t *testing.T) {
	if _, err := admin.FromResource[bridgeTask](nil); err == nil {
		t.Fatal("expected error for nil resource")
	}
	if err := admin.RegisterResource[bridgeTask](nil, nil); err == nil {
		t.Fatal("expected error for nil site")
	}

	db := postgres.New(t).DB
	res, err := views.NewResource(views.ResourceConfig[bridgeTask]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "tok" },
		Prefix:    "/tasks",
		Namespace: "tasks",
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:    views.PolicyAuthenticated[bridgeTask](func(*http.Request) bool { return true }),
		Fields:    []views.Field{{Name: "Title", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.FromResource(res, admin.ResourceBridge[bridgeTask]{}, admin.ResourceBridge[bridgeTask]{}); err == nil {
		t.Fatal("expected error for multiple ResourceBridge values")
	}
	if _, err := admin.FromResource(res, admin.ResourceBridge[bridgeTask]{Slug: "INVALID SLUG"}); err == nil {
		t.Fatal("expected error for invalid Slug")
	}
}

func TestRegisterResourcePostgres(t *testing.T) {
	f := postgres.New(t)
	db := f.DB
	if err := db.Exec(`
		CREATE TABLE admin_bridge_categories (
			id bigserial PRIMARY KEY,
			tenant_id bigint NOT NULL,
			name text NOT NULL
		);
		CREATE TABLE admin_bridge_tasks (
			id bigserial PRIMARY KEY,
			tenant_id bigint NOT NULL,
			owner_id bigint NOT NULL,
			category_id bigint REFERENCES admin_bridge_categories(id),
			title text NOT NULL,
			status text NOT NULL DEFAULT 'open',
			notes text NOT NULL DEFAULT '',
			version bigint NOT NULL DEFAULT 1
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	catT1 := bridgeCategory{TenantID: 1, Name: "Backend"}
	catT2 := bridgeCategory{TenantID: 2, Name: "SecretT2"}
	if err := db.Create(&catT1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&catT2).Error; err != nil {
		t.Fatal(err)
	}

	tenantID := func(r *http.Request) int64 {
		n, _ := strconv.ParseInt(r.Header.Get("X-Tenant"), 10, 64)
		if n == 0 {
			return 1
		}
		return n
	}
	userID := func(r *http.Request) int64 {
		switch r.Header.Get("X-Staff") {
		case "ada":
			return 1
		case "bob":
			return 2
		default:
			return 0
		}
	}

	res, err := views.NewResource(views.ResourceConfig[bridgeTask]{
		DB:           db,
		CSRFToken:    func(context.Context) string { return "csrf-ok" },
		Prefix:       "/tasks",
		Namespace:    "bridge_tasks",
		Title:        "Bridge Tasks",
		Singular:     "Bridge Task",
		VersionField: "Version",
		Scope:        views.TenantScope[bridgeTask](tenantID),
		Policy:       views.PolicyOwner[bridgeTask](userID, func(t *bridgeTask) int64 { return t.OwnerID }),
		DefaultOrder: "-title",
		Seed: func(r *http.Request) bridgeTask {
			return bridgeTask{TenantID: tenantID(r), OwnerID: userID(r)}
		},
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true},
			{Name: "Title", Label: "Title", Required: true, MaxRunes: 120, Searchable: true, Sortable: true},
			{
				Name:       "Status",
				Label:      "Status",
				Widget:     "select",
				Filterable: true,
				Choices:    []forms.Choice{{Value: "open", Label: "Open"}, {Value: "done", Label: "Done"}},
			},
			{
				Name:       "CategoryID",
				Label:      "Category",
				Filterable: true,
				Related: views.RelatedFor(views.RelatedConfig[bridgeCategory]{
					Scope: views.TenantScope[bridgeCategory](tenantID),
				}),
			},
			{Name: "Notes", Label: "Notes", Widget: "textarea", MaxRunes: 500},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pre-seed one task owned by Ada (ID 1) and one owned by Bob (ID 2) in Tenant 1, plus one in Tenant 2.
	adaTask := bridgeTask{TenantID: 1, OwnerID: 1, CategoryID: &catT1.ID, Title: "Alpha Task", Status: "open", Notes: "hello", Version: 1}
	bobTask := bridgeTask{TenantID: 1, OwnerID: 2, CategoryID: &catT1.ID, Title: "Beta Task", Status: "done", Notes: "bob", Version: 1}
	t2Task := bridgeTask{TenantID: 2, OwnerID: 1, CategoryID: &catT2.ID, Title: "Tenant2 Task", Status: "open", Notes: "hidden", Version: 1}
	for _, row := range []*bridgeTask{&adaTask, &bobTask, &t2Task} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	site, err := admin.NewSite(admin.SiteConfig{
		DB:         db,
		Staff:      bridgeStaff{},
		CSRFToken:  func(context.Context) string { return "csrf-ok" },
		Middleware: []cicadel.Middleware{func(next http.Handler) http.Handler { return next }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RegisterResource(site, res, admin.ResourceBridge[bridgeTask]{
		PermissionModel: "tasks_task",
		Actions:         []admin.BulkAction[bridgeTask]{admin.DeleteSelected[bridgeTask]()},
	}); err != nil {
		t.Fatal(err)
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App()})
	if err := (management.Manager{App: app, DB: db}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	do := func(method, path, staffName, tenant string, form url.Values) *httptest.ResponseRecorder {
		var body string
		if form != nil {
			body = form.Encode()
		}
		req := httptest.NewRequest(method, "http://testserver"+path, strings.NewReader(body))
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if staffName != "" {
			req.Header.Set("X-Staff", staffName)
		}
		if tenant != "" {
			req.Header.Set("X-Tenant", tenant)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}

	// 1. Unauthenticated / non-staff -> 403.
	if w := do(http.MethodGet, "/admin/bridge_tasks/", "", "1", nil); w.Code != http.StatusForbidden {
		t.Fatalf("anonymous admin list=%d want 403", w.Code)
	}

	// 2. Ada lists tenant 1: sees Alpha Task (with resolved Category label "Backend"), never Tenant2 Task,
	//    and PolicyOwner hides Bob's row in list view.
	listW := do(http.MethodGet, "/admin/bridge_tasks/?q=Alpha&Status=open&o=-Title", "ada", "1", nil)
	if listW.Code != http.StatusOK {
		t.Fatalf("ada list=%d body=%s", listW.Code, listW.Body.String())
	}
	listBody := listW.Body.String()
	if !strings.Contains(listBody, "Alpha Task") || !strings.Contains(listBody, "Backend") || strings.Contains(listBody, "Beta Task") || strings.Contains(listBody, "Tenant2 Task") {
		t.Fatalf("unexpected list output: %s", listBody)
	}

	// 3. Object policy denial: Ada cannot open or update Bob's task (403); Tenant 2 task is 404.
	if w := do(http.MethodGet, "/admin/bridge_tasks/"+strconv.FormatInt(bobTask.ID, 10), "ada", "1", nil); w.Code != http.StatusForbidden {
		t.Fatalf("ada editing bob task=%d want 403", w.Code)
	}
	if w := do(http.MethodGet, "/admin/bridge_tasks/"+strconv.FormatInt(t2Task.ID, 10), "ada", "1", nil); w.Code != http.StatusNotFound {
		t.Fatalf("ada reading tenant2 task=%d want 404", w.Code)
	}

	// 4. Create via admin form (verifying Related FK FOR SHARE validation rejects Tenant 2 category!).
	badCreate := do(http.MethodPost, "/admin/bridge_tasks/new", "ada", "1", url.Values{
		"csrf_token": {"csrf-ok"},
		"Title":      {"Cross Tenant FK"},
		"Status":     {"open"},
		"CategoryID": {strconv.FormatInt(catT2.ID, 10)},
		"Notes":      {"nope"},
	})
	if badCreate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-tenant category create=%d want 422: %s", badCreate.Code, badCreate.Body.String())
	}

	goodCreate := do(http.MethodPost, "/admin/bridge_tasks/new", "ada", "1", url.Values{
		"csrf_token": {"csrf-ok"},
		"Title":      {"Gamma Task"},
		"Status":     {"open"},
		"CategoryID": {strconv.FormatInt(catT1.ID, 10)},
		"Notes":      {"created via admin"},
	})
	if goodCreate.Code != http.StatusSeeOther {
		t.Fatalf("valid admin create=%d want 303: %s", goodCreate.Code, goodCreate.Body.String())
	}
	var gamma bridgeTask
	if err := db.Where("title = ?", "Gamma Task").First(&gamma).Error; err != nil {
		t.Fatalf("load created task: %v", err)
	}
	if gamma.TenantID != 1 || gamma.OwnerID != 1 {
		t.Fatalf("unexpected seed values: %+v", gamma)
	}

	// 5. Optimistic lock 409 on stale _version, then valid update, then delete.
	staleEdit := do(http.MethodPost, "/admin/bridge_tasks/"+strconv.FormatInt(gamma.ID, 10), "ada", "1", url.Values{
		"csrf_token": {"csrf-ok"},
		"_version":   {"999"},
		"Title":      {"Gamma Updated"},
		"Status":     {"done"},
		"CategoryID": {strconv.FormatInt(catT1.ID, 10)},
		"Notes":      {"stale"},
	})
	if staleEdit.Code != http.StatusConflict {
		t.Fatalf("stale edit=%d want 409: %s", staleEdit.Code, staleEdit.Body.String())
	}

	okEdit := do(http.MethodPost, "/admin/bridge_tasks/"+strconv.FormatInt(gamma.ID, 10), "ada", "1", url.Values{
		"csrf_token": {"csrf-ok"},
		"_version":   {strconv.FormatInt(gamma.Version, 10)},
		"ID":         {"99999"}, // ReadOnly must be ignored
		"Title":      {"Gamma Updated"},
		"Status":     {"done"},
		"CategoryID": {strconv.FormatInt(catT1.ID, 10)},
		"Notes":      {"updated notes"},
	})
	if okEdit.Code != http.StatusSeeOther {
		t.Fatalf("valid edit=%d want 303: %s", okEdit.Code, okEdit.Body.String())
	}
	var reloaded bridgeTask
	if err := db.First(&reloaded, gamma.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.Title != "Gamma Updated" || reloaded.Status != "done" || reloaded.Version != 2 {
		t.Fatalf("unexpected reloaded task after edit: %+v", reloaded)
	}

	delW := do(http.MethodPost, "/admin/bridge_tasks/"+strconv.FormatInt(gamma.ID, 10)+"/delete", "ada", "1", url.Values{
		"csrf_token": {"csrf-ok"},
		"_version":   {strconv.FormatInt(reloaded.Version, 10)},
	})
	if delW.Code != http.StatusSeeOther {
		t.Fatalf("delete=%d want 303: %s", delW.Code, delW.Body.String())
	}
}

func TestRegisterResourceAdminScopeOverride(t *testing.T) {
	f := postgres.New(t)
	db := f.DB
	if err := db.Exec(`
		CREATE TABLE admin_bridge_tasks (
			id bigserial PRIMARY KEY,
			tenant_id bigint NOT NULL,
			owner_id bigint NOT NULL,
			category_id bigint,
			title text NOT NULL,
			status text NOT NULL DEFAULT 'open',
			notes text NOT NULL DEFAULT '',
			version bigint NOT NULL DEFAULT 1
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	taskT1 := bridgeTask{TenantID: 1, OwnerID: 1, Title: "TenantOneTask", Status: "open", Version: 1}
	taskT2 := bridgeTask{TenantID: 2, OwnerID: 2, Title: "TenantTwoTask", Status: "open", Version: 1}
	if err := db.Create(&taskT1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&taskT2).Error; err != nil {
		t.Fatal(err)
	}

	// Web resource strictly scopes to X-Tenant header (fail closed when missing).
	webScope := func(r *http.Request, q *gorm.DB) *gorm.DB {
		tid, err := strconv.ParseInt(r.Header.Get("X-Tenant"), 10, 64)
		if err != nil || tid <= 0 {
			return nil
		}
		return q.Where("tenant_id = ?", tid)
	}
	res, err := views.NewResource(views.ResourceConfig[bridgeTask]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "csrf-ok" },
		Prefix:    "/tasks",
		Namespace: "tasks",
		Scope:     webScope,
		Policy:    views.PolicyAuthenticated[bridgeTask](func(r *http.Request) bool { return r.Header.Get("X-Staff") != "" }),
		Fields:    []views.Field{{Name: "Title", Required: true, InList: true}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Default (AdminScope nil): inherits webScope and fails closed when tenant header is absent.
	defaultCfg, err := admin.FromResource(res, admin.ResourceBridge[bridgeTask]{Slug: "bridge_tasks"})
	if err != nil {
		t.Fatal(err)
	}
	reqNoTenant := httptest.NewRequest(http.MethodGet, "/admin/bridge_tasks", nil)
	reqNoTenant.Header.Set("X-Staff", "ada")
	if got := defaultCfg.Scope(reqNoTenant, db.Model(&bridgeTask{})); got != nil {
		t.Fatalf("expected nil (fail-closed) scope when AdminScope unset and tenant missing, got %v", got)
	}

	// 2. Explicit AdminScope override: superuser ("ada") sees all tenants; non-superuser ("bob")
	// is scoped to X-Tenant; missing/unknown staff fails closed (returns nil).
	site, err := admin.NewSite(admin.SiteConfig{
		DB:        db,
		Staff:     bridgeStaff{},
		CSRFToken: func(context.Context) string { return "csrf-ok" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RegisterResource(site, res, admin.ResourceBridge[bridgeTask]{
		Slug: "bridge_tasks",
		AdminScope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			switch r.Header.Get("X-Staff") {
			case "ada":
				return q // superuser sees all tenants
			case "bob":
				return webScope(r, q)
			default:
				return nil // fail closed
			}
		},
	}); err != nil {
		t.Fatal(err)
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App()})
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	getList := func(staff, tenant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://testserver/admin/bridge_tasks/", nil)
		if staff != "" {
			req.Header.Set("X-Staff", staff)
		}
		if tenant != "" {
			req.Header.Set("X-Tenant", tenant)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}

	// Superuser ("ada") sees both tenants even without X-Tenant header.
	adaW := getList("ada", "")
	if adaW.Code != http.StatusOK {
		t.Fatalf("ada list=%d want 200: %s", adaW.Code, adaW.Body.String())
	}
	if !strings.Contains(adaW.Body.String(), "TenantOneTask") || !strings.Contains(adaW.Body.String(), "TenantTwoTask") {
		t.Fatalf("expected superuser to see both tenants, got: %s", adaW.Body.String())
	}

	// Non-superuser staff ("bob") with tenant 2 sees only TenantTwoTask.
	bobW := getList("bob", "2")
	if bobW.Code != http.StatusOK {
		t.Fatalf("bob list=%d want 200: %s", bobW.Code, bobW.Body.String())
	}
	if strings.Contains(bobW.Body.String(), "TenantOneTask") || !strings.Contains(bobW.Body.String(), "TenantTwoTask") {
		t.Fatalf("expected bob to see only TenantTwoTask, got: %s", bobW.Body.String())
	}

	// Non-superuser staff ("bob") without tenant fails closed (AdminScope returns nil).
	bobFailW := getList("bob", "")
	if strings.Contains(bobFailW.Body.String(), "TenantOneTask") || strings.Contains(bobFailW.Body.String(), "TenantTwoTask") {
		t.Fatalf("expected fail-closed empty/denied response when AdminScope returns nil, got %d: %s", bobFailW.Code, bobFailW.Body.String())
	}
}

type explicitTypeCategory struct {
	ID   int64  `gorm:"primaryKey;type:bigint"`
	Name string `gorm:"type:varchar(80);not null"`
}

func (explicitTypeCategory) TableName() string { return "admin_explicit_categories" }

type explicitTypeItem struct {
	ID         int64                 `gorm:"primaryKey;type:bigint"`
	CategoryID *int64                `gorm:"type:bigint"`
	Category   *explicitTypeCategory `gorm:"foreignKey:CategoryID"`
	Title      string                `gorm:"type:varchar(80);not null"`
	Notes      string                `gorm:"type:text;not null;default:''"`
	Status     string                `gorm:"type:varchar(24);not null;default:'open'"`
	Priority   int                   `gorm:"type:integer;not null;default:1"`
	Weight     float64               `gorm:"type:double precision;not null;default:1.0"`
	Published  bool                  `gorm:"type:boolean;not null;default:false"`
}

func (explicitTypeItem) TableName() string { return "admin_explicit_items" }

func TestExplicitPostgresColumnTypes(t *testing.T) {
	f := postgres.New(t)
	db := f.DB
	if err := db.Exec(`
		CREATE TABLE admin_explicit_categories (
			id bigserial PRIMARY KEY,
			name varchar(80) NOT NULL
		);
		CREATE TABLE admin_explicit_items (
			id bigserial PRIMARY KEY,
			category_id bigint REFERENCES admin_explicit_categories(id),
			title varchar(80) NOT NULL,
			notes text NOT NULL DEFAULT '',
			status varchar(24) NOT NULL DEFAULT 'open',
			priority integer NOT NULL DEFAULT 1,
			weight double precision NOT NULL DEFAULT 1.0,
			published boolean NOT NULL DEFAULT false
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	cat := explicitTypeCategory{Name: "Infrastructure"}
	if err := db.Create(&cat).Error; err != nil {
		t.Fatal(err)
	}
	item1 := explicitTypeItem{
		CategoryID: &cat.ID,
		Title:      "Alpha Service",
		Notes:      "Postgres text column notes",
		Status:     "open",
		Priority:   2,
		Weight:     3.5,
		Published:  true,
	}
	item2 := explicitTypeItem{
		Title:     "Beta Worker",
		Notes:     "Other item",
		Status:    "closed",
		Priority:  1,
		Weight:    1.0,
		Published: false,
	}
	if err := db.Create(&item1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&item2).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Direct admin.Register with explicit PostgreSQL gorm:"type:..." columns
	// across Search (direct varchar/text + related varchar), Filters (bool, varchar, int, float),
	// Autocomplete (bigint PK/FK + varchar search), and inferred widgets.
	siteDirect, err := admin.NewSite(admin.SiteConfig{
		DB:        db,
		Staff:     bridgeStaff{},
		CSRFToken: func(context.Context) string { return "csrf-ok" },
	})
	if err != nil {
		t.Fatal(err)
	}
	ac, err := admin.NewAutocomplete(admin.AutocompleteConfig[explicitTypeCategory]{
		DB:     db,
		Scope:  func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Search: []string{"Name"},
	})
	if err != nil {
		t.Fatalf("admin.NewAutocomplete failed on explicit varchar/bigint tags: %v", err)
	}
	if err := admin.Register(siteDirect, admin.Config[explicitTypeItem]{
		Slug:  "bridge_tasks",
		Title: "Explicit Direct",
		Fields: []admin.Field{
			{Name: "Title", Required: true},
			{Name: "Notes"},
			{Name: "Status", Choices: []forms.Choice{{Value: "open", Label: "Open"}, {Value: "closed", Label: "Closed"}}},
			{Name: "Priority"},
			{Name: "Weight"},
			{Name: "Published"},
			{Name: "CategoryID", Autocomplete: ac},
		},
		Search: []string{"Title", "Notes", "Category.Name"},
		Filters: []admin.Filter{
			{Name: "Published"},
			{Name: "Status", Choices: func(*http.Request) ([]forms.Choice, error) {
				return []forms.Choice{{Value: "open", Label: "Open"}, {Value: "closed", Label: "Closed"}}, nil
			}},
			{Name: "Priority", Choices: func(*http.Request) ([]forms.Choice, error) {
				return []forms.Choice{{Value: "1", Label: "Low"}, {Value: "2", Label: "High"}}, nil
			}},
			{Name: "Weight", Choices: func(*http.Request) ([]forms.Choice, error) {
				return []forms.Choice{{Value: "3.5", Label: "Heavy"}}, nil
			}},
		},
		Ordering: []string{"Title", "Priority"},
		Scope:    func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Authorize: func(r *http.Request, _ admin.Action, _ *explicitTypeItem) bool {
			return r.Header.Get("X-Staff") == "ada"
		},
	}); err != nil {
		t.Fatalf("admin.Register failed on explicit PostgreSQL column types: %v", err)
	}

	appDirect := apptest.New(t, apptest.Settings(), []cicadel.App{siteDirect.App()})
	if err := appDirect.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = appDirect.Close(context.Background()) })

	// Search by varchar column, text column, and related varchar column.
	for _, q := range []string{"Alpha", "Postgres", "Infrastructure"} {
		req := httptest.NewRequest(http.MethodGet, "http://testserver/admin/bridge_tasks/?q="+url.QueryEscape(q), nil)
		req.Header.Set("X-Staff", "ada")
		w := httptest.NewRecorder()
		appDirect.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("direct search %q status=%d want 200: %s", q, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "Alpha Service") || strings.Contains(w.Body.String(), "Beta Worker") {
			t.Fatalf("direct search %q unexpected rows: %s", q, w.Body.String())
		}
	}

	// Filter by boolean, varchar, integer, and double precision columns.
	reqFilter := httptest.NewRequest(http.MethodGet, "http://testserver/admin/bridge_tasks/?Published=true&Status=open&Priority=2&Weight=3.5", nil)
	reqFilter.Header.Set("X-Staff", "ada")
	wFilter := httptest.NewRecorder()
	appDirect.ServeHTTP(wFilter, reqFilter)
	if wFilter.Code != http.StatusOK {
		t.Fatalf("direct filter status=%d want 200: %s", wFilter.Code, wFilter.Body.String())
	}
	if !strings.Contains(wFilter.Body.String(), "Alpha Service") || strings.Contains(wFilter.Body.String(), "Beta Worker") {
		t.Fatalf("direct filter unexpected rows: %s", wFilter.Body.String())
	}

	// Verify inferred widget types on the create form (checkbox for boolean, number for integer/float).
	reqNew := httptest.NewRequest(http.MethodGet, "http://testserver/admin/bridge_tasks/new", nil)
	reqNew.Header.Set("X-Staff", "ada")
	wNew := httptest.NewRecorder()
	appDirect.ServeHTTP(wNew, reqNew)
	if wNew.Code != http.StatusOK {
		t.Fatalf("direct new form status=%d want 200: %s", wNew.Code, wNew.Body.String())
	}
	bodyNew := wNew.Body.String()
	if !strings.Contains(bodyNew, `type="checkbox"`) || !strings.Contains(bodyNew, `type="number"`) {
		t.Fatalf("expected inferred checkbox and number inputs for explicit PostgreSQL types, got: %s", bodyNew)
	}
	if !strings.Contains(bodyNew, `id="Weight" name="Weight" type="number"`) || !strings.Contains(bodyNew, `step="any"`) {
		t.Fatalf("expected float field Weight to render type=number with step=any, got: %s", bodyNew)
	}
	priorityIdx := strings.Index(bodyNew, `id="Priority"`)
	if priorityIdx < 0 {
		t.Fatalf("missing Priority input: %s", bodyNew)
	}
	priorityTagEnd := strings.Index(bodyNew[priorityIdx:], ">")
	if priorityTagEnd < 0 || strings.Contains(bodyNew[priorityIdx:priorityIdx+priorityTagEnd], `step=`) {
		t.Fatalf("integer field Priority should not emit step attr: %s", bodyNew[priorityIdx:min(len(bodyNew), priorityIdx+200)])
	}

	// 2. Bridged admin.RegisterResource from views.Resource with explicit PostgreSQL types.
	res, err := views.NewResource(views.ResourceConfig[explicitTypeItem]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "csrf-ok" },
		Prefix:    "/items",
		Namespace: "bridge_tasks",
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:    views.PolicyAuthenticated[explicitTypeItem](func(r *http.Request) bool { return r.Header.Get("X-Staff") == "ada" }),
		Fields: []views.Field{
			{Name: "Title", Required: true, InList: true, Searchable: true, Sortable: true},
			{Name: "Notes", InList: true, Searchable: true},
			{Name: "Status", InList: true, Filterable: true, Choices: []forms.Choice{
				{Value: "open", Label: "Open"},
				{Value: "closed", Label: "Closed"},
			}},
			{Name: "Published", InList: true, Filterable: true},
			{Name: "CategoryID", InList: true, Filterable: true, Related: views.RelatedFor(views.RelatedConfig[explicitTypeCategory]{
				Scope: func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
			})},
		},
	})
	if err != nil {
		t.Fatalf("views.NewResource failed: %v", err)
	}

	siteBridged, err := admin.NewSite(admin.SiteConfig{
		DB:        db,
		Staff:     bridgeStaff{},
		CSRFToken: func(context.Context) string { return "csrf-ok" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RegisterResource(siteBridged, res, admin.ResourceBridge[explicitTypeItem]{
		Slug: "bridge_tasks",
	}); err != nil {
		t.Fatalf("admin.RegisterResource failed on explicit PostgreSQL column types: %v", err)
	}

	appBridged := apptest.New(t, apptest.Settings(), []cicadel.App{siteBridged.App()})
	if err := appBridged.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = appBridged.Close(context.Background()) })

	reqBridged := httptest.NewRequest(http.MethodGet, "http://testserver/admin/bridge_tasks/?q=Postgres&Status=open&Published=true", nil)
	reqBridged.Header.Set("X-Staff", "ada")
	wBridged := httptest.NewRecorder()
	appBridged.ServeHTTP(wBridged, reqBridged)
	if wBridged.Code != http.StatusOK {
		t.Fatalf("bridged search/filter status=%d want 200: %s", wBridged.Code, wBridged.Body.String())
	}
	if !strings.Contains(wBridged.Body.String(), "Alpha Service") || strings.Contains(wBridged.Body.String(), "Beta Worker") {
		t.Fatalf("bridged search/filter unexpected rows: %s", wBridged.Body.String())
	}
}

type adminFloatStepItem struct {
	ID       int64   `gorm:"primaryKey"`
	Title    string  `gorm:"not null"`
	Price    float64 `gorm:"not null"`
	Tax      float32 `gorm:"not null"`
	Discount float64 `gorm:"not null"`
	Qty      int     `gorm:"not null"`
}

func (adminFloatStepItem) TableName() string { return "admin_float_step_items" }

func TestAdminFloatStepAttribute(t *testing.T) {
	db := postgres.New(t).DB
	if err := db.Exec(`
		CREATE TABLE admin_float_step_items (
			id BIGSERIAL PRIMARY KEY,
			title TEXT NOT NULL,
			price DOUBLE PRECISION NOT NULL DEFAULT 0,
			tax REAL NOT NULL DEFAULT 0,
			discount DOUBLE PRECISION NOT NULL DEFAULT 0,
			qty INTEGER NOT NULL DEFAULT 0
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	routes, err := admin.Routes(admin.Config[adminFloatStepItem]{
		DB:   db,
		Slug: "float_items",
		Fields: []admin.Field{
			{Name: "Title", Required: true},
			{Name: "Price"},
			{Name: "Tax", Widget: "number"},
			{Name: "Discount", Step: "0.01"},
			{Name: "Qty"},
		},
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Authorize: func(*http.Request, admin.Action, *adminFloatStepItem) bool { return true },
		CSRFToken: func(context.Context) string { return "tok" },
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/float_items/new", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d want 200: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()

	inputTag := func(id string) string {
		t.Helper()
		needle := `id="` + id + `"`
		idx := strings.Index(body, needle)
		if idx < 0 {
			t.Fatalf("missing input %s in:\n%s", id, body)
		}
		end := strings.Index(body[idx:], ">")
		if end < 0 {
			t.Fatalf("unterminated input %s", id)
		}
		return body[idx : idx+end+1]
	}

	if tag := inputTag("Price"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="any"`) {
		t.Errorf("Price float64 input want type=number step=any, got: %s", tag)
	}
	if tag := inputTag("Tax"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="any"`) {
		t.Errorf("Tax float32 input want type=number step=any, got: %s", tag)
	}
	if tag := inputTag("Discount"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="0.01"`) {
		t.Errorf("Discount explicit step input want type=number step=0.01, got: %s", tag)
	}
	if tag := inputTag("Qty"); !strings.Contains(tag, `type="number"`) || strings.Contains(tag, `step=`) {
		t.Errorf("Qty int input want type=number without step, got: %s", tag)
	}
}
