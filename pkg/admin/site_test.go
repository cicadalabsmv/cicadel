package admin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/management"
	"gorm.io/gorm"
)

// staff is a test Staff policy: the X-User header names the member, and
// permissions are fixed per member. X-Impersonator marks impersonation.
type staff struct {
	mu    sync.Mutex
	calls map[string]int
	fail  bool
}

var members = map[string]admin.Member{"ada": {ID: 1, Name: "ada"}, "bob": {ID: 2, Name: "bob"}, "cy": {ID: 3, Name: "cy"}}
var grants = map[int64][]string{
	1: {"items.create", "items.update", "items.delete", "notes.view", "notes.create"},
	2: {"items.view"},
}

func (s *staff) Member(r *http.Request) (admin.Member, bool) {
	m, ok := members[r.Header.Get("X-User")]
	if ok && r.Header.Get("X-Impersonator") != "" {
		m.ImpersonatorID, m.Impersonator = 99, r.Header.Get("X-Impersonator")
	}
	return m, ok
}

func (s *staff) HasPermission(_ context.Context, m admin.Member, permission string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[permission]++
	if s.fail {
		return false, errors.New("permission store unavailable")
	}
	return slices.Contains(grants[m.ID], permission), nil
}

type note struct {
	ID   int64
	Body string
}

type canonicalStaff struct{}

func (canonicalStaff) Member(*http.Request) (admin.Member, bool) {
	return admin.Member{ID: 42, Name: "canonical"}, true
}
func (canonicalStaff) HasPermission(_ context.Context, _ admin.Member, permission string) (bool, error) {
	return permission == "catalog_note.view", nil
}

func TestSiteCanonicalPermissionModel(t *testing.T) {
	f := postgres.New(t)
	seed(t, f.DB)
	if err := f.DB.Exec(`CREATE TABLE admin_notes(id bigserial PRIMARY KEY, body text NOT NULL); INSERT INTO admin_notes(body) VALUES ('first')`).Error; err != nil {
		t.Fatal(err)
	}
	site, err := admin.NewSite(admin.SiteConfig{DB: f.DB, Staff: canonicalStaff{}, CSRFToken: func(context.Context) string { return "token" }, Middleware: []cicadel.Middleware{func(next http.Handler) http.Handler { return next }}})
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Register(site, admin.Config[note]{Slug: "notes", PermissionModel: "catalog_note", Fields: []admin.Field{{Name: "Body", Required: true}}, Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }}); err != nil {
		t.Fatal(err)
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App()})
	if err := (management.Manager{App: app, DB: f.DB}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	r := httptest.NewRequest("GET", "http://testserver/admin/notes/", nil)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("canonical permission list = %d: %s", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("GET", "http://testserver/admin/notes/1", nil)
	w = httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("object without host policy = %d", w.Code)
	}
}

func (note) TableName() string { return "admin_notes" }

type siteHarness struct {
	*harness
	site   *admin.Site
	staff  *staff
	app    *cicadel.Application
	record func(*http.Request, *gorm.DB, admin.Change) error
}

