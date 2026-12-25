package admin_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alexedwards/scs/v2/memstore"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/flash"
	"github.com/cicadalabsmv/cicadel/pkg/forms"
	"github.com/cicadalabsmv/cicadel/pkg/security"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type item struct {
	ID      int64
	OwnerID int64
	Name    string
	Kind    string
	Active  bool
	Rank    int64
	Note    *string
}

func (item) TableName() string { return "admin_items" }

type refused string

func (e refused) Error() string     { return string(e) }
func (e refused) FormError() string { return string(e) }

func seed(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec(`CREATE TABLE admin_items(id bigserial PRIMARY KEY, owner_id bigint NOT NULL, name text NOT NULL, kind text NOT NULL, active boolean NOT NULL, rank bigint NOT NULL, note text)`).Error; err != nil {
		t.Fatal(err)
	}
	note := "noted"
	var rows []item
	for i := 1; i <= 25; i++ {
		kind := "a"
		if i%2 == 0 {
			kind = "b"
		}
		rows = append(rows, item{OwnerID: 1, Name: fmt.Sprintf("Item %02d", i), Kind: kind, Active: i%3 == 0, Rank: int64(i), Note: &note})
	}
	rows = append(rows,
		item{OwnerID: 1, Name: "50% off_sale", Kind: "a", Rank: 100},
		item{OwnerID: 1, Name: `Back\slash`, Kind: "a", Rank: 101},
		item{OwnerID: 1, Name: "Locked", Kind: "b", Rank: 102},
		item{OwnerID: 2, Name: "Item foreign", Kind: "a", Rank: 103},
	)
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
}

func config(db *gorm.DB) admin.Config[item] {
	return admin.Config[item]{
		DB:     db,
		Slug:   "items",
		Fields: []admin.Field{{Name: "Name", Label: "Name", Required: true}, {Name: "Rank", Label: "Rank"}, {Name: "Note", Label: "Note"}},
		Authorize: func(r *http.Request, a admin.Action, it *item) bool {
			if a == admin.Action("activate") && r.Header.Get("X-Role") != "manager" {
				return false
			}
			return it == nil || a != admin.Delete || it.Name != "Locked"
		},
		Scope:     func(r *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 1) },
		CSRFToken: func(context.Context) string { return "token" },
		Search:    []string{"Name"},
		Filters: []admin.Filter{{Name: "Active"}, {Name: "Kind", Label: "Kind", Choices: func(*http.Request) ([]forms.Choice, error) {
			return []forms.Choice{{Value: "a", Label: "Kind A"}, {Value: "b", Label: "Kind B"}}, nil
		}}},
		Ordering:     []string{"Name", "Rank"},
		DefaultOrder: "-Rank",
		PerPage:      10,
		Actions: []admin.BulkAction[item]{admin.DeleteSelected[item](), {Name: "activate", Label: "Activate", Permission: admin.Action("activate"), Run: func(r *http.Request, tx *gorm.DB, objects []*item) error {
			refuse := false
			for _, it := range objects {
				// Changes before the refusal must roll back with it.
				if err := tx.Model(it).Update("active", true).Error; err != nil {
					return err
				}
				refuse = refuse || it.Kind == "b"
			}
			if refuse {
				return refused("Kind B rows cannot be activated.")
			}
			return nil
		}}},
	}
}

type harness struct {
	t      *testing.T
	db     *gorm.DB
	router http.Handler
}

func newHarness(t *testing.T) *harness {
	db := postgres.New(t).DB
	seed(t, db)
	routes, err := admin.Routes(config(db))
	if err != nil {
		t.Fatal(err)
	}
	router, err := urls.New(routes...)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, db: db, router: router}
}

func (h *harness) send(method, target string, form url.Values, header http.Header, want int) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, r)
	if w.Code != want {
		h.t.Fatalf("%s %s: HTTP %d want %d: %s", method, target, w.Code, want, w.Body.String())
	}
	return w
}

var cell = regexp.MustCompile(`<td>([^<]*)</td>`)

