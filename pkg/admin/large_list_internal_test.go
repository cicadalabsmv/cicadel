package admin

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"gorm.io/gorm"
)

type wideCategory struct {
	ID       int64
	Name     string `gorm:"column:display_name"`
	Payload  string
	ParentID *int64
	Parent   *wideCategory
}

func (wideCategory) TableName() string { return "wide_categories" }

type hookedCategory struct {
	ID      int64
	Name    string `gorm:"column:display_name"`
	Payload string
}

func (hookedCategory) TableName() string { return "wide_categories" }

func (c *hookedCategory) AfterFind(*gorm.DB) error {
	if c.Payload != "" {
		c.Name = "hook"
	}
	return nil
}

func TestAutocompleteProjectionGuards(t *testing.T) {
	scope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	config := AutocompleteConfig[wideCategory]{Scope: scope, Search: []string{"Parent.Name"}}
	ac, err := NewAutocomplete(config)
	if err != nil {
		t.Fatal(err)
	}
	backend := ac.backend.(*modelAutocomplete[wideCategory])
	if backend.labelColumn != backend.pk {
		t.Fatal("related-only search should select the key for the default label")
	}
	config.SearchMode = SearchMode(99)
	if _, err = NewAutocomplete(config); err == nil || !strings.Contains(err.Error(), "SearchMode") {
		t.Fatalf("invalid mode: %v", err)
	}
	hooked, err := NewAutocomplete(AutocompleteConfig[hookedCategory]{Scope: scope, Search: []string{"Name"}, SearchMode: SearchPrefix})
	if err != nil {
		t.Fatal(err)
	}
	if hooked.backend.(*modelAutocomplete[hookedCategory]).labelColumn != nil {
		t.Fatal("AfterFind requires the original projection")
	}
}

func TestAutocompleteWideRows(t *testing.T) {
	db := postgres.New(t).DB
	if err := db.Exec(`CREATE TABLE wide_categories(id bigint PRIMARY KEY, display_name text, payload jsonb, parent_id bigint);
	INSERT INTO wide_categories VALUES (1,'Alpha',jsonb_build_object('body',repeat('x',8192)),NULL),
	(2,'Beta','{}',1),(3,'Other Alpha','{}',1)`).Error; err != nil {
		t.Fatal(err)
	}
	var queries []string
	if err := db.Callback().Query().After("gorm:query").Register("test:projection", func(q *gorm.DB) {
		queries = append(queries, q.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	scope := func(_ *http.Request, q *gorm.DB) *gorm.DB { return q }
	config := AutocompleteConfig[wideCategory]{Scope: scope, Search: []string{"Name"}, SearchMode: SearchPrefix}
	newBackend := func(c AutocompleteConfig[wideCategory]) autocompleteBackend {
		t.Helper()
		ac, err := NewAutocomplete(c)
		if err != nil {
			t.Fatal(err)
		}
		return ac.backend
	}
	check := func(a autocompleteBackend, term, want string) {
		t.Helper()
		got, err := a.search(r, db, term, 1)
		if err != nil || !slices.Equal(got.Results, []AutocompleteResult{{ID: 1, Label: want}}) {
			t.Fatalf("search: %+v, %v", got, err)
		}
		label, ok, err := a.label(r, db, 1)
		if err != nil || !ok || label != want {
			t.Fatalf("label: %q %v %v", label, ok, err)
		}
		labels, err := a.labels(r, db, []int64{1, 1})
		if err != nil || labels[1] != want {
			t.Fatalf("labels: %v %v", labels, err)
		}
	}
	check(newBackend(config), "al", "Alpha")
	if len(queries) != 3 {
		t.Fatalf("queries: %v", queries)
	}
	for _, query := range queries {
		if !strings.HasPrefix(query, `SELECT "wide_categories"."id","wide_categories"."display_name" FROM`) {
			t.Fatalf("expected key and label only: %s", query)
		}
	}
	related := config
	related.Search = []string{"Parent.Name"}
	related.SearchMode = SearchExact
	got, err := newBackend(related).search(r, db, "Alpha", 1)
	if err != nil || !slices.Equal(got.Results, []AutocompleteResult{{2, "2"}, {3, "3"}}) || !strings.HasPrefix(queries[3], `SELECT "wide_categories"."id" FROM`) {
		t.Fatalf("related-only search: %+v %v %v", got, err, queries)
	}
	custom := config
	custom.Label = func(c *wideCategory) string {
		if len(c.Payload) > 8192 {
			return "wide"
		}
		return "missing"
	}
	check(newBackend(custom), "al", "wide")
	authorized := config
	authorized.Authorize = func(_ *http.Request, c *wideCategory) bool { return c == nil || len(c.Payload) > 8192 }
	check(newBackend(authorized), "al", "Alpha")
	explicit := config
	explicit.Scope = func(_ *http.Request, q *gorm.DB) *gorm.DB {
		return q.Scopes(func(q *gorm.DB) *gorm.DB { return q.Select("id, upper(display_name) AS display_name") })
	}
	check(newBackend(explicit), "al", "ALPHA")
	hooked, err := NewAutocomplete(AutocompleteConfig[hookedCategory]{Scope: scope, Search: []string{"Name"}, SearchMode: SearchPrefix})
	if err != nil {
		t.Fatal(err)
	}
	check(hooked.backend, "Alpha", "hook")
}

func TestSearchPredicateLiterals(t *testing.T) {
	const term = `A%_\B'`
	for _, tc := range []struct {
		mode       SearchMode
		sql, value string
	}{
		{SearchContains, `? ILIKE ? ESCAPE '\'`, `%A\%\_\\B'%`},
		{SearchPrefix, `lower(?) LIKE lower(?) ESCAPE '\'`, `A\%\_\\B'%`},
		{SearchExact, "? = ?", term},
	} {
		if sql, value := tc.mode.predicate(term); sql != tc.sql || value != tc.value {
			t.Errorf("mode %d: got %q, %q", tc.mode, sql, value)
		}
	}
}
