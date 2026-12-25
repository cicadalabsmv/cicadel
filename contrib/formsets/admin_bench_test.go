package formsets

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/gorm"
)

type inlineItem struct {
	ID, ParentID, Revision int64
	Title                  string
	Note                   *string
	Qty                    int
	Price                  float64
	Active                 bool
}

func (inlineItem) TableName() string { return "formset_inline_items" }

func inlineConfig() AdminConfig[parent, inlineItem] {
	return AdminConfig[parent, inlineItem]{
		ForeignKey: "ParentID", Extra: 1,
		ParentScope: func(_ *http.Request, db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 10) },
		Set: Config[inlineItem]{
			AllowDelete: true,
			Model: model.Config[inlineItem]{
				VersionField: "Revision",
				Fields: []model.Field{
					{Name: "Title", Required: true}, {Name: "Note", Input: "description"},
					{Name: "Qty"}, {Name: "Price"}, {Name: "Active"},
				},
			},
		},
	}
}

func inlineFixture(t testing.TB, n int) *gorm.DB {
	t.Helper()
	db := testDB(t, true)
	if err := db.Exec(`CREATE TABLE formset_inline_items (
		id bigint PRIMARY KEY, parent_id bigint, revision bigint, title text,
		note text, qty int, price double precision, active boolean)`).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP TABLE formset_inline_items") })
	if err := db.Exec(`INSERT INTO formset_inline_items
		SELECT i, 1, 3, 'item ' || i, CASE WHEN i % 2 = 0 THEN 'note' END,
		i, 19.99, i % 2 = 1 FROM generate_series(1, ?) i`, n).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func inlineInput(n int) url.Values {
	rows := make([]url.Values, n)
	for i := range rows {
		id := strconv.Itoa(i + 1)
		rows[i] = url.Values{"id": {id}, "_version": {"3"}, "title": {"item " + id},
			"qty": {id}, "price": {"19.99"}}
		if i%2 == 0 {
			rows[i].Set("active", "true")
		} else {
			rows[i].Set("description", "note")
		}
	}
	return input(rows...)
}

func BenchmarkAdminInlineRender(b *testing.B) {
	for _, n := range []int{10, 50, 100} {
		b.Run(fmt.Sprintf("%d", n), func(b *testing.B) {
			db := inlineFixture(b, n)
			inline := AdminInline(inlineConfig())
			benchmarkRender(b, "GET", inline, db, nil, nil)
			values := inlineInput(n)
			values.Set("rows-0-qty", "invalid")
			benchmarkRender(b, "FailedPOST", inline, db, values, rowError(0, "qty", "Enter a valid value."))
		})
	}
}

func benchmarkRender(b *testing.B, name string, inline admin.Inline[parent], db *gorm.DB, values url.Values, saveErr error) {
	b.Run(name, func(b *testing.B) {
		method := http.MethodGet
		if values != nil {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, "/", nil)
		p := &parent{ID: 1}
		for b.Loop() {
			content, err := inline.Render(r, db, p, values, saveErr)
			if err != nil {
				b.Fatal(err)
			}
			if err := content.Render(r.Context(), io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// Exercise binding and validation in the parent's transaction, stopping before
// writes so that database update latency doesn't hide setup costs.
func BenchmarkAdminInlineSave(b *testing.B) {
	for _, n := range []int{10, 50, 100} {
		b.Run(fmt.Sprintf("%d/Invalid", n), func(b *testing.B) {
			db := inlineFixture(b, n)
			tx := db.Begin()
			if tx.Error != nil {
				b.Fatal(tx.Error)
			}
			defer tx.Rollback()
			inline := AdminInline(inlineConfig())
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			p := &parent{ID: 1}
			values := inlineInput(n)
			values.Set("rows-0-qty", "invalid")
			for b.Loop() {
				validation, ok := inline.Save(r, tx, p, values).(*Errors)
				if !ok || validation.Rows[0]["qty"] == "" {
					b.Fatal("expected quantity error")
				}
			}
		})
	}
}