// names returns the Name column of the rendered rows, in order.
func names(body string) []string {
	var out []string
	for _, row := range strings.Split(body, "<tr>")[2:] {
		if m := cell.FindStringSubmatch(row); m != nil {
			out = append(out, strings.ReplaceAll(m[1], "&#39;", "'"))
		}
	}
	return out
}

func TestListPaginationOrderingAndScope(t *testing.T) {
	h := newHarness(t)
	body := h.send("GET", "/admin/items/", nil, nil, 200).Body.String()
	got := names(body)
	if want := []string{"Locked", `Back\slash`, "50% off_sale", "Item 25", "Item 24", "Item 23", "Item 22", "Item 21", "Item 20", "Item 19"}; !slices.Equal(got, want) {
		t.Fatalf("default order: %q", got)
	}
	if !strings.Contains(body, "28 results") || !strings.Contains(body, `aria-label="Pagination"`) || !strings.Contains(body, `href="?page=2"`) {
		t.Fatalf("page chrome: %s", body)
	}
	if strings.Contains(body, "Item foreign") {
		t.Fatal("rows outside Scope listed")
	}
	if strings.Contains(body, "0x") || !strings.Contains(body, "<td>noted</td>") {
		t.Fatal("pointer fields must display their value")
	}
	if got := names(h.send("GET", "/admin/items/?page=3", nil, nil, 200).Body.String()); len(got) != 8 || got[7] != "Item 01" {
		t.Fatalf("last page: %q", got)
	}
	h.send("GET", "/admin/items/?page=4", nil, nil, 404)
	h.send("GET", "/admin/items/?page=0", nil, nil, 400)
	h.send("GET", "/admin/items/?page=x", nil, nil, 400)

	asc := h.send("GET", "/admin/items/?o=Name", nil, nil, 200).Body.String()
	if got := names(asc); got[0] != "50% off_sale" || got[1] != `Back\slash` || got[2] != "Item 01" {
		t.Fatalf("name ascending: %q", got)
	}
	// The sorted column toggles direction and reports aria-sort; other links drop the page.
	if !strings.Contains(asc, `aria-sort="ascending"><a href="?o=-Name">`) || !strings.Contains(asc, `<a href="?o=Rank">Rank</a>`) {
		t.Fatalf("sort links: %s", asc)
	}
	if got := names(h.send("GET", "/admin/items/?o=-Name", nil, nil, 200).Body.String()); got[0] != "Locked" {
		t.Fatalf("name descending: %q", got)
	}
	if body := h.send("GET", "/admin/items/?o=Rank&page=2", nil, nil, 200).Body.String(); names(body)[0] != "Item 11" || !strings.Contains(body, `href="?o=-Rank"`) {
		t.Fatalf("rank ascending page 2: %q", names(body))
	}
	for _, bad := range []string{"o=OwnerID", "o=Note", "o=name", "o=Name&o=Rank", "o=--Name"} {
		h.send("GET", "/admin/items/?"+bad, nil, nil, 400)
	}
}

