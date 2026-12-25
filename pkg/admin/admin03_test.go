package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"github.com/cicadalabsmv/cicadel/pkg/htmx"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type auditedDoc struct {
	ID        int64 `gorm:"primaryKey"`
	OwnerID   int64
	Code      string `gorm:"->;column:code"`
	Name      string
	Note      *string
	CreatedAt time.Time `gorm:"autoCreateTime"`
	UpdatedAt time.Time `gorm:"autoUpdateTime"`
}

func (auditedDoc) TableName() string { return "admin_audited_docs" }

func TestReadOnlyFields(t *testing.T) {
	db := postgres.New(t).DB
	if err := db.Exec(`
		CREATE TABLE admin_audited_docs (
			id bigserial PRIMARY KEY,
			owner_id bigint NOT NULL,
			code text NOT NULL DEFAULT 'DOC-AUTO',
			name text NOT NULL,
			note text,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		)
	`).Error; err != nil {
		t.Fatal(err)
	}
	scriptNote := `<script>alert("ro")</script>`
	if err := db.Exec(`INSERT INTO admin_audited_docs(owner_id, code, name, note, created_at, updated_at) VALUES (1, 'DOC-001', 'Alpha', ?, '2026-11-20T12:30:00Z', '2026-11-20T12:30:00Z')`, scriptNote).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO admin_audited_docs(owner_id, code, name, note, created_at, updated_at) VALUES (1, 'DOC-002', 'Beta', NULL, '2026-11-21T08:00:00Z', '2026-11-21T08:00:00Z')`).Error; err != nil {
		t.Fatal(err)
	}

	var recorded []admin.Change
	allow := func(*http.Request, admin.Action, *auditedDoc) bool { return true }
	scope := func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) }

	// Invalid read-only configurations fail fast.
	badConfigs := []struct {
		name   string
		fields []admin.Field
		mfield []model.Field
		want   string
	}{
		{"required", []admin.Field{{Name: "ID", ReadOnly: true, Required: true}, {Name: "Name"}}, nil, "cannot be required"},
		{"choices", []admin.Field{{Name: "Code", ReadOnly: true, Choices: []forms.Choice{{Value: "a", Label: "A"}}}, {Name: "Name"}}, nil, "cannot set choices"},
		{"autocomplete", []admin.Field{{Name: "ID", ReadOnly: true, Autocomplete: &admin.Autocomplete{}}, {Name: "Name"}}, nil, "cannot use autocomplete"},
		{"all readonly", []admin.Field{{Name: "ID", ReadOnly: true}, {Name: "Code", ReadOnly: true}}, nil, "at least one editable field"},
		{"model fields mismatch", []admin.Field{{Name: "ID", ReadOnly: true}, {Name: "Name"}}, []model.Field{{Name: "ID"}, {Name: "Name"}}, "must match"},
	}
	for _, tc := range badConfigs {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			_, err := admin.Routes(admin.Config[auditedDoc]{
				DB: db, Slug: "docs", Fields: tc.fields,
				Model:     model.Config[auditedDoc]{Fields: tc.mfield},
				Authorize: allow, Scope: scope,
				CSRFToken: func(context.Context) string { return "token" },
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}

	routes, err := admin.Routes(admin.Config[auditedDoc]{
		DB:   db,
		Slug: "docs",
		Fields: []admin.Field{
			{Name: "ID", Label: "ID", ReadOnly: true},
			{Name: "Code", Label: "Code", ReadOnly: true},
			{Name: "Name", Label: "Name", Required: true, MaxLength: 100},
			{Name: "Note", Label: "Note", ReadOnly: true},
			{Name: "CreatedAt", Label: "Created", ReadOnly: true},
		},
		// Model.Fields names only the editable fields, skipping ReadOnly ones.
		Model: model.Config[auditedDoc]{
			Fields: []model.Field{{Name: "Name", Required: true}},
		},
		Authorize: allow,
		Scope:     scope,
		CSRFToken: func(context.Context) string { return "token" },
		Seed:      func(*http.Request) auditedDoc { return auditedDoc{OwnerID: 1} },
		Search:    []string{"Code", "Name"},
		Ordering:  []string{"Code", "CreatedAt"},
		Record: func(_ *http.Request, _ *gorm.DB, c admin.Change) error {
			recorded = append(recorded, c)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, db: db, router: router}

	// List displays read-only columns (including escaped HTML, RFC3339 timestamps, empty nil pointer) and supports search/order on them.
	list := h.send("GET", "/admin/docs/?o=-Code", nil, nil, 200).Body.String()
	for _, want := range []string{"DOC-001", "DOC-002", "2026-11-20T12:30:00Z", "&lt;script&gt;alert(&#34;ro&#34;)&lt;/script&gt;"} {
		if !strings.Contains(list, want) {
			t.Fatalf("list missing %q:\n%s", want, list)
		}
	}
	if strings.Contains(list, scriptNote) || strings.Contains(list, "<nil>") {
		t.Fatalf("unescaped or raw nil in list:\n%s", list)
	}
	if strings.Index(list, "DOC-002") > strings.Index(list, "DOC-001") {
		t.Fatalf("expected descending Code order:\n%s", list)
	}
	searchList := h.send("GET", "/admin/docs/?q=DOC-001", nil, nil, 200).Body.String()
	if !strings.Contains(searchList, "Alpha") || strings.Contains(searchList, "Beta") {
		t.Fatalf("search on read-only column failed:\n%s", searchList)
	}

	// Create page omits read-only fields.
	newPage := h.send("GET", "/admin/docs/new", nil, nil, 200).Body.String()
	if strings.Contains(newPage, "data-readonly") || strings.Contains(newPage, `name="Code"`) || strings.Contains(newPage, `name="ID"`) {
		t.Fatalf("create page rendered read-only fields:\n%s", newPage)
	}

	// Create POST ignores spoofed read-only fields and excludes them from Change.Fields.
	h.send("POST", "/admin/docs/new", url.Values{
		"ID":        {"999"},
		"Code":      {"SPOOFED"},
		"Name":      {"Gamma"},
		"Note":      {"spoofed note"},
		"CreatedAt": {"2000-01-01T00:00:00Z"},
	}, nil, 303)
	var created auditedDoc
	if err := db.Where("name = ?", "Gamma").First(&created).Error; err != nil {
		t.Fatal(err)
	}
	if created.ID == 999 || created.Code != "DOC-AUTO" || created.Note != nil || created.CreatedAt.Year() < 2020 {
		t.Fatalf("spoofed read-only fields persisted: %+v", created)
	}
	if len(recorded) != 1 || !slices.Equal(recorded[0].Fields, []string{"Name"}) {
		t.Fatalf("create Change.Fields: %+v", recorded)
	}

	// Edit page renders read-only values as <output>, escaped, with no editable inputs for them.
	editPage := h.send("GET", "/admin/docs/1", nil, nil, 200).Body.String()
	for _, want := range []string{
		`data-readonly="ID"`,
		`data-readonly="Code"`,
		`data-readonly="Note"`,
		`data-readonly="CreatedAt"`,
		`<output aria-labelledby="readonly-Code">DOC-001</output>`,
		`<output aria-labelledby="readonly-Note">&lt;script&gt;alert(&#34;ro&#34;)&lt;/script&gt;</output>`,
		`<output aria-labelledby="readonly-CreatedAt">2026-11-20T12:30:00Z</output>`,
	} {
		if !strings.Contains(editPage, want) {
			t.Fatalf("edit page missing %q:\n%s", want, editPage)
		}
	}
	if strings.Contains(editPage, `name="Code"`) || strings.Contains(editPage, `name="Note"`) || strings.Contains(editPage, scriptNote) {
		t.Fatalf("edit page leaked editable or unescaped read-only field:\n%s", editPage)
	}

	// Validation failure (422) re-renders DB read-only values, never the spoofed POST values.
	badEdit := h.send("POST", "/admin/docs/1", url.Values{
		"Name": {""},
		"Code": {"TAMPERED"},
		"Note": {"TAMPERED"},
	}, nil, 422).Body.String()
	if !strings.Contains(badEdit, "DOC-001") || strings.Contains(badEdit, "TAMPERED") {
		t.Fatalf("422 echoed tampered read-only field:\n%s", badEdit)
	}

	// Valid update ignores spoofed read-only fields and records only changed editable fields.
	h.send("POST", "/admin/docs/1", url.Values{
		"Name": {"Alpha Updated"},
		"Code": {"TAMPERED"},
		"Note": {"TAMPERED"},
	}, nil, 303)
	var updated auditedDoc
	if err := db.First(&updated, 1).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Alpha Updated" || updated.Code != "DOC-001" || updated.Note == nil || *updated.Note != scriptNote {
		t.Fatalf("update mutated read-only fields: %+v", updated)
	}
	if len(recorded) != 2 || !slices.Equal(recorded[1].Fields, []string{"Name"}) {
		t.Fatalf("update Change.Fields: %+v", recorded)
	}
}

