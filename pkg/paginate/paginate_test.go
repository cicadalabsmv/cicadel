package paginate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/paginate"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"gorm.io/gorm"
)

func request(t *testing.T, target string, o paginate.Options) (paginate.Request, error) {
	t.Helper()
	return paginate.Parse(httptest.NewRequest("GET", target, nil), o)
}

func TestParse(t *testing.T) {
	sized := paginate.Options{SizeParam: "per_page", MaxPerPage: 50}
	for target, want := range map[string][2]int{"/": {1, 20}, "/?page=3": {3, 20}, "/?page=1000000": {1000000, 20}, "/?page=2&per_page=50": {2, 50}} {
		r, err := request(t, target, sized)
		if err != nil || r.Number != want[0] || r.Size != want[1] {
			t.Fatalf("%s: %+v %v", target, r, err)
		}
	}
	for _, target := range []string{"/?page=0", "/?page=-1", "/?page=x", "/?page=1.5", "/?page=", "/?page=1000001", "/?page=1&page=2", "/?per_page=51", "/?per_page=0", "/?page=99999999999999999999"} {
		if _, err := request(t, target, sized); !errors.Is(err, paginate.ErrInvalidPage) {
			t.Fatalf("%s: %v", target, err)
		}
	}
	// Without SizeParam the client cannot choose a page size.
	if r, err := request(t, "/?per_page=99", paginate.Options{}); err != nil || r.Size != 20 {
		t.Fatal(r, err)
	}
	for _, o := range []paginate.Options{{PerPage: -1}, {PerPage: 50, MaxPerPage: 10}, {SizeParam: "page"}, {MaxPerPage: 20000}} {
		if _, err := request(t, "/", o); err == nil {
			t.Fatalf("%+v accepted", o)
		}
	}
}