func TestListSearchAndFilters(t *testing.T) {
	h := newHarness(t)
	search := func(query string) []string {
		t.Helper()
		return names(h.send("GET", "/admin/items/?"+query, nil, nil, 200).Body.String())
	}
	// "0" also matches Item 10 and Item 20.
	if body := h.send("GET", "/admin/items/?q="+url.QueryEscape("item 0")+"&o=Name", nil, nil, 200).Body.String(); !strings.Contains(body, "11 results") || names(body)[0] != "Item 01" || !strings.Contains(body, `href="?o=Name&amp;page=2&amp;q=item+0"`) {
		t.Fatalf("case-insensitive multi-term search: %q", names(body))
	}
	// Every term must match: "item" and "2" and "5".
	if got := search("q=" + url.QueryEscape("ITEM 2 5")); !slices.Equal(got, []string{"Item 25"}) {
		t.Fatalf("all terms: %q", got)
	}
	// LIKE wildcards and backslashes match literally.
	if got := search("q=" + url.QueryEscape("%")); !slices.Equal(got, []string{"50% off_sale"}) {
		t.Fatalf("percent: %q", got)
	}
	if got := search("q=_"); !slices.Equal(got, []string{"50% off_sale"}) {
		t.Fatalf("underscore: %q", got)
	}
	if got := search("q=" + url.QueryEscape(`\`)); !slices.Equal(got, []string{`Back\slash`}) {
		t.Fatalf("backslash: %q", got)
	}
	if got := search("q=foreign"); len(got) != 0 {
		t.Fatalf("search escaped Scope: %q", got)
	}
	if got := search("q=" + url.QueryEscape("'; DROP TABLE admin_items; --")); len(got) != 0 {
		t.Fatalf("injection text matched: %q", got)
	}
	if got := search("Active=true&o=Rank"); len(got) != 8 || got[0] != "Item 03" {
		t.Fatalf("bool filter: %q", got)
	}
	if got := search("Active=true&Kind=b&q=item"); !slices.Equal(got, []string{"Item 24", "Item 18", "Item 12", "Item 06"}) {
		t.Fatalf("combined filters: %q", got)
	}
	body := h.send("GET", "/admin/items/?Kind=b&q=it&o=Rank&page=1", nil, nil, 200).Body.String()
	for _, want := range []string{`<option value="b" selected>Kind B</option>`, `name="q" value="it"`, `<input type="hidden" name="o" value="Rank">`, `action="/admin/items/actions?Kind=b&amp;o=Rank&amp;page=1&amp;q=it"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	long := strings.Repeat("x", admin.MaxSearchRunes+1)
	for _, bad := range []string{"Kind=c", "Active=maybe", "Active=1", "Kind=a&Kind=b", "q=a&q=b", "q=" + long, "q=" + url.QueryEscape(strings.Repeat("a ", admin.MaxSearchTerms+1)), "q=%FF"} {
		h.send("GET", "/admin/items/?"+bad, nil, nil, 400)
	}
}

func (h *harness) count(where string, args ...any) int64 {
	h.t.Helper()
	var n int64
	if err := h.db.Model(&item{}).Where(where, args...).Count(&n).Error; err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *harness) id(name string) string {
	h.t.Helper()
	var it item
	if err := h.db.Where("name = ?", name).First(&it).Error; err != nil {
		h.t.Fatal(err)
	}
	return fmt.Sprint(it.ID)
}

func TestBulkActions(t *testing.T) {
	h := newHarness(t)
	manager := http.Header{"X-Role": {"manager"}}
	body := h.send("GET", "/admin/items/", nil, nil, 200).Body.String()
	if !strings.Contains(body, `<option value="delete">Delete selected</option>`) || strings.Contains(body, `value="activate"`) || !strings.Contains(body, `name="_selected"`) {
		t.Fatalf("offered actions: %s", body)
	}
	if body := h.send("GET", "/admin/items/", nil, manager, 200).Body.String(); !strings.Contains(body, `<option value="activate">Activate</option>`) {
		t.Fatal("manager action not offered")
	}

	one, two := h.id("Item 01"), h.id("Item 02")
	w := h.send("POST", "/admin/items/actions?Kind=a&page=2", url.Values{"action": {"delete"}, "_selected": {one, two, one}}, nil, 303)
	if loc := w.Header().Get("Location"); loc != "/admin/items/?Kind=a&page=2" {
		t.Fatalf("redirect keeps the list query: %q", loc)
	}
	if h.count("name IN ?", []string{"Item 01", "Item 02"}) != 0 {
		t.Fatal("selected rows not deleted")
	}

	// A denied row rolls back the whole batch.
	three, locked := h.id("Item 03"), h.id("Locked")
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {three, locked}}, nil, 403)
	// A row outside Scope is not found, and nothing changes.
	foreign := h.id("Item foreign")
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {three, foreign}}, nil, 404)
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {three, "999999"}}, nil, 404)
	if h.count("name IN ?", []string{"Item 03", "Locked", "Item foreign"}) != 3 {
		t.Fatal("failed batch changed rows")
	}

	// Permission for the action itself.
	five, six := h.id("Item 05"), h.id("Item 06")
	h.send("POST", "/admin/items/actions", url.Values{"action": {"activate"}, "_selected": {five}}, nil, 403)
	h.send("POST", "/admin/items/actions", url.Values{"action": {"activate"}, "_selected": {five}}, manager, 303)
	if h.count("name = ? AND active", "Item 05") != 1 {
		t.Fatal("activate did not run")
	}
	// A FormError re-renders the list with 422 and rolls back earlier changes.
	seven := h.id("Item 07")
	body = h.send("POST", "/admin/items/actions?o=Name", url.Values{"action": {"activate"}, "_selected": {seven, six}}, manager, 422).Body.String()
	if !strings.Contains(body, `<p role="alert">Kind B rows cannot be activated.</p>`) || names(body)[0] != "50% off_sale" {
		t.Fatalf("form error page: %s", body)
	}
	if h.count("name = ? AND active", "Item 07") != 0 {
		t.Fatal("refused action did not roll back")
	}

	body = h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}}, nil, 422).Body.String()
	if !strings.Contains(body, "Select at least one record.") {
		t.Fatal(body)
	}
	tooMany := url.Values{"action": {"delete"}}
	for i := 1; i <= 11; i++ {
		tooMany.Add("_selected", fmt.Sprint(i))
	}
	for _, bad := range []url.Values{{"action": {"nope"}, "_selected": {three}}, {"_selected": {three}}, {"action": {"delete", "activate"}, "_selected": {three}}, {"action": {"delete"}, "_selected": {"x"}}, {"action": {"delete"}, "_selected": {"0"}}, {"action": {"delete"}, "_selected": {"-3"}}, tooMany} {
		h.send("POST", "/admin/items/actions", bad, nil, 400)
	}
	// The action name in the query string does not count.
	h.send("POST", "/admin/items/actions?action=delete", url.Values{"_selected": {three}}, nil, 400)
}