// newSite installs a site with items (narrowed by the list test's object
// policy) and notes in a real application, after migrating admin_log.
func newSite(t *testing.T, middleware ...cicadel.Middleware) *siteHarness {
	t.Helper()
	db := postgres.New(t).DB
	seed(t, db)
	if err := db.Exec(`CREATE TABLE admin_notes(id bigserial PRIMARY KEY, body text NOT NULL); INSERT INTO admin_notes(body) VALUES ('first')`).Error; err != nil {
		t.Fatal(err)
	}
	h := &siteHarness{staff: &staff{}}
	if middleware == nil {
		middleware = []cicadel.Middleware{func(next http.Handler) http.Handler { return next }}
	}
	site, err := admin.NewSite(admin.SiteConfig{DB: db, Staff: h.staff, CSRFToken: func(context.Context) string { return "token" }, Title: "Back office", Middleware: middleware})
	if err != nil {
		t.Fatal(err)
	}
	c := config(nil)
	c.DB, c.CSRFToken = nil, nil
	c.Title = "Items"
	c.Seed = func(*http.Request) item { return item{OwnerID: 1} }
	c.Record = func(r *http.Request, tx *gorm.DB, change admin.Change) error {
		if h.record != nil {
			return h.record(r, tx, change)
		}
		return nil
	}
	if err := admin.Register(site, c); err != nil {
		t.Fatal(err)
	}
	if err := admin.Register(site, admin.Config[note]{Slug: "notes", Fields: []admin.Field{{Name: "Body", Required: true}}, Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }}); err != nil {
		t.Fatal(err)
	}
	app := apptest.New(t, apptest.Settings(), []cicadel.App{site.App()})
	if err := (management.Manager{App: app, DB: db}).Run(t.Context(), []string{"migrate"}); err != nil {
		t.Fatal(err)
	}
	h.site, h.app = site, app
	h.harness = &harness{t: t, db: db, router: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host, r.URL.Scheme, r.URL.Host = "testserver", "https", "testserver"
		app.ServeHTTP(w, r)
	})}
	return h
}

func as(user string) http.Header { return http.Header{"X-User": {user}} }

func (h *siteHarness) entries(q admin.LogQuery) []admin.Entry {
	h.t.Helper()
	entries, err := h.site.Log().Entries(h.t.Context(), h.db, q)
	if err != nil {
		h.t.Fatal(err)
	}
	return entries
}

func TestSiteStaffAccessAndIndex(t *testing.T) {
	h := newSite(t)
	for _, path := range []string{"/admin/", "/admin/log/", "/admin/items/", "/admin/items/1", "/admin/items/1/history", "/admin/notes/"} {
		h.send("GET", path, nil, nil, 403)
		h.send("GET", path, nil, as("mallory"), 403)
	}
	body := h.send("GET", "/admin/", nil, as("ada"), 200).Body.String()
	if !strings.Contains(body, "<h1>Back office</h1>") || !strings.Contains(body, `<a href="/admin/items/">Items</a>`) || !strings.Contains(body, `<a href="/admin/notes/">notes</a>`) {
		t.Fatalf("index: %s", body)
	}
	// bob may only view items: notes are not offered and stay forbidden.
	body = h.send("GET", "/admin/", nil, as("bob"), 200).Body.String()
	if !strings.Contains(body, "/admin/items/") || strings.Contains(body, "/admin/notes/") {
		t.Fatalf("bob index: %s", body)
	}
	h.send("GET", "/admin/notes/", nil, as("bob"), 403)
	// cy is staff without permissions.
	body = h.send("GET", "/admin/", nil, as("cy"), 200).Body.String()
	if !strings.Contains(body, "You do not have permission to manage any models.") {
		t.Fatalf("cy index: %s", body)
	}
	h.send("GET", "/admin/items/", nil, as("cy"), 403)

	// View permission lists and shows history but cannot open the edit form,
	// create, or run actions; update grants viewing.
	list := h.send("GET", "/admin/items/", nil, as("bob"), 200).Body.String()
	if strings.Contains(list, `name="action"`) || !strings.Contains(list, `<a href="/admin/">Administration</a>`) {
		t.Fatalf("bob list: %s", list)
	}
	one := h.id("Item 01")
	h.send("GET", "/admin/items/"+one, nil, as("bob"), 403)
	h.send("GET", "/admin/items/"+one+"/history", nil, as("bob"), 200)
	h.send("POST", "/admin/items/new", url.Values{"Name": {"Nope"}, "Rank": {"1"}}, as("bob"), 403)
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {one}}, as("bob"), 403)
	edit := h.send("GET", "/admin/items/"+one, nil, as("ada"), 200).Body.String()
	if !strings.Contains(edit, `<a href="/admin/items/`+one+`/history">History</a>`) || !strings.Contains(edit, "<h1>Items</h1>") {
		t.Fatalf("edit page: %s", edit)
	}
	// The object policy still narrows staff permissions: Locked is never deleted.
	h.send("POST", "/admin/items/"+h.id("Locked")+"/delete", nil, as("ada"), 403)
	// Rows outside Scope have no history page.
	var foreign item
	h.db.Where("name = ?", "Item foreign").First(&foreign)
	h.send("GET", "/admin/items/"+strconv.FormatInt(foreign.ID, 10)+"/history", nil, as("ada"), 404)
	h.send("GET", "/admin/items/abc/history", nil, as("ada"), 404)
	h.send("GET", "/admin/log/?before=x", nil, as("ada"), 400)
	h.send("GET", "/admin/log/?before=1&before=2", nil, as("ada"), 400)
}