func numbers(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

func TestSlice(t *testing.T) {
	r, _ := request(t, "/?page=3", paginate.Options{PerPage: 10})
	page, err := paginate.Slice(numbers(25), r)
	if err != nil || len(page.Items) != 5 || page.Items[0] != 21 || page.Pages != 3 || page.Total != 25 || page.Start() != 21 || page.End() != 25 || !page.HasPrevious() || page.HasNext() {
		t.Fatalf("%+v %v", page, err)
	}
	// Appending to a page must not overwrite the caller's slice.
	source := numbers(25)
	first, _ := paginate.Slice(source, paginate.Request{Number: 1, Size: 10})
	_ = append(first.Items, -1)
	if source[10] != 11 {
		t.Fatal("page shares spare capacity")
	}
	if _, err := paginate.Slice(numbers(25), paginate.Request{Number: 4, Size: 10}); !errors.Is(err, paginate.ErrPageNotFound) {
		t.Fatal(err)
	}
	empty, err := paginate.Slice([]int{}, paginate.Request{Number: 1, Size: 10})
	if err != nil || empty.Pages != 1 || empty.Start() != 0 || empty.End() != 0 || empty.HasNext() || empty.HasPrevious() {
		t.Fatal(empty, err)
	}
	if _, err := paginate.Slice([]int{}, paginate.Request{Number: 2, Size: 10}); !errors.Is(err, paginate.ErrPageNotFound) {
		t.Fatal(err)
	}
	if _, err := paginate.Slice([]int{1}, paginate.Request{}); !errors.Is(err, paginate.ErrInvalidPage) {
		t.Fatal(err)
	}
}

func render(links []paginate.Link) string {
	var parts []string
	for _, l := range links {
		switch {
		case l.Gap:
			parts = append(parts, "…")
		case l.Current:
			parts = append(parts, fmt.Sprintf("[%d]", l.Number))
		default:
			parts = append(parts, fmt.Sprint(l.Number))
		}
	}
	return strings.Join(parts, " ")
}

func TestLinksElideLongRanges(t *testing.T) {
	for _, c := range []struct {
		number, pages int
		want          string
	}{
		{1, 1, "[1]"},
		{3, 5, "1 2 [3] 4 5"},
		{1, 50, "[1] 2 3 4 … 49 50"},
		{10, 50, "1 2 … 7 8 9 [10] 11 12 13 … 49 50"},
		{50, 50, "1 2 … 47 48 49 [50]"},
		{6, 50, "1 2 3 4 5 [6] 7 8 9 … 49 50"},
		{7, 50, "1 2 3 4 5 6 [7] 8 9 10 … 49 50"},
		{8, 50, "1 2 … 5 6 7 [8] 9 10 11 … 49 50"},
		{45, 50, "1 2 … 42 43 44 [45] 46 47 48 49 50"},
		{44, 50, "1 2 … 41 42 43 [44] 45 46 47 48 49 50"},
		{43, 50, "1 2 … 40 41 42 [43] 44 45 46 … 49 50"},
		{6, 10, "1 2 3 4 5 [6] 7 8 9 10"},
		{6, 11, "1 2 3 4 5 [6] 7 8 9 10 11"},
	} {
		page, err := paginate.Slice(numbers(c.pages), paginate.Request{Number: c.number, Size: 1})
		if err != nil {
			t.Fatal(err)
		}
		if got := render(page.Links(3, 2)); got != c.want {
			t.Errorf("page %d/%d: %q, want %q", c.number, c.pages, got, c.want)
		}
	}
}

func TestURLsPreserveQueryAndStayRelative(t *testing.T) {
	r, _ := request(t, "//evil.example/items?q=a%26b&page=2&tag=x&tag=y", paginate.Options{PerPage: 1})
	page, err := paginate.Slice(numbers(5), r)
	if err != nil {
		t.Fatal(err)
	}
	if got := page.URL(3); got != "?page=3&q=a%26b&tag=x&tag=y" {
		t.Fatal(got)
	}
	if got := page.URL(1); got != "?q=a%26b&tag=x&tag=y" {
		t.Fatal(got)
	}
	plain, _ := paginate.Slice(numbers(5), paginate.Request{Number: 1, Size: 1})
	if got := plain.URL(1); got != "?" {
		t.Fatal(got)
	}
}

func TestNavComponent(t *testing.T) {
	r, _ := request(t, "/items?q=%3Cscript%3E&page=2", paginate.Options{PerPage: 1})
	page, _ := paginate.Slice(numbers(3), r)
	out, err := (ui.Renderer{}).Render(context.Background(), paginate.Nav.Call(paginate.Navigation(page), ui.NoSlots{}))
	if err != nil {
		t.Fatal(err)
	}
	html := string(out)
	for _, want := range []string{`<nav aria-label="Pagination">`, `rel="prev"`, `rel="next"`, `aria-current="page">2</a>`, `href="?q=%3Cscript%3E"`, `href="?page=3&amp;q=%3Cscript%3E"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("missing %s in %s", want, html)
		}
	}
	if strings.Contains(html, "<script>") {
		t.Fatal(html)
	}
	if _, err := (ui.Renderer{}).Render(context.Background(), paginate.Nav.Call(paginate.NavProps{Next: "https://evil.example/"}, ui.NoSlots{})); err == nil {
		t.Fatal("absolute link accepted")
	}
	single, _ := paginate.Slice(numbers(1), paginate.Request{Number: 1, Size: 5})
	if props := paginate.Navigation(single); props.Previous != "" || props.Next != "" || len(props.Links) != 1 {
		t.Fatal(props)
	}
}

type item struct {
	ID    int
	Owner string
	Title string
}

func TestQueryPostgreSQL(t *testing.T) {
	db := postgres.New(t).DB
	if err := db.Exec(`CREATE TABLE items (id integer PRIMARY KEY, owner text NOT NULL, title text NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 23; i++ {
		owner := "alice"
		if i%2 == 0 {
			owner = "bob"
		}
		if err := db.Exec(`INSERT INTO items VALUES (?, ?, ?)`, i, owner, fmt.Sprint("item ", i)).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	alice := db.Where("owner = ?", "alice").Order("id DESC")
	page, err := paginate.Query[item](ctx, alice, paginate.Request{Number: 2, Size: 5})
	if err != nil || page.Total != 12 || page.Pages != 3 || len(page.Items) != 5 || page.Items[0].ID != 13 || page.Items[4].ID != 5 {
		t.Fatalf("%+v %v", page, err)
	}
	// The base query is reusable after pagination.
	last, err := paginate.Query[item](ctx, alice, paginate.Request{Number: 3, Size: 5})
	if err != nil || len(last.Items) != 2 || last.Items[1].ID != 1 {
		t.Fatalf("%+v %v", last, err)
	}
	if _, err := paginate.Query[item](ctx, alice, paginate.Request{Number: 4, Size: 5}); !errors.Is(err, paginate.ErrPageNotFound) {
		t.Fatal(err)
	}
	if _, err := paginate.Query[item](ctx, db.Where("owner = ?", "alice"), paginate.Request{Number: 1, Size: 5}); !errors.Is(err, paginate.ErrUnordered) {
		t.Fatal(err)
	}
	empty, err := paginate.Query[item](ctx, db.Where("owner = ?", "nobody").Order("id"), paginate.Request{Number: 1, Size: 5})
	if err != nil || empty.Total != 0 || empty.Pages != 1 || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatal(empty, err)
	}
	// Inside a caller's transaction, pagination sees its uncommitted rows.
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO items VALUES (100, 'carol', 'draft')`).Error; err != nil {
			return err
		}
		p, err := paginate.Query[item](ctx, tx.Where("owner = ?", "carol").Order("id"), paginate.Request{Number: 1, Size: 5})
		if err != nil || p.Total != 1 {
			return fmt.Errorf("%+v %v", p, err)
		}
		return errors.New("rollback")
	}); err == nil || err.Error() != "rollback" {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := paginate.Query[item](canceled, alice, paginate.Request{Number: 1, Size: 5}); err == nil {
		t.Fatal("canceled query succeeded")
	}

	// CountWindow runs in a single SQL statement with identical results.
	for _, mode := range []paginate.CountMode{paginate.CountWindow, paginate.CountAutocommit} {
		opts := paginate.QueryOptions{CountMode: mode}
		p, err := paginate.QueryWithOptions[item](ctx, alice, paginate.Request{Number: 2, Size: 5}, opts)
		if err != nil || p.Total != 12 || p.Pages != 3 || len(p.Items) != 5 || p.Items[0].ID != 13 || p.Items[4].ID != 5 {
			t.Fatalf("mode %d: %+v %v", mode, p, err)
		}
		if _, err := paginate.QueryWithOptions[item](ctx, alice, paginate.Request{Number: 4, Size: 5}, opts); !errors.Is(err, paginate.ErrPageNotFound) {
			t.Fatalf("mode %d out-of-range: %v", mode, err)
		}
		e, err := paginate.QueryWithOptions[item](ctx, db.Where("owner = ?", "nobody").Order("id"), paginate.Request{Number: 1, Size: 5}, opts)
		if err != nil || e.Total != 0 || e.Pages != 1 || e.Items == nil || len(e.Items) != 0 {
			t.Fatalf("mode %d empty: %+v %v", mode, e, err)
		}
	}
}

func TestConcurrentPaginationPreservesCaller(t *testing.T) {
	db := postgres.New(t).DB
	if err := db.Exec(`CREATE TABLE items (id int PRIMARY KEY, owner text, title text);
		INSERT INTO items VALUES (1, 'alice', 'one'), (2, 'bob', 'two'), (3, 'alice', 'three')`).Error; err != nil {
		t.Fatal(err)
	}
	base := db.Where("owner = ?", "alice").Order("id")
	stmt := base.Statement
	original := stmt.Context
	var wg sync.WaitGroup
	for _, mode := range []paginate.CountMode{paginate.CountTransaction, paginate.CountAutocommit, paginate.CountWindow} {
		for _, n := range []int{1, 2} {
			wg.Go(func() {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				p, err := paginate.QueryWithOptions[item](ctx, base, paginate.Request{Number: n, Size: 1}, paginate.QueryOptions{CountMode: mode})
				if err != nil || p.Total != 2 || len(p.Items) != 1 || p.Items[0].ID != 2*n-1 {
					t.Errorf("mode %d, page %d: %+v, %v", mode, n, p, err)
				}
			})
		}
	}
	wg.Wait()
	if base.Statement != stmt || stmt.Context != original || stmt.Model != nil || stmt.Schema != nil || stmt.Table != "" ||
		stmt.Dest != nil || len(stmt.Clauses) != 2 || len(stmt.Selects) != 0 || stmt.SQL.Len() != 0 {
		t.Fatal("pagination mutated caller statement")
	}
}
