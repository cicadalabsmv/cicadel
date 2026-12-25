package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/ui/kit"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type crossTask struct {
	ID       int64  `gorm:"primaryKey"`
	TenantID int64  `gorm:"not null"`
	OwnerID  int64  `gorm:"not null"`
	Title    string `gorm:"not null"`
	Status   string `gorm:"not null;default:'open'"`
	Secret   string `gorm:"not null;default:'internal-only'"`
	Version  int64  `gorm:"not null;default:1"`
}

func (crossTask) TableName() string { return "cross_surface_tasks" }

type taskInput struct {
	Title  string `json:"title" api:"required,min=2,max=120"`
	Status string `json:"status" api:"required,oneof=open|done"`
}

type taskOutput struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	OwnerID int64  `json:"owner_id"`
}

type crossStaff struct{}

func (crossStaff) Member(r *http.Request) (admin.Member, bool) {
	switch r.Header.Get("X-User") {
	case "ada":
		return admin.Member{ID: 1, Name: "ada"}, true
	case "bob":
		return admin.Member{ID: 2, Name: "bob"}, true
	default:
		return admin.Member{}, false
	}
}

func (crossStaff) HasPermission(_ context.Context, m admin.Member, permission string) (bool, error) {
	switch m.ID {
	case 1:
		return strings.HasPrefix(permission, "tasks.") || strings.HasPrefix(permission, "tasks_task."), nil
	case 2:
		return permission == "tasks.view" || permission == "tasks_task.view", nil
	default:
		return false, nil
	}
}

