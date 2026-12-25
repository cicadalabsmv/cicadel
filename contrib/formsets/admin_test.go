package formsets

import (
	"context"
	"errors"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	field "github.com/cicadalabsmv/cicadel/pkg/ui/form"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type adminParent struct {
	ID, OwnerID, Revision int64
	Title                 string
}

func (adminParent) TableName() string { return "formset_admin_parents" }

type adminChild struct {
	ID, ParentID, Revision int64
	Title                  string
}

func (adminChild) TableName() string { return "formset_admin_children" }
func TestAdminAtomicInlines(t *testing.T) {
	db := testDB(t, true)
	if err := db.Exec(`CREATE TABLE formset_admin_parents(id bigserial PRIMARY KEY,owner_id bigint NOT NULL,revision bigint NOT NULL,title text NOT NULL);
 CREATE TABLE formset_admin_children(id bigserial PRIMARY KEY,parent_id bigint NOT NULL REFERENCES formset_admin_parents(id) ON DELETE CASCADE,revision bigint NOT NULL,title text NOT NULL,UNIQUE(parent_id,title));
 INSERT INTO formset_admin_parents(owner_id,revision,title) VALUES(1,1,'parent'),(2,1,'foreign');
 INSERT INTO formset_admin_children(parent_id,revision,title) VALUES(1,1,'child'),(2,1,'foreign');`).Error; err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DROP TABLE formset_admin_children,formset_admin_parents")
	parentScope := func(r *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) }
	children := Config[adminChild]{Model: model.Config[adminChild]{VersionField: "Revision", Fields: []model.Field{{Name: "Title", Required: true}}}, Prefix: "children", AllowDelete: true, MaxForms: 5}
	routes, err := admin.Routes(admin.Config[adminParent]{DB: db, Slug: "parents", Fields: []admin.Field{{Name: "Title", Label: "Title", Required: true}}, Model: model.Config[adminParent]{VersionField: "Revision"}, Seed: func(*http.Request) adminParent { return adminParent{OwnerID: 1} }, Scope: parentScope, Authorize: func(r *http.Request, a admin.Action, p *adminParent) bool {
		return p == nil || p.OwnerID == 0 || p.OwnerID == 1
	}, CSRFToken: func(context.Context) string { return "token" }, Inlines: []admin.Inline[adminParent]{AdminInline(AdminConfig[adminParent, adminChild]{Set: children, ForeignKey: "ParentID", Label: "Children", Extra: 1, ParentScope: parentScope})}})
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path string, v url.Values, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("HTTP %d want %d: %s", w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	html := send("GET", "/admin/parents/1", nil, 200)
	for _, s := range []string{"children-TOTAL_FORMS", "children-0-_version", "children-1-title", "name=\"_version\""} {
		if !strings.Contains(html, s) {
			t.Fatalf("missing %s", s)
		}
	}
	if strings.Contains(html, `name="children-1-DELETE" type="checkbox" required`) || strings.Contains(html, `value="on" checked`) {
		t.Fatal("blank extra row preselected for deletion")
	}
	values := url.Values{"Title": {"updated"}, "_version": {"1"}, "children-TOTAL_FORMS": {"2"}, "children-0-id": {"1"}, "children-0-_version": {"1"}, "children-0-title": {"edited"}, "children-1-title": {""}}
	send("POST", "/admin/parents/1", values, 303)
	var parent adminParent
	db.First(&parent, 1)
	if parent.Revision != 2 || parent.Title != "updated" {
		t.Fatal(parent)
	}
	send("POST", "/admin/parents/1", values, 409)
	values.Set("_version", "2")
	values.Set("Title", "must rollback")
	values.Set("children-0-_version", "1")
	send("POST", "/admin/parents/1", values, 409)
	db.First(&parent, 1)
	if parent.Revision != 2 || parent.Title != "updated" {
		t.Fatal("parent survived child conflict", parent)
	}
	values.Set("children-0-_version", "2")
	values.Set("children-0-title", "")
	html = send("POST", "/admin/parents/1", values, 422)
	if !strings.Contains(html, "This field is required.") {
		t.Fatal(html)
	}
	values.Set("children-0-id", "2")
	values.Set("children-0-title", "forged")
	send("POST", "/admin/parents/1", values, 422)
	send("GET", "/admin/parents/2", nil, 404)
	send("POST", "/admin/parents/1/delete", url.Values{"_version": {"1"}}, 409)
	// Stale deletes are checked before any child writes.
	set, err := New[adminChild](db, children)
	if err != nil {
		t.Fatal(err)
	}
	_, err = set.Bind(url.Values{"children-TOTAL_FORMS": {"1"}, "children-0-id": {"1"}, "children-0-_version": {"1"}, "children-0-DELETE": {"on"}}).Save(context.Background(), Inline[adminParent, adminChild](int64(1), "ParentID", func(db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) }))
	if !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	send("POST", "/admin/parents/1/delete", url.Values{"_version": {"2"}}, 303)
}

