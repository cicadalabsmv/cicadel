package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/gorm"
)

type hookTodoList struct {
	ID      int64  `gorm:"primaryKey"`
	OwnerID int64  `gorm:"not null"`
	Name    string `gorm:"not null"`
}

func (hookTodoList) TableName() string { return "api_hook_todo_lists" }

// hookTodoItem intentionally uses a value-type struct association (List) rather
// than a pointer (*hookTodoList) to verify api.Resource omits associations on
// Create and Save and does not upsert empty-struct rows into api_hook_todo_lists.
type hookTodoItem struct {
	ID      int64        `gorm:"primaryKey"`
	OwnerID int64        `gorm:"not null"`
	ListID  int64        `gorm:"not null"`
	List    hookTodoList `gorm:"foreignKey:ListID"`
	Title   string       `gorm:"not null"`
}

func (hookTodoItem) TableName() string { return "api_hook_todo_items" }

type hookTodoInput struct {
	ListID int64  `json:"list_id" api:"required,min=1"`
	Title  string `json:"title" api:"required,min=1,max=120"`
}

type hookTodoOutput struct {
	ID      int64  `json:"id"`
	OwnerID int64  `json:"owner_id"`
	ListID  int64  `json:"list_id"`
	Title   string `json:"title"`
}

func setupHookTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec(`
		CREATE TABLE api_hook_todo_lists (
			id bigserial PRIMARY KEY,
			owner_id bigint NOT NULL,
			name text NOT NULL
		);
		CREATE TABLE api_hook_todo_items (
			id bigserial PRIMARY KEY,
			owner_id bigint NOT NULL,
			list_id bigint NOT NULL REFERENCES api_hook_todo_lists(id),
			title text NOT NULL
		);
	`).Error; err != nil {
		t.Fatal(err)
	}
}

func ownerHeader(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.Header.Get("X-Owner"), 10, 64)
	return n
}

