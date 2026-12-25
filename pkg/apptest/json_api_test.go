package apptest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/api"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/views"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type apiItem struct {
	ID    int64 `gorm:"primaryKey"`
	Title string
}

func (apiItem) TableName() string { return "apptest_api_items" }

type itemInput struct {
	Title string `json:"title" api:"required"`
}
type itemOutput struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

func TestJSONAPIWithPostgres(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	t.Cleanup(func() { pool.Close() })
	if err := db.Exec("CREATE TABLE IF NOT EXISTS apptest_api_items (id BIGSERIAL PRIMARY KEY,title TEXT NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP TABLE apptest_api_items").Error; err != nil {
			t.Error(err)
		}
	})
	if err := db.Exec("TRUNCATE apptest_api_items RESTART IDENTITY").Error; err != nil {
		t.Fatal(err)
	}
	reg := api.NewRegistry()
	r := api.Resource[apiItem, itemInput, itemOutput]{DB: db, Scope: views.Scope(func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }), Projection: api.Projection[apiItem, itemOutput]{Map: func(m apiItem) itemOutput { return itemOutput{m.ID, m.Title} }}, Apply: func(m *apiItem, in itemInput, _ bool) error { m.Title = in.Title; return nil }, Prefix: "/api/v1/", Name: "items", Public: true, List: api.ListOptions{PageSize: 2, MaxPageSize: 3, CursorKey: []byte("0123456789abcdef0123456789abcdef")}}
	if err := api.RegisterResource(reg, r); err != nil {
		t.Fatal(err)
	}
	router, err := reg.Router()
	if err != nil {
		t.Fatal(err)
	}
	client := apptest.NewClient(api.Boundary(router))
	doc, err := reg.OpenAPI(api.OpenAPIOptions{Title: "Test", Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"one", "two", "three"} {
		result := apptest.JSONRequest[itemOutput](t, client, "POST", "/api/v1/items/", itemInput{Title: title}, nil)
		result.Status(t, 201).OpenAPISchema(t, doc, "POST", "/api/v1/items/")
		if result.Value.Title != title {
			t.Fatal(result.Value)
		}
	}
	bad := apptest.JSONRequest[itemOutput](t, client, "POST", "/api/v1/items/", itemInput{}, nil)
	bad.Status(t, 422)
	if bad.Error == nil || bad.Error.Fields["title"] == "" {
		t.Fatalf("field errors: %+v", bad.Error)
	}
	pages := apptest.WalkPages[itemOutput](t, client, "/api/v1/items/?size=2", nil)
	cursors := apptest.WalkCursors[itemOutput](t, client, "/api/v1/items/?size=2", nil)
	if len(pages) != 3 || len(cursors) != 3 {
		t.Fatalf("walked %d pages and %d cursors", len(pages), len(cursors))
	}
	list := client.Get(t, "/api/v1/items/")
	list.OpenAPISchema(t, doc, "GET", "/api/v1/items/")
	var wrong map[string]any
	if err := json.Unmarshal(list.Body, &wrong); err != nil {
		t.Fatal(err)
	}
	delete(wrong, "results")
	body, _ := json.Marshal(wrong)
	copy := *list
	copy.Body = body
	if err := apptest.CheckOpenAPIResponse(doc, "GET", "/api/v1/items/", &copy); err == nil {
		t.Fatal("missing required results accepted")
	}
	if err := apptest.CheckOpenAPIResponse(doc, "GET", "/api/v1/items/", &apptest.Response{HTTP: &http.Response{StatusCode: 299}, Body: []byte(`{}`)}); err == nil {
		t.Fatal("undeclared status accepted")
	}
	strict := []byte(`{"paths":{"/strict":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","required":["when"],"additionalProperties":false,"properties":{"when":{"type":"string","format":"date-time"}}}}}}}}}}}`)
	badResponse := &apptest.Response{HTTP: &http.Response{StatusCode: 200}, Body: []byte(`{"when":"yesterday","extra":true}`)}
	if err := apptest.CheckOpenAPIResponse(strict, "GET", "/strict", badResponse); err == nil {
		t.Fatal("invalid format and extra property accepted")
	}
	badResponse.Body = []byte(`{"when":"2026-11-26T12:00:00Z","extra":true}`)
	if err := apptest.CheckOpenAPIResponse(strict, "GET", "/strict", badResponse); err == nil {
		t.Fatal("undeclared property accepted")
	}
}

func TestJSONWithCSRF(t *testing.T) {
	sessions := security.NewSessions(memstore.New(), false)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `<input name="csrf_token" value="%s">`, sessions.CSRFToken(r.Context()))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	client := apptest.NewClient(sessions.LoadAndSave(sessions.CSRF(handler)))
	client.JSON(t, http.MethodPost, "/json", map[string]string{"name": "x"}).Status(t, 403)
	res := apptest.JSONWithCSRF[map[string]bool](t, client, "/form", http.MethodPost, "/json", map[string]string{"name": "x"})
	res.Status(t, 200)
	if !res.Value["ok"] {
		t.Fatal(res.Value)
	}
}