func TestSiteLogsEveryChange(t *testing.T) {
	h := newSite(t)
	h.send("POST", "/admin/items/new", url.Values{"Name": {"Fresh <b>"}, "Rank": {"7"}, "Note": {"n"}}, as("ada"), 303)
	fresh := h.id("Fresh <b>")
	h.send("POST", "/admin/items/"+fresh, url.Values{"Name": {"Renamed"}, "Rank": {"7"}, "Note": {"n"}}, http.Header{"X-User": {"ada"}, "X-Impersonator": {"root"}}, 303)
	one, two := h.id("Item 01"), h.id("Item 02")
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {two, one}}, as("ada"), 303)
	h.send("POST", "/admin/items/"+fresh+"/delete", nil, as("ada"), 303)

	got := h.entries(admin.LogQuery{})
	type summary struct {
		Actor, Impersonator, Action, Bulk, Label, Fields string
		Key                                              string
	}
	var sums []summary
	for _, e := range got {
		fields := "<nil>"
		if e.Fields != nil {
			fields = strings.Join(e.Fields, ",")
		}
		sums = append(sums, summary{e.Actor.Name, e.Actor.Impersonator, string(e.Action), e.BulkAction, e.Label, fields, strconv.FormatInt(e.Key, 10)})
		if e.Slug != "items" || e.Time.IsZero() {
			t.Fatalf("entry %+v", e)
		}
	}
	want := []summary{
		{"ada", "", "delete", "", "Renamed", "<nil>", fresh},
		{"ada", "", "delete", "delete", "Item 02", "<nil>", two},
		{"ada", "", "delete", "delete", "Item 01", "<nil>", one},
		{"ada", "root", "update", "", "Renamed", "Name", fresh},
		{"ada", "", "create", "", "Fresh <b>", "Name,Rank,Note", fresh},
	}
	if !slices.Equal(sums, want) {
		t.Fatalf("log\n got %+v\nwant %+v", sums, want)
	}
	if got[3].Actor.ImpersonatorID != 99 {
		t.Fatalf("impersonator id %+v", got[3].Actor)
	}

	// The site log shows entries of models the member may list, escaped.
	body := h.send("GET", "/admin/log/", nil, as("bob"), 200).Body.String()
	if !strings.Contains(body, "Fresh &lt;b&gt;") || strings.Contains(body, "Fresh <b>") || !strings.Contains(body, "ada (by root)") || !strings.Contains(body, "delete (delete)") {
		t.Fatalf("site log: %s", body)
	}
	// Deleted objects are not linked; the created-then-deleted row is gone.
	if strings.Contains(body, `href="/admin/items/`+one+`"`) {
		t.Fatalf("deleted object linked: %s", body)
	}
	if body := h.send("GET", "/admin/log/", nil, as("cy"), 200).Body.String(); !strings.Contains(body, "No changes have been recorded.") {
		t.Fatalf("cy sees entries: %s", body)
	}
	index := h.send("GET", "/admin/", nil, as("ada"), 200).Body.String()
	if !strings.Contains(index, "Deleted Items:") || !strings.Contains(index, "Fresh &lt;b&gt;") {
		t.Fatalf("recent actions: %s", index)
	}
	if index := h.send("GET", "/admin/", nil, as("bob"), 200).Body.String(); !strings.Contains(index, "None yet.") {
		t.Fatalf("bob recent: %s", index)
	}

	// History lists one object's entries.
	h.send("POST", "/admin/items/new", url.Values{"Name": {"Kept"}, "Rank": {"1"}}, as("ada"), 303)
	kept := h.id("Kept")
	h.send("POST", "/admin/items/"+kept, url.Values{"Name": {"Kept"}, "Rank": {"2"}}, as("ada"), 303)
	history := h.send("GET", "/admin/items/"+kept+"/history", nil, as("bob"), 200).Body.String()
	if strings.Count(history, "<tr>") != 3 || !strings.Contains(history, "<td>Changed</td>") || !strings.Contains(history, "<td>Rank</td>") || strings.Contains(history, "Renamed") {
		t.Fatalf("history: %s", history)
	}
}