func serveAPI(h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://testserver"+path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// TestResourceSeedBeforeSaveAndOmitAssociationsPostgres verifies:
//  1. Seed populates OwnerID from the request before Apply on POST creates.
//  2. BeforeSave runs inside database.Atomic with isCreate accurately set,
//     validating same-owner FKs and rolling back with a 4xx error on cross-owner FKs.
//  3. Create and Save omit GORM associations so value-type struct associations
//     do not trigger unintended empty-struct upserts.
func TestResourceSeedBeforeSaveAndOmitAssociationsPostgres(t *testing.T) {
	f := postgres.New(t)
	db := f.DB
	setupHookTables(t, db)

	owner1List := hookTodoList{OwnerID: 1, Name: "Owner 1 List"}
	owner2List := hookTodoList{OwnerID: 2, Name: "Owner 2 List"}
	if err := db.Create(&owner1List).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&owner2List).Error; err != nil {
		t.Fatal(err)
	}

	var beforeSaveCalls []bool

	reg := api.NewRegistry()
	err := api.RegisterResource(reg, api.Resource[hookTodoItem, hookTodoInput, hookTodoOutput]{
		DB:     db,
		Prefix: "/api/v1/",
		Name:   "todos",
		Public: true,
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			return q.Where("owner_id = ?", ownerHeader(r))
		},
		Projection: api.Projection[hookTodoItem, hookTodoOutput]{
			Map: func(m hookTodoItem) hookTodoOutput {
				return hookTodoOutput{ID: m.ID, OwnerID: m.OwnerID, ListID: m.ListID, Title: m.Title}
			},
		},
		Seed: func(r *http.Request, m *hookTodoItem) error {
			owner := ownerHeader(r)
			if owner <= 0 {
				return &api.RequestError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Missing owner"}
			}
			m.OwnerID = owner
			return nil
		},
		Apply: func(m *hookTodoItem, in hookTodoInput, partial bool) error {
			if !partial || in.ListID != 0 {
				m.ListID = in.ListID
			}
			if !partial || in.Title != "" {
				m.Title = in.Title
			}
			return nil
		},
		BeforeSave: func(ctx context.Context, tx *gorm.DB, _ *http.Request, m *hookTodoItem, isCreate bool) error {
			beforeSaveCalls = append(beforeSaveCalls, isCreate)
			var count int64
			if err := tx.WithContext(ctx).Model(&hookTodoList{}).
				Where("id = ? AND owner_id = ?", m.ListID, m.OwnerID).
				Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return &api.RequestError{
					Status:  http.StatusUnprocessableEntity,
					Code:    "validation_error",
					Message: "List does not belong to owner",
					Fields:  map[string]string{"list_id": "Select one of your own lists."},
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	router, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	h := api.Boundary(router)

	owner1Headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"X-Owner":      "1",
	}

	// Seed error returns *api.RequestError status cleanly.
	noOwner := serveAPI(h, http.MethodPost, "/api/v1/todos/", fmt.Sprintf(`{"list_id":%d,"title":"No Owner"}`, owner1List.ID), map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
	})
	if noOwner.Code != http.StatusUnauthorized {
		t.Fatalf("missing owner seed=%d want 401: %s", noOwner.Code, noOwner.Body.String())
	}

	// Cross-owner FK rejected in BeforeSave with 422 and rolled back (no item inserted).
	crossCreate := serveAPI(h, http.MethodPost, "/api/v1/todos/", fmt.Sprintf(`{"list_id":%d,"title":"Cross Owner"}`, owner2List.ID), owner1Headers)
	if crossCreate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-owner create=%d want 422: %s", crossCreate.Code, crossCreate.Body.String())
	}
	var itemCount int64
	if err := db.Model(&hookTodoItem{}).Count(&itemCount).Error; err != nil {
		t.Fatal(err)
	}
	if itemCount != 0 {
		t.Fatalf("expected rollback on cross-owner create, got %d items", itemCount)
	}

	// Same-owner create succeeds; OwnerID set by Seed; value-type List struct NOT upserted.
	okCreate := serveAPI(h, http.MethodPost, "/api/v1/todos/", fmt.Sprintf(`{"list_id":%d,"title":"Buy milk"}`, owner1List.ID), owner1Headers)
	if okCreate.Code != http.StatusCreated {
		t.Fatalf("same-owner create=%d want 201: %s", okCreate.Code, okCreate.Body.String())
	}
	var created hookTodoOutput
	if err := json.Unmarshal(okCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.OwnerID != 1 || created.ListID != owner1List.ID || created.Title != "Buy milk" {
		t.Fatalf("unexpected created output: %+v", created)
	}

	// Verify no empty-struct association row was inserted into api_hook_todo_lists.
	var listCount int64
	if err := db.Model(&hookTodoList{}).Count(&listCount).Error; err != nil {
		t.Fatal(err)
	}
	if listCount != 2 {
		t.Fatalf("expected 2 lists (no empty-struct association upsert), got %d", listCount)
	}

	memberPath := fmt.Sprintf("/api/v1/todos/%d/", created.ID)

	// Cross-owner FK on PATCH rejected in BeforeSave (isCreate == false).
	crossPatch := serveAPI(h, http.MethodPatch, memberPath, fmt.Sprintf(`{"list_id":%d}`, owner2List.ID), owner1Headers)
	if crossPatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("cross-owner patch=%d want 422: %s", crossPatch.Code, crossPatch.Body.String())
	}

	// Same-owner PUT succeeds and still does not upsert empty-struct List association.
	okPut := serveAPI(h, http.MethodPut, memberPath, fmt.Sprintf(`{"list_id":%d,"title":"Buy oat milk"}`, owner1List.ID), owner1Headers)
	if okPut.Code != http.StatusOK {
		t.Fatalf("same-owner put=%d want 200: %s", okPut.Code, okPut.Body.String())
	}
	if err := db.Model(&hookTodoList{}).Count(&listCount).Error; err != nil {
		t.Fatal(err)
	}
	if listCount != 2 {
		t.Fatalf("expected 2 lists after PUT save, got %d", listCount)
	}

	// Verify BeforeSave received isCreate=true on creates and isCreate=false on updates.
	wantCalls := []bool{true, true, false, false}
	if len(beforeSaveCalls) != len(wantCalls) {
		t.Fatalf("beforeSaveCalls=%v want %v", beforeSaveCalls, wantCalls)
	}
	for i := range wantCalls {
		if beforeSaveCalls[i] != wantCalls[i] {
			t.Fatalf("beforeSaveCalls[%d]=%v want %v (all=%v)", i, beforeSaveCalls[i], wantCalls[i], beforeSaveCalls)
		}
	}
}