func TestBulkActionsConcurrentOverlap(t *testing.T) {
	h := newHarness(t)
	a, b, c := h.id("Item 10"), h.id("Item 11"), h.id("Item 12")
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, sel := range [][]string{{a, b}, {c, b}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("POST", "/admin/items/actions", strings.NewReader(url.Values{"action": {"delete"}, "_selected": sel}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			h.router.ServeHTTP(w, r)
			codes[i] = w.Code
		}()
	}
	wg.Wait()
	slices.Sort(codes)
	// The second batch finds the shared row deleted and rolls back entirely.
	if !slices.Equal(codes, []int{303, 404}) {
		t.Fatalf("codes %v", codes)
	}
	if left := h.count("name IN ?", []string{"Item 10", "Item 11", "Item 12"}); left != 1 {
		t.Fatalf("%d rows left", left)
	}
}

func TestListRequiresListPermission(t *testing.T) {
	db := postgres.New(t).DB
	seed(t, db)
	c := config(db)
	c.Authorize = func(r *http.Request, a admin.Action, _ *item) bool { return a != admin.List }
	routes, err := admin.Routes(c)
	if err != nil {
		t.Fatal(err)
	}
	router, _ := urls.New(routes...)
	for _, r := range []*http.Request{httptest.NewRequest("GET", "/admin/items/", nil), httptest.NewRequest("POST", "/admin/items/actions", strings.NewReader("action=delete&_selected=1"))} {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s: %d", r.URL, w.Code)
		}
	}
	if db.Model(&item{}).Where("id = 1").Take(&item{}).Error != nil {
		t.Fatal("denied action deleted a row")
	}
}