func TestSiteRecordFailureRollsBackLog(t *testing.T) {
	h := newSite(t)
	h.record = func(*http.Request, *gorm.DB, admin.Change) error { return errors.New("mirror unavailable") }
	h.send("POST", "/admin/items/new", url.Values{"Name": {"Fresh"}, "Rank": {"7"}}, as("ada"), 500)
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {h.id("Item 01")}}, as("ada"), 500)
	if h.count("name IN ?", []string{"Fresh", "Item 01"}) != 1 || len(h.entries(admin.LogQuery{})) != 0 {
		t.Fatal("a failed Record kept the change or its log entry")
	}
	// The site log refuses changes without an actor, even under a permissive policy.
	var log admin.Log
	if err := log.Record(httptest.NewRequest("GET", "/", nil), h.db, admin.Change{Slug: "items", Action: admin.Create, Key: 1}); err == nil {
		t.Fatal("log without Actor recorded a change")
	}
	log.Actor = func(*http.Request) (admin.Member, bool) { return admin.Member{}, false }
	if err := log.Record(httptest.NewRequest("GET", "/", nil), h.db, admin.Change{Slug: "items", Action: admin.Create, Key: 1}); err == nil {
		t.Fatal("log recorded a change without an actor")
	}
}

func TestSitePermissionsAreCachedPerRequestAndFailClosed(t *testing.T) {
	h := newSite(t)
	h.send("GET", "/admin/items/", nil, as("ada"), 200)
	h.staff.mu.Lock()
	calls := h.staff.calls
	h.staff.calls = nil
	h.staff.mu.Unlock()
	// Ten rows checked for View, each permission asked once.
	for permission, n := range calls {
		if n != 1 {
			t.Fatalf("%s asked %d times: %v", permission, n, calls)
		}
	}
	h.send("GET", "/admin/items/", nil, as("ada"), 200)
	if h.staff.calls["items.view"] != 1 {
		t.Fatalf("cache leaked across requests: %v", h.staff.calls)
	}
	h.staff.fail = true
	h.send("GET", "/admin/items/", nil, as("ada"), 403)
	h.send("POST", "/admin/items/new", url.Values{"Name": {"Fresh"}, "Rank": {"7"}}, as("ada"), 403)
	if h.count("name = ?", "Fresh") != 0 {
		t.Fatal("permission error allowed a change")
	}
}