// TestRegisterWebResourceForwardsSeedAndBeforeSavePostgres verifies that
// api.RegisterWebResource forwards views.Resource.Seed and views.Resource.BeforeSave
// onto API POST/PUT/PATCH mutations and maps model.Errors to 422 validation_error.
func TestRegisterWebResourceForwardsSeedAndBeforeSavePostgres(t *testing.T) {
	f := postgres.New(t)
	db := f.DB
	setupHookTables(t, db)

	owner1List := hookTodoList{OwnerID: 1, Name: "Owner 1 List"}
	owner2List := hookTodoList{OwnerID: 2, Name: "Owner 2 List"}
	if err := db.Create(&owner1List).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&owner2List).Error; err != nil {
		t.Fatal(err)
	}

	webRes, err := views.NewResource(views.ResourceConfig[hookTodoItem]{
		DB:        db,
		CSRFToken: func(context.Context) string { return "csrf-token" },
		Prefix:    "/todos",
		Namespace: "todos",
		Scope: func(r *http.Request, q *gorm.DB) *gorm.DB {
			return q.Where("owner_id = ?", ownerHeader(r))
		},
		Policy: views.PolicyOwner[hookTodoItem](ownerHeader, func(m *hookTodoItem) int64 { return m.OwnerID }),
		Seed: func(r *http.Request) hookTodoItem {
			return hookTodoItem{OwnerID: ownerHeader(r)}
		},
		BeforeSave: func(ctx context.Context, tx *gorm.DB, m *hookTodoItem) error {
			var count int64
			if err := tx.WithContext(ctx).Model(&hookTodoList{}).
				Where("id = ? AND owner_id = ?", m.ListID, m.OwnerID).
				Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return model.Errors{"list_id": "List does not belong to owner."}
			}
			return nil
		},
		Fields: []views.Field{
			{Name: "ListID", Required: true},
			{Name: "Title", Required: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	reg := api.NewRegistry()
	err = api.RegisterWebResource(reg, webRes, api.ResourceBridge[hookTodoItem, hookTodoInput, hookTodoOutput]{
		Prefix: "/api/v1/",
		Name:   "todos",
		Public: true,
		Projection: api.Projection[hookTodoItem, hookTodoOutput]{
			Map: func(m hookTodoItem) hookTodoOutput {
				return hookTodoOutput{ID: m.ID, OwnerID: m.OwnerID, ListID: m.ListID, Title: m.Title}
			},
		},
		// Apply intentionally does NOT set OwnerID; it relies on views.Resource.Seed.
		Apply: func(m *hookTodoItem, in hookTodoInput, partial bool) error {
			if !partial || in.ListID != 0 {
				m.ListID = in.ListID
			}
			if !partial || in.Title != "" {
				m.Title = in.Title
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	router, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	h := api.Boundary(router)

	owner1Headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"X-Owner":      "1",
	}

	// Cross-owner FK fails views.Resource.BeforeSave -> mapped to 422 with field error.
	badCreate := serveAPI(h, http.MethodPost, "/api/v1/todos/", fmt.Sprintf(`{"list_id":%d,"title":"Forbidden"}`, owner2List.ID), owner1Headers)
	if badCreate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bridged cross-owner create=%d want 422: %s", badCreate.Code, badCreate.Body.String())
	}
	var errEnv api.Error
	if err := json.Unmarshal(badCreate.Body.Bytes(), &errEnv); err != nil {
		t.Fatal(err)
	}
	if errEnv.Code != "validation_error" || errEnv.Fields["list_id"] == "" {
		t.Fatalf("expected validation_error with list_id field error, got %+v", errEnv)
	}

	// Same-owner create succeeds with OwnerID populated by views.Resource.Seed.
	okCreate := serveAPI(h, http.MethodPost, "/api/v1/todos/", fmt.Sprintf(`{"list_id":%d,"title":"Bridged item"}`, owner1List.ID), owner1Headers)
	if okCreate.Code != http.StatusCreated {
		t.Fatalf("bridged create=%d want 201: %s", okCreate.Code, okCreate.Body.String())
	}
	var created hookTodoOutput
	if err := json.Unmarshal(okCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.OwnerID != 1 || created.ListID != owner1List.ID {
		t.Fatalf("expected OwnerID=1 from views.Resource.Seed, got %+v", created)
	}

	// Cross-owner FK on PATCH also runs views.Resource.BeforeSave and returns 422.
	badPatch := serveAPI(h, http.MethodPatch, fmt.Sprintf("/api/v1/todos/%d/", created.ID), fmt.Sprintf(`{"list_id":%d}`, owner2List.ID), owner1Headers)
	if badPatch.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bridged cross-owner patch=%d want 422: %s", badPatch.Code, badPatch.Body.String())
	}
}