// Related-model search schema: BelongsTo (nullable + self-ref), HasOne, HasMany, Many2Many, multi-hop, soft deletes.
type relDepartment struct {
	ID        int64 `gorm:"primaryKey"`
	Name      string
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (relDepartment) TableName() string { return "admin_rel_departments" }

type relCategory struct {
	ID           int64 `gorm:"primaryKey"`
	OwnerID      int64
	Name         string
	DepartmentID *int64
	Department   *relDepartment
	ParentID     *int64
	Parent       *relCategory
	DeletedAt    gorm.DeletedAt `gorm:"index"`
}

func (relCategory) TableName() string { return "admin_rel_categories" }

type relProfile struct {
	ID        int64 `gorm:"primaryKey"`
	ArticleID int64
	Summary   string
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (relProfile) TableName() string { return "admin_rel_profiles" }

type relComment struct {
	ID        int64 `gorm:"primaryKey"`
	ArticleID int64
	Body      string
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (relComment) TableName() string { return "admin_rel_comments" }

type relTag struct {
	ID        int64 `gorm:"primaryKey"`
	Name      string
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (relTag) TableName() string { return "admin_rel_tags" }

type relArticle struct {
	ID         int64 `gorm:"primaryKey"`
	OwnerID    int64
	Title      string
	CategoryID *int64
	Category   *relCategory
	Profile    *relProfile  `gorm:"foreignKey:ArticleID"`
	Comments   []relComment `gorm:"foreignKey:ArticleID"`
	Tags       []relTag     `gorm:"many2many:admin_rel_article_tags;joinForeignKey:ArticleID;joinReferences:TagID"`
}

func (relArticle) TableName() string { return "admin_rel_articles" }

type polyNote struct {
	ID        int64 `gorm:"primaryKey"`
	OwnerID   int64
	OwnerType string
	Body      string
}

type polyHost struct {
	ID    int64 `gorm:"primaryKey"`
	Title string
	Notes []polyNote `gorm:"polymorphic:Owner;"`
}

func seedRelated(t *testing.T, db *gorm.DB) {
	t.Helper()
	ddl := `
		CREATE TABLE admin_rel_departments (
			id bigserial PRIMARY KEY,
			name text NOT NULL,
			deleted_at timestamptz
		);
		CREATE TABLE admin_rel_categories (
			id bigserial PRIMARY KEY,
			owner_id bigint NOT NULL DEFAULT 1,
			name text NOT NULL,
			department_id bigint REFERENCES admin_rel_departments(id),
			parent_id bigint REFERENCES admin_rel_categories(id),
			deleted_at timestamptz
		);
		CREATE TABLE admin_rel_articles (
			id bigserial PRIMARY KEY,
			owner_id bigint NOT NULL,
			title text NOT NULL,
			category_id bigint REFERENCES admin_rel_categories(id)
		);
		CREATE TABLE admin_rel_profiles (
			id bigserial PRIMARY KEY,
			article_id bigint NOT NULL REFERENCES admin_rel_articles(id),
			summary text NOT NULL,
			deleted_at timestamptz
		);
		CREATE TABLE admin_rel_comments (
			id bigserial PRIMARY KEY,
			article_id bigint NOT NULL REFERENCES admin_rel_articles(id),
			body text NOT NULL,
			deleted_at timestamptz
		);
		CREATE TABLE admin_rel_tags (
			id bigserial PRIMARY KEY,
			name text NOT NULL,
			deleted_at timestamptz
		);
		CREATE TABLE admin_rel_article_tags (
			article_id bigint NOT NULL REFERENCES admin_rel_articles(id),
			tag_id bigint NOT NULL REFERENCES admin_rel_tags(id),
			PRIMARY KEY (article_id, tag_id)
		);
	`
	if err := db.Exec(ddl).Error; err != nil {
		t.Fatal(err)
	}
	seedSQL := `
		INSERT INTO admin_rel_departments(id, name, deleted_at) VALUES
			(1, 'Engineering', NULL),
			(2, 'GhostDept', '2026-01-01T00:00:00Z');
		INSERT INTO admin_rel_categories(id, owner_id, name, department_id, parent_id, deleted_at) VALUES
			(1, 1, 'Root_Platform', 1, NULL, NULL),
			(2, 1, '50% Backend', 1, 1, NULL),
			(3, 1, 'DeletedCat', 2, NULL, '2026-01-01T00:00:00Z'),
			(4, 2, 'ForeignCat', 1, NULL, NULL);
		INSERT INTO admin_rel_articles(id, owner_id, title, category_id) VALUES
			(1, 1, 'Postgres Guide', 2),
			(2, 1, 'Uncategorized Draft', NULL),
			(3, 1, 'Orphaned Cat Article', 3),
			(4, 2, 'Foreign Postgres Guide', 4);
		INSERT INTO admin_rel_profiles(article_id, summary, deleted_at) VALUES
			(1, 'Deep dive into indexes', NULL),
			(2, 'Deleted summary secret', '2026-01-01T00:00:00Z');
		INSERT INTO admin_rel_comments(article_id, body, deleted_at) VALUES
			(1, 'Great comment one', NULL),
			(1, 'Great comment two', NULL),
			(1, 'Great comment three', NULL),
			(2, 'Removed comment whisper', '2026-01-01T00:00:00Z');
		INSERT INTO admin_rel_tags(id, name, deleted_at) VALUES
			(1, 'rustlang', NULL),
			(2, 'rust-postgres', NULL),
			(3, 'retired-tag', '2026-01-01T00:00:00Z');
		INSERT INTO admin_rel_article_tags(article_id, tag_id) VALUES
			(1, 1),
			(1, 2),
			(2, 3);
		SELECT setval('admin_rel_departments_id_seq', 10);
		SELECT setval('admin_rel_categories_id_seq', 10);
		SELECT setval('admin_rel_articles_id_seq', 10);
		SELECT setval('admin_rel_tags_id_seq', 10);
	`
	if err := db.Exec(seedSQL).Error; err != nil {
		t.Fatal(err)
	}
}

func TestRelatedModelSearch(t *testing.T) {
	db := postgres.New(t).DB
	seedRelated(t, db)
	allow := func(*http.Request, admin.Action, *relArticle) bool { return true }
	scope := func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) }

	// Invalid search paths fail fast at registration.
	badPaths := []struct {
		name string
		path string
		want string
	}{
		{"empty", "", "must not be empty"},
		{"leading dot", ".Title", "invalid admin search path"},
		{"trailing dot", "Category.", "invalid admin search path"},
		{"double dot", "Category..Name", "invalid admin search path"},
		{"too deep", "Category.Parent.Parent.Parent.Name", "exceeds maximum relation depth"},
		{"unknown relation", "Missing.Name", "unknown admin search relation"},
		{"unknown leaf", "Category.Missing", "unknown admin search field"},
		{"non-string leaf", "Category.ID", "must be a string column"},
	}
	for _, tc := range badPaths {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			_, err := admin.Routes(admin.Config[relArticle]{
				DB: db, Slug: "articles", Fields: []admin.Field{{Name: "Title", Required: true}},
				Authorize: allow, Scope: scope, CSRFToken: func(context.Context) string { return "t" },
				Search: []string{tc.path},
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("path %q: got %v, want %q", tc.path, err, tc.want)
			}
		})
	}
	// Polymorphic relation is rejected.
	if _, err := admin.Routes(admin.Config[polyHost]{
		DB: db, Slug: "poly", Fields: []admin.Field{{Name: "Title", Required: true}},
		Authorize: func(*http.Request, admin.Action, *polyHost) bool { return true },
		Scope:     func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
		CSRFToken: func(context.Context) string { return "t" },
		Search:    []string{"Notes.Body"},
	}); err == nil || !strings.Contains(err.Error(), "polymorphic") {
		t.Fatalf("expected polymorphic rejection, got %v", err)
	}

	routes, err := admin.Routes(admin.Config[relArticle]{
		DB:        db,
		Slug:      "articles",
		Fields:    []admin.Field{{Name: "Title", Label: "Title", Required: true}},
		Authorize: allow,
		Scope:     scope,
		CSRFToken: func(context.Context) string { return "t" },
		Search: []string{
			"Title",
			"Category.Name",
			"Category.Department.Name",
			"Category.Parent.Name",
			"Category.Parent.Department.Name",
			"Profile.Summary",
			"Comments.Body",
			"Tags.Name",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, db: db, router: router}

	cases := []struct {
		name      string
		query     string
		wantNames []string
		wantCount string
	}{
		{"all includes null FK and respects scope", "", []string{"Postgres Guide", "Uncategorized Draft", "Orphaned Cat Article"}, "3 results"},
		{"direct column with null FK", "Draft", []string{"Uncategorized Draft"}, "1 result"},
		{"belongs_to with LIKE wildcard escaped", "50%", []string{"Postgres Guide"}, "1 result"},
		{"belongs_to underscore literal", "Root_Platform", []string{"Postgres Guide"}, "1 result"},
		{"belongs_to wildcard does not overmatch", "RootXPlatform", nil, "0 results"},
		{"two-hop belongs_to", "engineering", []string{"Postgres Guide"}, "1 result"},
		{"three-hop self-ref + belongs_to", "Engineering", []string{"Postgres Guide"}, "1 result"},
		{"has_one", "indexes", []string{"Postgres Guide"}, "1 result"},
		{"has_many deduplicates and keeps exact count", "Great comment", []string{"Postgres Guide"}, "1 result"},
		{"many2many deduplicates and keeps exact count", "rust", []string{"Postgres Guide"}, "1 result"},
		{"multi-term across direct + related + m2m", "Guide Engineering rustlang", []string{"Postgres Guide"}, "1 result"},
		{"soft-deleted category excluded", "DeletedCat", nil, "0 results"},
		{"soft-deleted department excluded", "GhostDept", nil, "0 results"},
		{"soft-deleted profile excluded", "secret", nil, "0 results"},
		{"soft-deleted comment excluded", "whisper", nil, "0 results"},
		{"soft-deleted tag excluded", "retired-tag", nil, "0 results"},
		{"scope prevents foreign leak", "ForeignCat", nil, "0 results"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := "/admin/articles/"
			if tc.query != "" {
				u += "?q=" + url.QueryEscape(tc.query)
			}
			body := h.send("GET", u, nil, nil, 200).Body.String()
			got := names(body)
			if !slices.Equal(got, tc.wantNames) {
				t.Fatalf("query %q: rows %v want %v", tc.query, got, tc.wantNames)
			}
			if !strings.Contains(body, "<p>"+tc.wantCount+"</p>") {
				t.Fatalf("query %q: missing count %q:\n%s", tc.query, tc.wantCount, body)
			}
		})
	}
}

func TestSiteAutocompleteEndToEnd(t *testing.T) {
	db := postgres.New(t).DB
	seedRelated(t, db)
	// Add extra categories so autocomplete pagination (limit 20) has >1 page.
	for i := 1; i <= 25; i++ {
		name := fmt.Sprintf("Cat %02d", i)
		if i == 25 {
			name = `Cat 25 <script>x</script>`
		}
		if err := db.Exec(`INSERT INTO admin_rel_categories(owner_id, name, department_id) VALUES (1, ?, 1)`, name).Error; err != nil {
			t.Fatal(err)
		}
	}

	st := &staff{}
	origGrants := map[int64][]string{
		1: {"articles.view", "articles.create", "articles.update", "articles.delete", "categories.view", "categories.create", "categories.update"},
		2: {"articles.view", "articles.create", "articles.update"}, // NO categories.view!
	}
	savedGrants := grants
	grants = origGrants
	t.Cleanup(func() { grants = savedGrants })

	site, err := admin.NewSite(admin.SiteConfig{
		DB:         db,
		Staff:      st,
		CSRFToken:  func(context.Context) string { return "token" },
		Middleware: []cicadel.Middleware{func(next http.Handler) http.Handler { return next }},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Register articles BEFORE categories (forward reference!) with optional CategoryID autocomplete.
	if err := admin.Register(site, admin.Config[relArticle]{
		Slug:  "articles",
		Title: "Articles",
		Fields: []admin.Field{
			{Name: "ID", Label: "ID", ReadOnly: true},
			{Name: "Title", Label: "Title", Required: true},
			{Name: "CategoryID", Label: "Category", Autocomplete: site.Autocomplete("categories")},
		},
		Scope:  func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) },
		Seed:   func(*http.Request) relArticle { return relArticle{OwnerID: 1} },
		Search: []string{"Title", "Category.Name"},
	}); err != nil {
		t.Fatal(err)
	}
	// Register categories AFTER articles, including self-referential ParentID autocomplete!
	if err := admin.Register(site, admin.Config[relCategory]{
		Slug:  "categories",
		Title: "Categories",
		Fields: []admin.Field{
			{Name: "Name", Label: "Name", Required: true},
			{Name: "ParentID", Label: "Parent", Autocomplete: site.Autocomplete("categories")},
		},
		Scope:  func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) },
		Seed:   func(*http.Request) relCategory { return relCategory{OwnerID: 1} },
		Search: []string{"Name", "Department.Name"},
	}); err != nil {
		t.Fatal(err)
	}

	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App()})
	if err := (management.Manager{App: app, DB: db}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if msgs, err := app.SystemChecks(t.Context(), false); err != nil || len(msgs) != 0 {
		t.Fatalf("unexpected site checks: %v %+v", err, msgs)
	}

	h := &harness{t: t, db: db, router: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host, r.URL.Scheme, r.URL.Host = "testserver", "https", "testserver"
		app.ServeHTTP(w, r)
	})}

	// 1. Site serves versioned htmx script only to staff.
	htmxPath := "/admin/_htmx-" + htmx.Version + ".min.js"
	h.send("GET", htmxPath, nil, nil, 403)
	jsRes := h.send("GET", htmxPath, nil, as("ada"), 200)
	if jsRes.Body.Len() == 0 || !strings.Contains(jsRes.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("htmx script response: %d %q", jsRes.Body.Len(), jsRes.Header().Get("Cache-Control"))
	}

	// 2. List displays related labels (batch loaded) instead of raw IDs.
	listAda := h.send("GET", "/admin/articles/", nil, as("ada"), 200).Body.String()
	if !strings.Contains(listAda, "<td>50% Backend</td>") {
		t.Fatalf("list did not resolve autocomplete label:\n%s", listAda)
	}
	// Bob lacks categories.view, so list never leaks category labels.
	listBob := h.send("GET", "/admin/articles/", nil, as("bob"), 200).Body.String()
	if strings.Contains(listBob, "50% Backend") {
		t.Fatalf("list leaked category label to user without categories.view:\n%s", listBob)
	}

	// 3. Edit page renders autocomplete widget, htmx script, hx-include, and pins selected option even when past page 1.
	var lastCat relCategory
	if err := db.Where("name LIKE ?", "Cat 25%").First(&lastCat).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&relArticle{}).Where("id = ?", 1).Update("category_id", lastCat.ID).Error; err != nil {
		t.Fatal(err)
	}
	editAda := h.send("GET", "/admin/articles/1", nil, as("ada"), 200).Body.String()
	for _, want := range []string{
		`src="` + htmxPath + `"`,
		`data-autocomplete="/admin/categories/autocomplete"`,
		`hx-get="/admin/categories/autocomplete?field=CategoryID"`,
		`hx-include="#CategoryID"`,
		fmt.Sprintf(`<option value="%d" selected>Cat 25 &lt;script&gt;x&lt;/script&gt;</option>`, lastCat.ID),
	} {
		if !strings.Contains(editAda, want) {
			t.Fatalf("edit page missing %q:\n%s", want, editAda)
		}
	}
	if strings.Contains(editAda, `<script>x</script>`) {
		t.Fatalf("unescaped label in autocomplete:\n%s", editAda)
	}

	// 4. Autocomplete endpoint JSON mode: pagination, search, related search, scope isolation, headers.
	h.send("GET", "/admin/categories/autocomplete", nil, nil, 403)
	h.send("GET", "/admin/categories/autocomplete", nil, as("bob"), 403)

	p1Res := h.send("GET", "/admin/categories/autocomplete", nil, as("ada"), 200)
	if p1Res.Header().Get("Cache-Control") != "no-store" || !strings.Contains(p1Res.Header().Get("Vary"), "HX-Request") {
		t.Fatalf("bad autocomplete headers: %+v", p1Res.Header())
	}
	var p1 admin.AutocompleteResponse
	if err := json.Unmarshal(p1Res.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if len(p1.Results) != admin.DefaultAutocompleteLimit || !p1.HasMore {
		t.Fatalf("page 1: len=%d hasMore=%v", len(p1.Results), p1.HasMore)
	}
	for _, item := range p1.Results {
		if item.Label == "ForeignCat" || item.Label == "DeletedCat" {
			t.Fatalf("scope/soft-delete leaked in autocomplete: %+v", item)
		}
	}

	var p2 admin.AutocompleteResponse
	if err := json.Unmarshal(h.send("GET", "/admin/categories/autocomplete?page=2", nil, as("ada"), 200).Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Results) == 0 || p2.HasMore {
		t.Fatalf("page 2: len=%d hasMore=%v", len(p2.Results), p2.HasMore)
	}

	// Search in autocomplete (including related Department.Name and empty matches returning [] not null).
	var qRes admin.AutocompleteResponse
	if err := json.Unmarshal(h.send("GET", "/admin/categories/autocomplete?q=50%25", nil, as("ada"), 200).Body.Bytes(), &qRes); err != nil {
		t.Fatal(err)
	}
	if len(qRes.Results) != 1 || qRes.Results[0].Label != "50% Backend" {
		t.Fatalf("search 50%%: %+v", qRes)
	}
	emptyBody := h.send("GET", "/admin/categories/autocomplete?q=zzzz-no-match", nil, as("ada"), 200).Body.String()
	if !strings.Contains(emptyBody, `"results":[]`) {
		t.Fatalf("expected JSON empty array, got %s", emptyBody)
	}

	// 5. Autocomplete htmx fragment mode: preserves selected via both ?selected= and ?field=CategoryID&CategoryID=.
	hxHeader := http.Header{}
	hxHeader.Set("X-User", "ada")
	hxHeader.Set("HX-Request", "true")
	frag1 := h.send("GET", fmt.Sprintf("/admin/categories/autocomplete?q=50%%25&field=CategoryID&CategoryID=%d", lastCat.ID), nil, hxHeader, 200).Body.String()
	if !strings.Contains(frag1, fmt.Sprintf(`<option value="%d" selected>Cat 25 &lt;script&gt;x&lt;/script&gt;</option>`, lastCat.ID)) || !strings.Contains(frag1, `50% Backend`) {
		t.Fatalf("htmx fragment did not preserve live selection:\n%s", frag1)
	}
	// Clearing selection via hx-include sends CategoryID="" -> nothing pinned.
	fragCleared := h.send("GET", "/admin/categories/autocomplete?q=50%25&field=CategoryID&CategoryID=", nil, hxHeader, 200).Body.String()
	if strings.Contains(fragCleared, "selected") || !strings.Contains(fragCleared, `<option value="">—</option>`) {
		t.Fatalf("cleared optional selection wrong:\n%s", fragCleared)
	}
	// Required mode without selection shows Select…; out-of-scope selected ID (4 = ForeignCat) is NEVER leaked.
	fragForeign := h.send("GET", "/admin/categories/autocomplete?q=50%25&selected=4&required=true", nil, hxHeader, 200).Body.String()
	if strings.Contains(fragForeign, "ForeignCat") || !strings.Contains(fragForeign, `Select…`) {
		t.Fatalf("foreign selected ID leaked or required placeholder missing:\n%s", fragForeign)
	}

	// 6. Malformed query parameters answer 400.
	for _, bad := range []string{
		"?page=0", "?page=-1", "?page=abc", "?page=1001",
		"?selected=0", "?selected=-2", "?selected=abc",
		"?required=yes", "?field=bad", "?field=q",
		"?q=a&q=b", "?q=" + strings.Repeat("a", 201),
		"?q=1+2+3+4+5+6+7+8+9+10+11",
	} {
		h.send("GET", "/admin/categories/autocomplete"+bad, nil, as("ada"), 400)
	}

	// 7. Transactional save validation: valid, optional clear to NULL, out-of-scope, unauthorized target, nonexistent.
	h.send("POST", "/admin/articles/new", url.Values{"Title": {"Scoped Valid"}, "CategoryID": {"2"}}, as("ada"), 303)
	var saved relArticle
	if err := db.Where("title = ?", "Scoped Valid").First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if saved.CategoryID == nil || *saved.CategoryID != 2 {
		t.Fatalf("expected CategoryID=2, got %+v", saved)
	}

	// Clear optional *int64 FK to NULL.
	h.send("POST", fmt.Sprintf("/admin/articles/%d", saved.ID), url.Values{"Title": {"Cleared Cat"}, "CategoryID": {""}}, as("ada"), 303)
	if err := db.First(&saved, saved.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.CategoryID != nil {
		t.Fatalf("expected NULL CategoryID, got %v", *saved.CategoryID)
	}

	// Foreign-scope category (4), soft-deleted category (3), nonexistent (99999), negative (-1), and unauthorized Bob all get 422 and record nothing.
	logsBefore, err := site.Log().Entries(t.Context(), db, admin.LogQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		user string
		cat  string
	}{
		{"foreign scope", "ada", "4"},
		{"soft deleted", "ada", "3"},
		{"nonexistent", "ada", "99999"},
		{"zero", "ada", "0"},
		{"unauthorized target", "bob", "2"},
	} {
		t.Run("reject_save/"+tc.name, func(t *testing.T) {
			res := h.send("POST", "/admin/articles/new", url.Values{"Title": {"Bad " + tc.name}, "CategoryID": {tc.cat}}, as(tc.user), 422).Body.String()
			if !strings.Contains(res, "Select an available related record.") {
				t.Fatalf("missing validation message:\n%s", res)
			}
			if strings.Contains(res, "ForeignCat") {
				t.Fatalf("leaked foreign label on 422:\n%s", res)
			}
		})
	}
	logsAfter, err := site.Log().Entries(t.Context(), db, admin.LogQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(logsAfter) != len(logsBefore) {
		t.Fatalf("rejected saves wrote %d log entries", len(logsAfter)-len(logsBefore))
	}

	// 8. Concurrent save vs delete on autocomplete target under -race.
	var tempCat relCategory
	if err := db.Create(&relCategory{OwnerID: 1, Name: "Ephemeral"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Where("name = ?", "Ephemeral").First(&tempCat).Error; err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var saveCode, delCode int
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		r := httptest.NewRequest("POST", "/admin/articles/new", strings.NewReader(url.Values{"Title": {"Race Art"}, "CategoryID": {strconv.FormatInt(tempCat.ID, 10)}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-User", "ada")
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, r)
		saveCode = w.Code
	}()
	go func() {
		defer wg.Done()
		<-start
		if err := db.Delete(&relCategory{}, tempCat.ID).Error; err != nil {
			delCode = 500
		} else {
			delCode = 200
		}
	}()
	close(start)
	wg.Wait()
	if delCode != 200 || (saveCode != 303 && saveCode != 422) {
		t.Fatalf("concurrent save/delete: save=%d del=%d", saveCode, delCode)
	}
}

func TestSiteAutocompleteChecksAndRegistrationErrors(t *testing.T) {
	db := postgres.New(t).DB
	seedRelated(t, db)
	st := &staff{}

	siteA, err := admin.NewSite(admin.SiteConfig{DB: db, Staff: st, CSRFToken: func(context.Context) string { return "t" }, Middleware: []cicadel.Middleware{func(h http.Handler) http.Handler { return h }}})
	if err != nil {
		t.Fatal(err)
	}
	siteB, err := admin.NewSite(admin.SiteConfig{DB: db, Staff: st, CSRFToken: func(context.Context) string { return "t" }, Middleware: []cicadel.Middleware{func(h http.Handler) http.Handler { return h }}})
	if err != nil {
		t.Fatal(err)
	}

	// Bad field configs rejected at Register time.
	if err := admin.Register(siteA, admin.Config[relArticle]{
		Slug: "bad1", Fields: []admin.Field{{Name: "Title", Autocomplete: siteA.Autocomplete("categories")}},
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err == nil || !strings.Contains(err.Error(), "integer column") {
		t.Fatalf("expected integer column error, got %v", err)
	}
	if err := admin.Register(siteA, admin.Config[relArticle]{
		Slug: "bad2", Fields: []admin.Field{{Name: "CategoryID", Choices: []forms.Choice{{Value: "1", Label: "A"}}, Autocomplete: siteA.Autocomplete("categories")}},
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err == nil || !strings.Contains(err.Error(), "both Choices and Autocomplete") {
		t.Fatalf("expected choices+autocomplete error, got %v", err)
	}
	if err := admin.Register(siteA, admin.Config[relArticle]{
		Slug: "bad3", Fields: []admin.Field{{Name: "CategoryID", Autocomplete: siteB.Autocomplete("categories")}},
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err == nil || !strings.Contains(err.Error(), "different site") {
		t.Fatalf("expected different site error, got %v", err)
	}
	if err := admin.Register(siteA, admin.Config[relArticle]{
		Slug: "bad4", Fields: []admin.Field{{Name: "CategoryID", Autocomplete: &admin.Autocomplete{}}},
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err == nil || !strings.Contains(err.Error(), "uninitialized autocomplete") {
		t.Fatalf("expected uninitialized error, got %v", err)
	}
	if err := admin.Register(siteA, admin.Config[relArticle]{
		Slug: "bad5", Fields: []admin.Field{{Name: "CategoryID", Autocomplete: siteA.Autocomplete("BAD SLUG")}},
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err == nil || !strings.Contains(err.Error(), "invalid slug") {
		t.Fatalf("expected invalid slug error, got %v", err)
	}

	// Register two broken autocomplete targets (one unregistered, one registered without Search)
	// and verify SystemChecks reports ONE admin:site:autocomplete Error diagnostic naming both
	// (no duplicate-ID failure).
	if err := admin.Register(siteA, admin.Config[relCategory]{
		Slug:   "nosearch",
		Fields: []admin.Field{{Name: "Name", Required: true}, {Name: "ParentID", Autocomplete: siteA.Autocomplete("missing")}},
		Scope:  func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err != nil {
		t.Fatal(err)
	}
	if err := admin.Register(siteA, admin.Config[relArticle]{
		Slug:   "articles",
		Fields: []admin.Field{{Name: "Title", Required: true}, {Name: "CategoryID", Autocomplete: siteA.Autocomplete("nosearch")}},
		Scope:  func(_ *http.Request, db *gorm.DB) *gorm.DB { return db },
	}); err != nil {
		t.Fatal(err)
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{siteA.App()})
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := app.SystemChecks(t.Context(), false)
	if err != nil {
		t.Fatalf("SystemChecks failed: %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != "admin:site:autocomplete" || msgs[0].Severity != cicadel.Error {
		t.Fatalf("unexpected checks: %+v", msgs)
	}
	if !strings.Contains(msgs[0].Message, `"missing"`) || !strings.Contains(msgs[0].Message, `"nosearch"`) {
		t.Fatalf("check message missing both broken targets: %q", msgs[0].Message)
	}
	if err := app.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "admin:site:autocomplete") {
		t.Fatalf("expected Start to fail on broken autocomplete check, got %v", err)
	}
}

func TestStandaloneAutocomplete(t *testing.T) {
	db := postgres.New(t).DB
	seedRelated(t, db)

	// NewAutocomplete rejects invalid configs.
	if _, err := admin.NewAutocomplete(admin.AutocompleteConfig[relCategory]{}); err == nil {
		t.Fatal("expected error for missing Scope/Search")
	}
	if _, err := admin.NewAutocomplete(admin.AutocompleteConfig[relCategory]{
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }, Search: []string{"Name"}, Limit: admin.MaxAutocompleteLimit + 1,
	}); err == nil {
		t.Fatal("expected error for excessive Limit")
	}
	if _, err := admin.NewAutocomplete(admin.AutocompleteConfig[string]{
		Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }, Search: []string{"Name"},
	}); err == nil {
		t.Fatal("expected error for non-struct")
	}

	// Standalone autocomplete with DB=nil (inherits owning Config.DB), custom Label, related Search, per-row Authorize.
	catAC, err := admin.NewAutocomplete(admin.AutocompleteConfig[relCategory]{
		Search: []string{"Name", "Department.Name"},
		Scope:  func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) },
		Authorize: func(r *http.Request, c *relCategory) bool {
			return c == nil || c.Name != "Root_Platform"
		},
		Label: func(c *relCategory) string { return "CAT:" + c.Name },
		Limit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := admin.Routes(admin.Config[relArticle]{
		DB:   db,
		Slug: "articles",
		Fields: []admin.Field{
			{Name: "Title", Required: true},
			{Name: "CategoryID", Label: "Category", Autocomplete: catAC},
		},
		Authorize: func(r *http.Request, a admin.Action, _ *relArticle) bool {
			if r.Header.Get("X-Role") == "viewer" {
				return a == admin.List || a == admin.View
			}
			return true
		},
		Scope:     func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) },
		CSRFToken: func(context.Context) string { return "token" },
		Seed:      func(*http.Request) relArticle { return relArticle{OwnerID: 1} },
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, db: db, router: router}

	// Standalone form references htmx.ScriptPath and mounts /admin/articles/autocomplete/CategoryID.
	formPage := h.send("GET", "/admin/articles/new", nil, nil, 200).Body.String()
	if !strings.Contains(formPage, htmx.ScriptPath) || !strings.Contains(formPage, "/admin/articles/autocomplete/CategoryID") {
		t.Fatalf("standalone autocomplete page missing script or endpoint:\n%s", formPage)
	}

	// Viewer (List/View only) gets 403 on standalone autocomplete endpoint, but still sees labels in list.
	h.send("GET", "/admin/articles/autocomplete/CategoryID", nil, http.Header{"X-Role": {"viewer"}}, 403)
	listViewer := h.send("GET", "/admin/articles/", nil, http.Header{"X-Role": {"viewer"}}, 200).Body.String()
	if !strings.Contains(listViewer, "CAT:50% Backend") {
		t.Fatalf("viewer list missing custom label:\n%s", listViewer)
	}

	// Editor gets custom-labeled results; per-row denied Root_Platform (id=1) is hidden and rejected on save.
	var resp admin.AutocompleteResponse
	if err := json.Unmarshal(h.send("GET", "/admin/articles/autocomplete/CategoryID?q=Engineering", nil, nil, 200).Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Label != "CAT:50% Backend" {
		t.Fatalf("standalone results: %+v", resp)
	}
	h.send("POST", "/admin/articles/new", url.Values{"Title": {"Denied Cat"}, "CategoryID": {"1"}}, nil, 422)
	h.send("POST", "/admin/articles/new", url.Values{"Title": {"Allowed Cat"}, "CategoryID": {"2"}}, nil, 303)
}