func TestRoutesRejectInvalidListConfig(t *testing.T) {
	db := postgres.New(t).DB
	choices := func(*http.Request) ([]forms.Choice, error) { return nil, nil }
	run := func(*http.Request, *gorm.DB, []*item) error { return nil }
	for name, mutate := range map[string]func(*admin.Config[item]){
		"non-string search":      func(c *admin.Config[item]) { c.Search = []string{"Rank"} },
		"unknown search":         func(c *admin.Config[item]) { c.Search = []string{"Missing"} },
		"duplicate search":       func(c *admin.Config[item]) { c.Search = []string{"Name", "Name"} },
		"filter without choices": func(c *admin.Config[item]) { c.Filters = []admin.Filter{{Name: "Kind"}} },
		"unknown filter":         func(c *admin.Config[item]) { c.Filters = []admin.Filter{{Name: "Missing", Choices: choices}} },
		"duplicate filter":       func(c *admin.Config[item]) { c.Filters = []admin.Filter{{Name: "Active"}, {Name: "Active"}} },
		"unknown ordering":       func(c *admin.Config[item]) { c.Ordering = []string{"Missing"} },
		"duplicate ordering":     func(c *admin.Config[item]) { c.Ordering = []string{"Name", "Name"} },
		"default not sortable":   func(c *admin.Config[item]) { c.DefaultOrder = "Kind" },
		"per page too large":     func(c *admin.Config[item]) { c.PerPage = admin.MaxPerPage + 1 },
		"negative per page":      func(c *admin.Config[item]) { c.PerPage = -1 },
		"action without run": func(c *admin.Config[item]) {
			c.Actions = []admin.BulkAction[item]{{Name: "x", Permission: admin.Update}}
		},
		"action without perm": func(c *admin.Config[item]) { c.Actions = []admin.BulkAction[item]{{Name: "x", Run: run}} },
		"action bad name": func(c *admin.Config[item]) {
			c.Actions = []admin.BulkAction[item]{{Name: "X y", Permission: admin.Update, Run: run}}
		},
		"duplicate action": func(c *admin.Config[item]) { c.Actions = append(c.Actions, admin.DeleteSelected[item]()) },
	} {
		c := config(db)
		mutate(&c)
		if _, err := admin.Routes(c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c := config(db)
	c.DefaultOrder = "-ID"
	c.PerPage = admin.MaxPerPage
	if _, err := admin.Routes(c); err != nil {
		t.Fatalf("primary-key default order: %v", err)
	}
	// The zero list configuration keeps the original behavior.
	plain := admin.Config[item]{DB: db, Slug: "plain", Fields: []admin.Field{{Name: "Name"}}, Authorize: func(*http.Request, admin.Action, *item) bool { return true }, Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }, CSRFToken: func(context.Context) string { return "" }}
	if _, err := admin.Routes(plain); err != nil {
		t.Fatal(err)
	}
}

func TestChoicesErrorAnswers500(t *testing.T) {
	db := postgres.New(t).DB
	seed(t, db)
	c := config(db)
	c.Filters = []admin.Filter{{Name: "Kind", Choices: func(*http.Request) ([]forms.Choice, error) { return nil, errors.New("down") }}}
	routes, err := admin.Routes(c)
	if err != nil {
		t.Fatal(err)
	}
	router, _ := urls.New(routes...)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/admin/items/", nil))
	if w.Code != 500 || strings.Contains(w.Body.String(), "down") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// TestBulkActionFlashMessage follows the standard project's wiring: sessions
// and flash messages wrap the admin routes, and the list shows the result once.
func TestBulkActionFlashMessage(t *testing.T) {
	h := newHarness(t)
	sessions := security.NewSessions(memstore.New(), false)
	messages := flash.New(sessions)
	server := httptest.NewServer(messages.Middleware(sessions.LoadAndSave(h.router)))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	res, err := client.PostForm(server.URL+"/admin/items/actions?o=Name", url.Values{"action": {"delete"}, "_selected": {h.id("Item 01"), h.id("Item 02")}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Request.URL.RawQuery != "o=Name" || !strings.Contains(string(body), `<li role="status" data-level="success">Delete selected: 2 records.</li>`) {
		t.Fatalf("%d %s %s", res.StatusCode, res.Request.URL, body)
	}
	res, err = client.Get(server.URL + "/admin/items/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if strings.Contains(string(body), "Delete selected:") {
		t.Fatal("flash message shown twice")
	}
}
