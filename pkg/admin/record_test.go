package admin_test

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/urls"
	"gorm.io/gorm"
)

type changeRow struct {
	ID         int64
	Actor      string
	Slug       string
	Action     string
	BulkAction string
	Key        int64
	Fields     string
}

func (changeRow) TableName() string { return "admin_changes" }

// TestRecordChanges checks that every admin change reaches Config.Record in its
// own transaction: a failing record rolls the change back, and failed saves
// record nothing.
func TestRecordChanges(t *testing.T) {
	h := newHarness(t)
	if err := h.db.Exec(`CREATE TABLE admin_changes(id bigserial PRIMARY KEY, actor text NOT NULL, slug text NOT NULL, action text NOT NULL, bulk_action text NOT NULL, key bigint NOT NULL, fields text NOT NULL)`).Error; err != nil {
		t.Fatal(err)
	}
	c := config(h.db)
	c.Seed = func(*http.Request) item { return item{OwnerID: 1} }
	c.Record = func(r *http.Request, tx *gorm.DB, change admin.Change) error {
		row := changeRow{Actor: r.Header.Get("X-User"), Slug: change.Slug, Action: string(change.Action), BulkAction: change.BulkAction, Key: change.Key, Fields: strings.Join(change.Fields, ",")}
		if change.Fields == nil {
			row.Fields = "<nil>"
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if r.Header.Get("X-Fail") != "" {
			return errors.New("audit store unavailable")
		}
		return nil
	}
	routes, err := admin.Routes(c)
	if err != nil {
		t.Fatal(err)
	}
	if h.router, err = urls.New(routes...); err != nil {
		t.Fatal(err)
	}
	ada := http.Header{"X-User": {"ada"}}
	failing := http.Header{"X-User": {"ada"}, "X-Fail": {"1"}}
	changes := func() []changeRow {
		t.Helper()
		var rows []changeRow
		if err := h.db.Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			rows[i].ID = 0
		}
		return rows
	}
	form := func(name, rank, note string) url.Values {
		return url.Values{"Name": {name}, "Rank": {rank}, "Note": {note}}
	}

	h.send("POST", "/admin/items/new", form("Fresh", "7", "n"), failing, 500)
	if h.count("name = ?", "Fresh") != 0 || len(changes()) != 0 {
		t.Fatal("failed record kept the created row")
	}
	h.send("POST", "/admin/items/new", form("", "7", ""), ada, 422)
	h.send("POST", "/admin/items/new", form("Fresh", "7", "n"), ada, 303)
	fresh := h.id("Fresh")

	h.send("POST", "/admin/items/"+fresh, form("Renamed", "7", "n"), failing, 500)
	if h.count("name = ?", "Fresh") != 1 {
		t.Fatal("failed record kept the update")
	}
	h.send("POST", "/admin/items/"+fresh, form("Renamed", "7", "n"), ada, 303)
	h.send("POST", "/admin/items/"+fresh, form("Renamed", "7", "n"), ada, 303)
	h.send("POST", "/admin/items/"+fresh+"/delete", nil, failing, 500)
	if h.count("name = ?", "Renamed") != 1 {
		t.Fatal("failed record kept the delete")
	}
	h.send("POST", "/admin/items/"+fresh+"/delete", nil, ada, 303)

	one, two := h.id("Item 01"), h.id("Item 02")
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {two, one}}, failing, 500)
	if h.count("name IN ?", []string{"Item 01", "Item 02"}) != 2 {
		t.Fatal("failed record kept the bulk delete")
	}
	h.send("POST", "/admin/items/actions", url.Values{"action": {"delete"}, "_selected": {two, one}}, ada, 303)

	key := func(s string) int64 {
		var n int64
		for _, r := range s {
			n = n*10 + int64(r-'0')
		}
		return n
	}
	want := []changeRow{
		{Actor: "ada", Slug: "items", Action: "create", Key: key(fresh), Fields: "Name,Rank,Note"},
		{Actor: "ada", Slug: "items", Action: "update", Key: key(fresh), Fields: "Name"},
		{Actor: "ada", Slug: "items", Action: "update", Key: key(fresh), Fields: ""},
		{Actor: "ada", Slug: "items", Action: "delete", Key: key(fresh), Fields: "<nil>"},
		{Actor: "ada", Slug: "items", Action: "delete", BulkAction: "delete", Key: key(one), Fields: "<nil>"},
		{Actor: "ada", Slug: "items", Action: "delete", BulkAction: "delete", Key: key(two), Fields: "<nil>"},
	}
	if got := changes(); !slices.Equal(got, want) {
		t.Fatalf("changes\n got %+v\nwant %+v", got, want)
	}
}