func TestLogKeysetPages(t *testing.T) {
	h := newSite(t)
	for i := 0; i < admin.LogPerPage+5; i++ {
		h.send("POST", "/admin/notes/new", url.Values{"Body": {"n" + strconv.Itoa(i)}}, as("ada"), 303)
	}
	first := h.entries(admin.LogQuery{Slugs: []string{"notes"}})
	if len(first) != admin.LogPerPage || first[0].Label != "n54" {
		t.Fatalf("first page: %d %q", len(first), first[0].Label)
	}
	second := h.entries(admin.LogQuery{Slugs: []string{"notes"}, Before: first[len(first)-1].ID})
	if len(second) != 5 || second[4].Label != "n0" {
		t.Fatalf("second page: %+v", second)
	}
	if got := h.entries(admin.LogQuery{Slugs: []string{}}); len(got) != 0 {
		t.Fatal("empty slug list selected entries")
	}
	if got := h.entries(admin.LogQuery{ActorID: 2}); len(got) != 0 {
		t.Fatal("actor filter")
	}
	if _, err := h.site.Log().Entries(t.Context(), h.db, admin.LogQuery{Limit: admin.MaxLogLimit + 1}); err == nil {
		t.Fatal("unbounded limit accepted")
	}
	body := h.send("GET", "/admin/log/", nil, as("ada"), 200).Body.String()
	older := "/admin/log/?before=" + strconv.FormatInt(first[len(first)-1].ID, 10)
	if !strings.Contains(body, `href="?before=`+strconv.FormatInt(first[len(first)-1].ID, 10)+`"`) {
		t.Fatalf("no older link: %s", body)
	}
	if body := h.send("GET", older, nil, as("ada"), 200).Body.String(); strings.Count(body, "<tr>") != 6 || strings.Contains(body, "Older entries") {
		t.Fatalf("older page: %s", body)
	}
}

func TestSiteRegistrationAndChecks(t *testing.T) {
	db := postgres.New(t).DB
	if _, err := admin.NewSite(admin.SiteConfig{DB: db, CSRFToken: func(context.Context) string { return "" }}); err == nil {
		t.Fatal("site without Staff")
	}
	site, err := admin.NewSite(admin.SiteConfig{DB: db, Staff: &staff{}, CSRFToken: func(context.Context) string { return "" }})
	if err != nil {
		t.Fatal(err)
	}
	notes := admin.Config[note]{Slug: "notes", Fields: []admin.Field{{Name: "Body"}}, Scope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db }}
	reserved := notes
	reserved.Slug = "log"
	if err := admin.Register(site, reserved); err == nil {
		t.Fatal("reserved slug registered")
	}
	invalid := notes
	invalid.Fields = []admin.Field{{Name: "Missing"}}
	if err := admin.Register(site, invalid); err == nil || len(site.Models()) != 0 {
		t.Fatal("invalid config registered")
	}
	app, err := cicadel.New(apptest.Settings(), []cicadel.App{site.App()})
	if err != nil {
		t.Fatal(err)
	}
	messages, err := app.SystemChecks(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range messages {
		ids = append(ids, m.ID)
	}
	if !slices.Contains(ids, "admin:site:no_models") || !slices.Contains(ids, "admin:site:no_middleware") {
		t.Fatalf("checks %v", ids)
	}
	if err := admin.Register(site, notes); err == nil {
		t.Fatal("registered after the site was installed")
	}

	site, _ = admin.NewSite(admin.SiteConfig{DB: db, Staff: &staff{}, CSRFToken: func(context.Context) string { return "" }, Middleware: []cicadel.Middleware{func(h http.Handler) http.Handler { return h }}})
	if err := admin.Register(site, notes); err != nil {
		t.Fatal(err)
	}
	if err := admin.Register(site, notes); err == nil {
		t.Fatal("duplicate slug registered")
	}
	app, err = cicadel.New(apptest.Settings(), []cicadel.App{site.App()})
	if err != nil {
		t.Fatal(err)
	}
	if messages, _ := app.SystemChecks(t.Context(), false); len(messages) != 0 {
		t.Fatalf("configured site reported %+v", messages)
	}
	if d := admin.Descriptor(); d.Name != "admin" || d.Migrations == nil || d.Manifest == nil || d.MigrationDirectory != "" || len(d.Models) != 0 {
		t.Fatalf("descriptor %+v", d)
	}
}
