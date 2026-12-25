package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

func largeListHarness[T any](t *testing.T, c admin.Config[T]) *harness {
	t.Helper()
	routes, err := admin.Routes(c)
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, db: c.DB, router: router}
}

func TestOmitResultCount(t *testing.T) {
	db := postgres.New(t).DB
	seed(t, db)
	c := config(db)
	c.OmitResultCount = true
	h := largeListHarness(t, c)
	var statements []string
	if err := db.Callback().Query().After("gorm:query").Register("test:list", func(q *gorm.DB) {
		statements = append(statements, q.Statement.SQL.String())
		if _, ok := q.Statement.ConnPool.(gorm.TxCommitter); ok {
			t.Error("unexpected pagination transaction")
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query, first, prev, next string
		size                     int
	}{
		{"", "Locked", "", "?page=2", 10},
		{"?q=item&o=Rank&page=2", "Item 11", "?o=Rank&amp;q=item", "?o=Rank&amp;page=3&amp;q=item", 10},
		{"?page=3", "Item 08", "?page=2", "", 8},
		{"?q=missing", "", "", "", 0},
		{"?q=Item+1&Kind=a&o=Rank", "Item 01", "", "", 7},
		{"?q=Locked", "Locked", "", "", 1},
		{"?q=Item+0&o=Rank&page=2", "Item 20", "?o=Rank&amp;q=Item+0", "", 1},
	} {
		statements = nil
		body := h.send("GET", "/admin/items/"+tc.query, nil, nil, 200).Body.String()
		if len(statements) != 1 || !strings.Contains(statements[0], "LIMIT") || strings.Contains(strings.ToLower(statements[0]), "count(") {
			t.Fatalf("%s: expected one bounded query, got %v", tc.query, statements)
		}
		if got := names(body); len(got) != tc.size || (tc.size > 0 && got[0] != tc.first) {
			t.Fatalf("%s: rows %q", tc.query, got)
		}
		if strings.Contains(body, " result</p>") || strings.Contains(body, " results</p>") || strings.Contains(body, `aria-current="page"`) {
			t.Fatalf("unexpected total or page numbers: %s", body)
		}
		for rel, href := range map[string]string{"prev": tc.prev, "next": tc.next} {
			link := `rel="` + rel + `"`
			if strings.Contains(body, link) != (href != "") || href != "" && !strings.Contains(body, `href="`+href+`" `+link) {
				t.Fatalf("%s: wanted %s link %q: %s", tc.query, rel, href, body)
			}
		}
	}
	h.send("GET", "/admin/items/?page=4", nil, nil, 404)
	h.send("GET", "/admin/items/?q=missing&page=2", nil, nil, 404)
	h.send("GET", "/admin/items/?page=0", nil, nil, 400)
	h.send("GET", "/admin/items/?page=1000001", nil, nil, 400)

	c.PerPage = 14
	h = largeListHarness(t, c)
	body := h.send("GET", "/admin/items/?page=2", nil, nil, 200).Body.String()
	if len(names(body)) != 14 || strings.Contains(body, `rel="next"`) || !strings.Contains(body, `href="?" rel="prev"`) {
		t.Fatalf("full final page: %s", body)
	}
}

func TestAdminSearchModes(t *testing.T) {
	db := postgres.New(t).DB
	seedRelated(t, db)
	const special = `A%_\B'`
	if err := db.Exec("UPDATE admin_rel_articles SET title = ? WHERE id=2", special).Error; err != nil {
		t.Fatal(err)
	}
	c := admin.Config[relArticle]{
		DB: db, Slug: "articles", Fields: []admin.Field{{Name: "Title"}},
		Authorize: func(*http.Request, admin.Action, *relArticle) bool { return true },
		Scope:     func(_ *http.Request, q *gorm.DB) *gorm.DB { return q.Where("owner_id = ?", 1) },
		CSRFToken: func(context.Context) string { return "token" },
		Search:    []string{"Title", "Category.Name", "Tags.Name"},
	}
	c.SearchMode = 99
	if _, err := admin.Routes(c); err == nil || !strings.Contains(err.Error(), "SearchMode") {
		t.Fatalf("invalid mode: %v", err)
	}
	for _, mode := range []admin.SearchMode{admin.SearchPrefix, admin.SearchExact} {
		c.SearchMode = mode
		h := largeListHarness(t, c)
		check := func(term string, want ...string) {
			t.Helper()
			body := h.send("GET", "/admin/articles/?q="+url.QueryEscape(term), nil, nil, 200).Body.String()
			if got := names(body); !slices.Equal(got, want) {
				t.Fatalf("mode %d term %q: got %q want %q", mode, term, got, want)
			}
		}
		check(special, special)
		check("rustlang", "Postgres Guide")
		check("retired-tag")
		check("DeletedCat")
		check("Guide")
		check("Foreign")
		check("%")
		check("_")
		if mode == admin.SearchPrefix {
			check("pOsT 50% RUST", "Postgres Guide")
			check(`a%_\`, special)
			check("a%_b")
		} else {
			check("rust")
			check("RUSTLANG")
			check("Postgres")
			check("rustlang rust-postgres", "Postgres Guide")
		}
		var response admin.AutocompleteResponse
		if err := json.Unmarshal(h.send("GET", "/admin/articles/autocomplete?q=rust", nil, nil, 200).Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if (len(response.Results) == 1) != (mode == admin.SearchPrefix) {
			t.Fatalf("mode %d autocomplete: %+v", mode, response)
		}
	}
}