func TestAPIFromResourceValidation(t *testing.T) {
	if _, err := api.FromResource[crossTask, taskInput, taskOutput](nil, api.ResourceBridge[crossTask, taskInput, taskOutput]{}); err == nil {
		t.Fatal("expected error for nil resource")
	}
	f := postgres.New(t)
	res, err := views.NewResource(views.ResourceConfig[crossTask]{
		DB:        f.DB,
		CSRFToken: func(context.Context) string { return "tok" },
		Prefix:    "/tasks",
		Namespace: "tasks",
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:    views.PolicyAuthenticated[crossTask](func(*http.Request) bool { return true }),
		Fields:    []views.Field{{Name: "Title", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.FromResource(res, api.ResourceBridge[crossTask, taskInput, taskOutput]{
		Public:           true,
		PermissionPrefix: "tasks_task",
	}); err == nil {
		t.Fatal("expected error when Public and PermissionPrefix are both set")
	}
	reg := api.NewRegistry()
	if err := api.RegisterWebResource(reg, res, api.ResourceBridge[crossTask, taskInput, taskOutput]{
		Projection: api.Projection[crossTask, taskOutput]{Map: func(m crossTask) taskOutput {
			return taskOutput{ID: m.ID, Title: m.Title, Status: m.Status, OwnerID: m.OwnerID}
		}},
		Apply: func(m *crossTask, in taskInput, _ bool) error {
			m.Title = in.Title
			m.Status = in.Status
			return nil
		},
		// Neither Public nor Permission* set -> must fail closed!
	}); err == nil {
		t.Fatal("expected fail-closed error when neither Public nor permissions are declared")
	}
}

// TestOneResourceDrivesWebAdminAndAPIPostgres verifies end-to-end on real
// PostgreSQL (-race) that a single views.Resource[T] drives:
//   1) HTML CRUD routes (views.Resource.Routes()),
//   2) /admin/ (admin.RegisterResource), and
//   3) /api/v1/ JSON REST + OpenAPI 3.1 (api.RegisterWebResource),
// all sharing the exact same Field allowlist, Scope, and Policy.
func TestOneResourceDrivesWebAdminAndAPIPostgres(t *testing.T) {
	f := postgres.New(t)
	db := f.DB
	if err := db.Exec(`
		CREATE TABLE cross_surface_tasks (
			id bigserial PRIMARY KEY,
			tenant_id bigint NOT NULL,
			owner_id bigint NOT NULL,
			title text NOT NULL,
			status text NOT NULL DEFAULT 'open',
			secret text NOT NULL DEFAULT 'internal-only',
			version bigint NOT NULL DEFAULT 1
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	userFromReq := func(r *http.Request) int64 {
		if id, ok := api.FromContext(r.Context()); ok && id.User > 0 {
			return id.User
		}
		switch r.Header.Get("X-User") {
		case "ada":
			return 1
		case "bob":
			return 2
		default:
			return 0
		}
	}
	tenantFromReq := func(r *http.Request) int64 {
		if raw := r.Header.Get("X-Tenant"); raw != "" {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
				return n
			}
		}
		return 1
	}

	sessions := security.NewSessions(memstore.New(), false)
	flashMsgs := flash.New(sessions)

	// ONE views.Resource[T] declaration: Field allowlist (Secret excluded!), Scope, Policy.
	taskRes, err := views.NewResource(views.ResourceConfig[crossTask]{
		DB:           db,
		Shell:        kit.ShellConfig{Brand: "Tracker"},
		CSRFToken:    func(context.Context) string { return "csrf-token" },
		Prefix:       "/tasks",
		Namespace:    "tasks",
		Title:        "Tasks",
		Singular:     "Task",
		VersionField: "Version",
		Scope:        views.TenantScope[crossTask](tenantFromReq),
		Policy:       views.PolicyOwner[crossTask](userFromReq, func(t *crossTask) int64 { return t.OwnerID }),
		DefaultOrder: "-title",
		Seed: func(r *http.Request) crossTask {
			return crossTask{TenantID: tenantFromReq(r), OwnerID: userFromReq(r)}
		},
		Fields: []views.Field{
			{Name: "ID", Label: "ID", ReadOnly: true},
			{Name: "Title", Label: "Title", Required: true, MaxRunes: 120, Searchable: true, Sortable: true},
			{
				Name:       "Status",
				Label:      "Status",
				Widget:     "select",
				Filterable: true,
				Sortable:   true,
				Choices:    []forms.Choice{{Value: "open", Label: "Open"}, {Value: "done", Label: "Done"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed records: Ada (owner 1) & Bob (owner 2) in Tenant 1, plus Tenant 2.
	adaSeed := crossTask{TenantID: 1, OwnerID: 1, Title: "Ada Initial", Status: "open", Secret: "top-secret-ada", Version: 1}
	bobSeed := crossTask{TenantID: 1, OwnerID: 2, Title: "Bob Private", Status: "done", Secret: "top-secret-bob", Version: 1}
	t2Seed := crossTask{TenantID: 2, OwnerID: 1, Title: "Tenant2 Task", Status: "open", Secret: "top-secret-t2", Version: 1}
	for _, row := range []*crossTask{&adaSeed, &bobSeed, &t2Seed} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 2) Mount /admin/ via admin.RegisterResource.
	site, err := admin.NewSite(admin.SiteConfig{
		DB:         db,
		Staff:      crossStaff{},
		CSRFToken:  func(context.Context) string { return "csrf-token" },
		Middleware: []cicadel.Middleware{func(next http.Handler) http.Handler { return next }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RegisterResource(site, taskRes, admin.ResourceBridge[crossTask]{
		PermissionModel: "tasks_task",
	}); err != nil {
		t.Fatal(err)
	}

	// 3) Mount /api/v1/ via api.RegisterWebResource.
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(api.Authenticator{
		Scheme: "Bearer",
		Authenticate: func(r *http.Request) (*api.Identity, error) {
			hdr := r.Header.Get("Authorization")
			if hdr == "" {
				return nil, nil
			}
			tok := strings.TrimPrefix(hdr, "Bearer ")
			switch tok {
			case "ada-token":
				return &api.Identity{
					User: 1,
					Permission: func(_ context.Context, p string) (bool, error) {
						return strings.HasPrefix(p, "tasks_task."), nil
					},
				}, nil
			case "bob-token":
				return &api.Identity{
					User: 2,
					Permission: func(_ context.Context, p string) (bool, error) {
						return p == "tasks_task.view" || p == "tasks_task.change", nil
					},
				}, nil
			default:
				return nil, errors.New("invalid token")
			}
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := api.RegisterWebResource(reg, taskRes, api.ResourceBridge[crossTask, taskInput, taskOutput]{
		Prefix:           "/api/v1/",
		Name:             "tasks",
		PermissionPrefix: "tasks_task",
		Projection: api.Projection[crossTask, taskOutput]{Map: func(m crossTask) taskOutput {
			return taskOutput{ID: m.ID, Title: m.Title, Status: m.Status, OwnerID: m.OwnerID}
		}},
		Apply: func(m *crossTask, in taskInput, partial bool) error {
			if !partial || in.Title != "" {
				m.Title = in.Title
			}
			if !partial || in.Status != "" {
				m.Status = in.Status
			}
			if m.TenantID == 0 {
				m.TenantID = 1
			}
			if m.OwnerID == 0 {
				m.OwnerID = 1
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	apiApp := cicadel.App{
		Name:   "api",
		Routes: append(reg.AppRoutes(), api.ErrorRoutes("/api/v1/", "api")...),
	}
	webApp := cicadel.App{
		Name:       "tasks",
		Middleware: []cicadel.Middleware{sessions.LoadAndSave, flashMsgs.Middleware},
		Routes:     taskRes.Routes(),
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App(), webApp, apiApp})
	if err := (management.Manager{App: app, DB: db}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })

	serve := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://testserver"+path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		return w
	}

	// --- Surface 1: HTML CRUD (views.Resource) ---
	webList := serve(http.MethodGet, "/tasks/", "", map[string]string{"X-User": "ada", "X-Tenant": "1"})
	if webList.Code != http.StatusOK || !strings.Contains(webList.Body.String(), "Ada Initial") || strings.Contains(webList.Body.String(), "Bob Private") || strings.Contains(webList.Body.String(), "top-secret") {
		t.Fatalf("web list failed: code=%d body=%s", webList.Code, webList.Body.String())
	}
	if w := serve(http.MethodGet, fmt.Sprintf("/tasks/%d", bobSeed.ID), "", map[string]string{"X-User": "ada"}); w.Code != http.StatusForbidden {
		t.Fatalf("web object policy denial=%d want 403", w.Code)
	}
	webCreate := serve(http.MethodPost, "/tasks/new", url.Values{
		"title":  {"Web Created"},
		"status": {"open"},
	}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-User": "ada"})
	if webCreate.Code != http.StatusSeeOther {
		t.Fatalf("web create=%d want 303: %s", webCreate.Code, webCreate.Body.String())
	}

	// --- Surface 2: Admin (/admin/tasks/) ---
	admList := serve(http.MethodGet, "/admin/tasks/?q=Web&Status=open&o=-Title", "", map[string]string{"X-User": "ada"})
	if admList.Code != http.StatusOK || !strings.Contains(admList.Body.String(), "Web Created") || strings.Contains(admList.Body.String(), "top-secret") {
		t.Fatalf("admin list failed: code=%d body=%s", admList.Code, admList.Body.String())
	}
	if w := serve(http.MethodGet, fmt.Sprintf("/admin/tasks/%d", bobSeed.ID), "", map[string]string{"X-User": "ada"}); w.Code != http.StatusForbidden {
		t.Fatalf("admin object policy denial=%d want 403", w.Code)
	}
	admCreate := serve(http.MethodPost, "/admin/tasks/new", url.Values{
		"csrf_token": {"csrf-token"},
		"Title":      {"Admin Created"},
		"Status":     {"done"},
	}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-User": "ada"})
	if admCreate.Code != http.StatusSeeOther {
		t.Fatalf("admin create=%d want 303: %s", admCreate.Code, admCreate.Body.String())
	}

	// --- Surface 3: JSON API (/api/v1/tasks/) + OpenAPI 3.1 ---
	docBytes, err := reg.OpenAPI(api.OpenAPIOptions{Title: "Bridge API", Version: "v1"})
	if err != nil {
		t.Fatalf("OpenAPI generation failed: %v", err)
	}
	checkOAPI := func(method, path string, w *httptest.ResponseRecorder) {
		t.Helper()
		if err := apptest.CheckOpenAPIResponse(docBytes, method, path, &apptest.Response{HTTP: w.Result(), Body: w.Body.Bytes()}); err != nil {
			t.Fatalf("OpenAPI %s %s mismatch: %v", method, path, err)
		}
	}

	adaAPI := map[string]string{"Authorization": "Bearer ada-token", "Accept": "application/json", "Content-Type": "application/json"}
	bobAPI := map[string]string{"Authorization": "Bearer bob-token", "Accept": "application/json", "Content-Type": "application/json"}

	// Filter + order derived directly from views.Field!
	apiList := serve(http.MethodGet, "/api/v1/tasks/?status=open&order=-title", "", adaAPI)
	if apiList.Code != http.StatusOK {
		t.Fatalf("api list=%d body=%s", apiList.Code, apiList.Body.String())
	}
	if strings.Contains(apiList.Body.String(), "top-secret") {
		t.Fatalf("api list leaked unprojected secret column: %s", apiList.Body.String())
	}
	checkOAPI(http.MethodGet, "/api/v1/tasks/", apiList)
	var listPayload struct {
		Results []taskOutput `json:"results"`
	}
	if err := json.Unmarshal(apiList.Body.Bytes(), &listPayload); err != nil {
		t.Fatal(err)
	}
	// Should see "Web Created" before "Ada Initial" (sorted by -title), and NOT "Admin Created" (status=done) or "Tenant2 Task" (Scope).
	if len(listPayload.Results) != 2 || listPayload.Results[0].Title != "Web Created" || listPayload.Results[1].Title != "Ada Initial" {
		t.Fatalf("unexpected api list results: %+v", listPayload.Results)
	}

	// Unknown filter/order rejected (400) because only Resource's Filterable/Sortable fields are allowlisted.
	if w := serve(http.MethodGet, "/api/v1/tasks/?secret=x", "", adaAPI); w.Code != http.StatusBadRequest {
		t.Fatalf("unlisted filter=%d want 400", w.Code)
	}
	if w := serve(http.MethodGet, "/api/v1/tasks/?order=secret", "", adaAPI); w.Code != http.StatusBadRequest {
		t.Fatalf("unlisted order=%d want 400", w.Code)
	}

	// Object policy denial on API detail / patch / delete: Ada cannot read/patch/delete Bob's task (404).
	if w := serve(http.MethodGet, fmt.Sprintf("/api/v1/tasks/%d/", bobSeed.ID), "", adaAPI); w.Code != http.StatusNotFound {
		t.Fatalf("api detail object policy denial=%d want 404", w.Code)
	}
	if w := serve(http.MethodPatch, fmt.Sprintf("/api/v1/tasks/%d/", bobSeed.ID), `{"title":"Hacked"}`, adaAPI); w.Code != http.StatusNotFound {
		t.Fatalf("api patch object policy denial=%d want 404", w.Code)
	}
	if w := serve(http.MethodDelete, fmt.Sprintf("/api/v1/tasks/%d/", bobSeed.ID), "", adaAPI); w.Code != http.StatusNotFound {
		t.Fatalf("api delete object policy denial=%d want 404", w.Code)
	}

	// Bob lacks create permission -> 403.
	if w := serve(http.MethodPost, "/api/v1/tasks/", `{"title":"Nope","status":"open"}`, bobAPI); w.Code != http.StatusForbidden {
		t.Fatalf("api create without permission=%d want 403", w.Code)
	}

	// Ada creates, reads, patches, and deletes via API, validated against OpenAPI.
	apiCreate := serve(http.MethodPost, "/api/v1/tasks/", `{"title":"API Created","status":"open"}`, adaAPI)
	if apiCreate.Code != http.StatusCreated {
		t.Fatalf("api create=%d body=%s", apiCreate.Code, apiCreate.Body.String())
	}
	checkOAPI(http.MethodPost, "/api/v1/tasks/", apiCreate)
	var createdDTO taskOutput
	if err := json.Unmarshal(apiCreate.Body.Bytes(), &createdDTO); err != nil {
		t.Fatal(err)
	}

	memberPath := fmt.Sprintf("/api/v1/tasks/%d/", createdDTO.ID)
	apiDetail := serve(http.MethodGet, memberPath, "", adaAPI)
	if apiDetail.Code != http.StatusOK {
		t.Fatalf("api detail=%d body=%s", apiDetail.Code, apiDetail.Body.String())
	}
	checkOAPI(http.MethodGet, "/api/v1/tasks/{id}/", apiDetail)

	apiPatch := serve(http.MethodPatch, memberPath, `{"status":"done"}`, adaAPI)
	if apiPatch.Code != http.StatusOK {
		t.Fatalf("api patch=%d body=%s", apiPatch.Code, apiPatch.Body.String())
	}
	checkOAPI(http.MethodPatch, "/api/v1/tasks/{id}/", apiPatch)

	// Visible on Web + Admin after API mutation.
	webDetail := serve(http.MethodGet, fmt.Sprintf("/tasks/%d", createdDTO.ID), "", map[string]string{"X-User": "ada"})
	if webDetail.Code != http.StatusOK || !strings.Contains(webDetail.Body.String(), "API Created") {
		t.Fatalf("web detail after api create=%d body=%s", webDetail.Code, webDetail.Body.String())
	}
	admEdit := serve(http.MethodGet, fmt.Sprintf("/admin/tasks/%d", createdDTO.ID), "", map[string]string{"X-User": "ada"})
	if admEdit.Code != http.StatusOK || !strings.Contains(admEdit.Body.String(), "API Created") {
		t.Fatalf("admin edit after api create=%d body=%s", admEdit.Code, admEdit.Body.String())
	}

	apiDel := serve(http.MethodDelete, memberPath, "", adaAPI)
	if apiDel.Code != http.StatusNoContent {
		t.Fatalf("api delete=%d want 204", apiDel.Code)
	}
}

// Verify urls.Route usage stays clean in test imports.
var _ urls.Route

func TestRegisterWebResourceNilDBOfflineIntrospectionAndFailClosed(t *testing.T) {
	t.Parallel()

	res, err := views.NewResource(views.ResourceConfig[crossTask]{
		DB:        nil,
		Prefix:    "/tasks",
		Namespace: "tasks",
		Title:     "Tasks",
		Singular:  "Task",
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q },
		Policy:    views.PolicyAuthenticated[crossTask](func(*http.Request) bool { return true }),
		Fields: []views.Field{
			{Name: "Title", Required: true, InList: true, Searchable: true, Sortable: true},
			{
				Name:       "Status",
				Required:   true,
				Filterable: true,
				Choices:    []forms.Choice{{Value: "open", Label: "Open"}, {Value: "done", Label: "Done"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("views.NewResource(DB: nil): %v", err)
	}

	// Admin bridge derives metadata cleanly without a DB.
	admCfg, err := admin.FromResource(res, admin.ResourceBridge[crossTask]{
		Slug:            "tasks",
		PermissionModel: "tasks_task",
	})
	if err != nil {
		t.Fatalf("admin.FromResource(DB: nil): %v", err)
	}
	if admCfg.Slug != "tasks" || len(admCfg.Fields) != 2 {
		t.Fatalf("unexpected offline admin config: slug=%q fields=%d", admCfg.Slug, len(admCfg.Fields))
	}

	// API bridge registers routes and emits OpenAPI paths without a DB.
	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(api.Authenticator{
		Scheme: "Bearer",
		Authenticate: func(r *http.Request) (*api.Identity, error) {
			if r.Header.Get("Authorization") == "Bearer test-token" {
				return &api.Identity{
					User:       1,
					Token:      "test-token",
					Scopes:     []string{"tasks_task.view", "tasks_task.add", "tasks_task.change", "tasks_task.delete"},
					Permission: func(context.Context, string) (bool, error) { return true, nil },
				}, nil
			}
			return nil, nil
		},
	}); err != nil {
		t.Fatalf("SetAuthenticators: %v", err)
	}
	if err := api.RegisterWebResource(reg, res, api.ResourceBridge[crossTask, taskInput, taskOutput]{
		Prefix:           "/api/v1/",
		Name:             "tasks",
		PermissionPrefix: "tasks_task",
		Projection: api.Projection[crossTask, taskOutput]{
			Map: func(m crossTask) taskOutput {
				return taskOutput{ID: m.ID, Title: m.Title, Status: m.Status, OwnerID: m.OwnerID}
			},
		},
		Apply: func(m *crossTask, in taskInput, partial bool) error {
			if !partial || in.Title != "" {
				m.Title = in.Title
			}
			if !partial || in.Status != "" {
				m.Status = in.Status
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("RegisterWebResource(DB: nil): %v", err)
	}

	doc, err := reg.OpenAPI(api.OpenAPIOptions{Title: "Offline API", Version: "v1", Prefix: "/api/v1/"})
	if err != nil {
		t.Fatalf("OpenAPI: %v", err)
	}
	if !strings.Contains(string(doc), `"/api/v1/tasks/"`) || !strings.Contains(string(doc), `"/api/v1/tasks/{id}/"`) {
		t.Fatalf("offline OpenAPI missing bridged task paths:\n%s", doc)
	}

	router, err := urls.New(reg.AppRoutes()...)
	if err != nil {
		t.Fatalf("urls.New: %v", err)
	}

	// Unauthenticated requests still fail closed with 401.
	unauthRec := httptest.NewRecorder()
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/", nil)
	unauthReq.Header.Set("Accept", "application/json")
	router.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/tasks/ = %d, want 401", unauthRec.Code)
	}

	// Authenticated requests across all verbs fail closed with HTTP 503 JSON envelope.
	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/tasks/", ""},
		{http.MethodGet, "/api/v1/tasks/1/", ""},
		{http.MethodPost, "/api/v1/tasks/", `{"title":"Hello","status":"open"}`},
		{http.MethodPut, "/api/v1/tasks/1/", `{"title":"Hello","status":"done"}`},
		{http.MethodPatch, "/api/v1/tasks/1/", `{"status":"done"}`},
		{http.MethodDelete, "/api/v1/tasks/1/", ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s with nil DB: status = %d body = %s, want 503", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"service_unavailable"`) {
			t.Errorf("%s %s with nil DB: body = %s, want service_unavailable code", tc.method, tc.path, rec.Body.String())
		}
	}
}

type relatedProject struct {
	ID      int64  `gorm:"primaryKey"`
	OwnerID int64  `gorm:"not null"`
	Name    string `gorm:"not null"`
}

func (relatedProject) TableName() string { return "bridge_related_projects" }

type relatedTask struct {
	ID              int64  `gorm:"primaryKey"`
	OwnerID         int64  `gorm:"not null"`
	ProjectID       int64  `gorm:"not null"`
	ParentProjectID *int64 `gorm:"column:parent_project_id"`
	Title           string `gorm:"not null"`
}

func (relatedTask) TableName() string { return "bridge_related_tasks" }

type relatedTaskInput struct {
	ProjectID       *int64  `json:"project_id,omitempty" api:"required"`
	ParentProjectID *int64  `json:"parent_project_id,omitempty"`
	Title           *string `json:"title,omitempty" api:"required,max=120"`
}

type relatedTaskOutput struct {
	ID              int64  `json:"id"`
	ProjectID       int64  `json:"project_id"`
	ParentProjectID *int64 `json:"parent_project_id,omitempty"`
	Title           string `json:"title"`
}

func TestRegisterWebResourceEnforcesRelatedFKScope(t *testing.T) {
	t.Parallel()
	f := postgres.New(t)
	db := f.DB

	if err := db.Exec(`
		CREATE TABLE bridge_related_projects (
			id BIGSERIAL PRIMARY KEY,
			owner_id BIGINT NOT NULL,
			name TEXT NOT NULL
		);
		CREATE TABLE bridge_related_tasks (
			id BIGSERIAL PRIMARY KEY,
			owner_id BIGINT NOT NULL,
			project_id BIGINT NOT NULL REFERENCES bridge_related_projects(id),
			parent_project_id BIGINT REFERENCES bridge_related_projects(id),
			title TEXT NOT NULL
		);
	`).Error; err != nil {
		t.Fatalf("create tables: %v", err)
	}

	adaProj1 := relatedProject{OwnerID: 1, Name: "Ada Alpha"}
	adaProj2 := relatedProject{OwnerID: 1, Name: "Ada Beta"}
	bobProj := relatedProject{OwnerID: 2, Name: "Bob Secret"}
	for _, p := range []*relatedProject{&adaProj1, &adaProj2, &bobProj} {
		if err := db.Create(p).Error; err != nil {
			t.Fatalf("seed project: %v", err)
		}
	}

	ownerID := func(r *http.Request) int64 {
		if id, ok := api.FromContext(r.Context()); ok {
			return id.User
		}
		return 0
	}
	projectScope := func(r *http.Request, q *gorm.DB) *gorm.DB {
		uid := ownerID(r)
		if uid <= 0 {
			return nil
		}
		return q.Where("owner_id = ?", uid)
	}
	taskScope := func(r *http.Request, q *gorm.DB) *gorm.DB {
		uid := ownerID(r)
		if uid <= 0 {
			return nil
		}
		return q.Where("owner_id = ?", uid)
	}

	res, err := views.NewResource(views.ResourceConfig[relatedTask]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "tok" },
		Prefix:    "/rtasks",
		Namespace: "rtasks",
		Scope:     taskScope,
		Policy:    views.PolicyOwner(ownerID, func(m *relatedTask) int64 { return m.OwnerID }),
		Seed:      func(r *http.Request) relatedTask { return relatedTask{OwnerID: ownerID(r)} },
		Fields: []views.Field{
			{Name: "Title", Required: true},
			{
				Name:     "ProjectID",
				Required: true,
				Related: views.RelatedFor(views.RelatedConfig[relatedProject]{
					Scope: projectScope,
					Label: func(p *relatedProject) string { return p.Name },
				}),
			},
			{
				Name:     "ParentProjectID",
				Required: false,
				Related: views.RelatedFor(views.RelatedConfig[relatedProject]{
					Scope: projectScope,
					Label: func(p *relatedProject) string { return p.Name },
				}),
			},
		},
	})
	if err != nil {
		t.Fatalf("views.NewResource: %v", err)
	}

	reg := api.NewRegistry()
	if err := reg.SetAuthenticators(api.Authenticator{
		Scheme: "Bearer",
		Authenticate: func(r *http.Request) (*api.Identity, error) {
			switch r.Header.Get("Authorization") {
			case "Bearer ada-tok":
				return &api.Identity{
					User:       1,
					Token:      "ada-tok",
					Scopes:     []string{"rtasks_task.view", "rtasks_task.add", "rtasks_task.change", "rtasks_task.delete"},
					Permission: func(context.Context, string) (bool, error) { return true, nil },
				}, nil
			default:
				return nil, nil
			}
		},
	}); err != nil {
		t.Fatalf("SetAuthenticators: %v", err)
	}

	// No manual BeforeSave FK check — api.RegisterWebResource must enforce views.Field.Related automatically.
	if err := api.RegisterWebResource(reg, res, api.ResourceBridge[relatedTask, relatedTaskInput, relatedTaskOutput]{
		Prefix:           "/api/v1/",
		Name:             "rtasks",
		PermissionPrefix: "rtasks_task",
		Projection: api.Projection[relatedTask, relatedTaskOutput]{
			Map: func(m relatedTask) relatedTaskOutput {
				return relatedTaskOutput{
					ID:              m.ID,
					ProjectID:       m.ProjectID,
					ParentProjectID: m.ParentProjectID,
					Title:           m.Title,
				}
			},
		},
		Apply: func(m *relatedTask, in relatedTaskInput, partial bool) error {
			if in.Title != nil {
				m.Title = *in.Title
			}
			if in.ProjectID != nil {
				m.ProjectID = *in.ProjectID
			}
			if in.ParentProjectID != nil {
				v := *in.ParentProjectID
				m.ParentProjectID = &v
			} else if !partial {
				m.ParentProjectID = nil
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("RegisterWebResource: %v", err)
	}

	router, err := urls.New(reg.AppRoutes()...)
	if err != nil {
		t.Fatalf("urls.New: %v", err)
	}
	doJSON := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer ada-tok")
		req.Header.Set("Accept", "application/json")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		router.ServeHTTP(rec, req)
		return rec
	}

	assertField422 := func(label string, rec *httptest.ResponseRecorder, field string) {
		t.Helper()
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status = %d body = %s, want 422", label, rec.Code, rec.Body.String())
		}
		var env struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: decode 422 body: %v (%s)", label, err, rec.Body.String())
		}
		if env.Code != "validation_error" || env.Fields[field] == "" {
			t.Fatalf("%s: expected validation_error for field %q, got %+v", label, field, env)
		}
	}

	// 1. Cross-owner FK on POST must be rejected with 422 on project_id.
	assertField422("POST cross-owner project_id",
		doJSON(http.MethodPost, "/api/v1/rtasks/", fmt.Sprintf(`{"title":"IDOR","project_id":%d}`, bobProj.ID)),
		"project_id")

	// 2. Non-existent FK on POST must be rejected with 422 on project_id.
	assertField422("POST missing project_id",
		doJSON(http.MethodPost, "/api/v1/rtasks/", `{"title":"Missing","project_id":999999}`),
		"project_id")

	// 3. Cross-owner optional FK on POST must be rejected with 422 on parent_project_id.
	assertField422("POST cross-owner optional parent_project_id",
		doJSON(http.MethodPost, "/api/v1/rtasks/", fmt.Sprintf(`{"title":"IDOR opt","project_id":%d,"parent_project_id":%d}`, adaProj1.ID, bobProj.ID)),
		"parent_project_id")

	// 4. Valid owned FK with omitted optional FK succeeds with 201.
	createdRec := doJSON(http.MethodPost, "/api/v1/rtasks/", fmt.Sprintf(`{"title":"Legit","project_id":%d}`, adaProj1.ID))
	if createdRec.Code != http.StatusCreated {
		t.Fatalf("POST valid owned FK: status = %d body = %s", createdRec.Code, createdRec.Body.String())
	}
	var created relatedTaskOutput
	if err := json.Unmarshal(createdRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.ProjectID != adaProj1.ID || created.ParentProjectID != nil {
		t.Fatalf("unexpected created output: %+v", created)
	}

	memberPath := fmt.Sprintf("/api/v1/rtasks/%d/", created.ID)

	// 5. Cross-owner FK on PATCH must be rejected with 422 and leave DB untouched.
	assertField422("PATCH cross-owner project_id",
		doJSON(http.MethodPatch, memberPath, fmt.Sprintf(`{"project_id":%d}`, bobProj.ID)),
		"project_id")

	// 6. Missing FK on PUT must be rejected with 422.
	assertField422("PUT missing project_id",
		doJSON(http.MethodPut, memberPath, `{"title":"Updated","project_id":999999}`),
		"project_id")

	// 7. Valid owned optional FK on PATCH succeeds with 200.
	patchOK := doJSON(http.MethodPatch, memberPath, fmt.Sprintf(`{"parent_project_id":%d}`, adaProj2.ID))
	if patchOK.Code != http.StatusOK {
		t.Fatalf("PATCH valid optional FK: status = %d body = %s", patchOK.Code, patchOK.Body.String())
	}
	var patched relatedTaskOutput
	if err := json.Unmarshal(patchOK.Body.Bytes(), &patched); err != nil {
		t.Fatalf("decode patched: %v", err)
	}
	if patched.ProjectID != adaProj1.ID || patched.ParentProjectID == nil || *patched.ParentProjectID != adaProj2.ID {
		t.Fatalf("unexpected patched output: %+v", patched)
	}

	// 8. PUT clearing optional FK (omitting parent_project_id) succeeds with 200.
	putClear := doJSON(http.MethodPut, memberPath, fmt.Sprintf(`{"title":"Cleared","project_id":%d}`, adaProj2.ID))
	if putClear.Code != http.StatusOK {
		t.Fatalf("PUT clear optional FK: status = %d body = %s", putClear.Code, putClear.Body.String())
	}
	var cleared relatedTaskOutput
	if err := json.Unmarshal(putClear.Body.Bytes(), &cleared); err != nil {
		t.Fatalf("decode cleared: %v", err)
	}
	if cleared.ProjectID != adaProj2.ID || cleared.ParentProjectID != nil {
		t.Fatalf("unexpected cleared output: %+v", cleared)
	}
}