type adminFloatParent struct {
	ID, OwnerID, Revision int64
	Title                 string
}

func (adminFloatParent) TableName() string { return "formset_admin_float_parents" }

type adminFloatChild struct {
	ID, ParentID, Revision int64
	Title                  string
	Price                  float64
	Discount               float64
	Qty                    int
}

func (adminFloatChild) TableName() string { return "formset_admin_float_children" }

func TestAdminInlineFloatStep(t *testing.T) {
	db := testDB(t, true)
	if err := db.Exec(`CREATE TABLE formset_admin_float_parents(id bigserial PRIMARY KEY,owner_id bigint NOT NULL,revision bigint NOT NULL,title text NOT NULL);
 CREATE TABLE formset_admin_float_children(id bigserial PRIMARY KEY,parent_id bigint NOT NULL REFERENCES formset_admin_float_parents(id) ON DELETE CASCADE,revision bigint NOT NULL,title text NOT NULL,price double precision NOT NULL DEFAULT 0,discount double precision NOT NULL DEFAULT 0,qty integer NOT NULL DEFAULT 0);
 INSERT INTO formset_admin_float_parents(owner_id,revision,title) VALUES(1,1,'parent');
 INSERT INTO formset_admin_float_children(parent_id,revision,title,price,discount,qty) VALUES(1,1,'item',19.99,0.5,2);`).Error; err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DROP TABLE formset_admin_float_children,formset_admin_float_parents")

	parentScope := func(r *http.Request, db *gorm.DB) *gorm.DB {
		return db.Where("owner_id = ?", 1)
	}
	children := Config[adminFloatChild]{
		Model: model.Config[adminFloatChild]{
			VersionField: "Revision",
			Fields: []model.Field{
				{Name: "Title", Required: true},
				{Name: "Price"},
				{Name: "Discount"},
				{Name: "Qty"},
			},
		},
		Prefix:   "items",
		MaxForms: 5,
	}
	routes, err := admin.Routes(admin.Config[adminFloatParent]{
		DB:     db,
		Slug:   "float_parents",
		Fields: []admin.Field{{Name: "Title", Label: "Title", Required: true}},
		Model:  model.Config[adminFloatParent]{VersionField: "Revision"},
		Scope:  parentScope,
		Authorize: func(*http.Request, admin.Action, *adminFloatParent) bool {
			return true
		},
		CSRFToken: func(context.Context) string { return "token" },
		Inlines: []admin.Inline[adminFloatParent]{
			AdminInline(AdminConfig[adminFloatParent, adminFloatChild]{
				Set:         children,
				ForeignKey:  "ParentID",
				Label:       "Items",
				Extra:       1,
				ParentScope: parentScope,
				Widgets: map[string]field.FieldProps{
					"Discount": {Step: "0.01"},
				},
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/float_parents/1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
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
	if tag := inputTag("items-0-price"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="any"`) {
		t.Errorf("inline Price input want type=number step=any, got: %s", tag)
	}
	if tag := inputTag("items-0-discount"); !strings.Contains(tag, `type="number"`) || !strings.Contains(tag, `step="0.01"`) {
		t.Errorf("inline Discount input want type=number step=0.01, got: %s", tag)
	}
	if tag := inputTag("items-0-qty"); !strings.Contains(tag, `type="number"`) || strings.Contains(tag, `step=`) {
		t.Errorf("inline Qty input want type=number without step, got: %s", tag)
	}
}
