package formsets

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/admin"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func renderInline(t *testing.T, inline admin.Inline[parent], db *gorm.DB, values url.Values, saveErr error) string {
	t.Helper()
	method := http.MethodGet
	if values != nil {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, "/", nil)
	content, err := inline.Render(r, db, &parent{ID: 1}, values, saveErr)
	if err != nil {
		t.Fatal(err)
	}
	var html strings.Builder
	if err := content.Render(r.Context(), &html); err != nil {
		t.Fatal(err)
	}
	return html.String()
}

func TestAdminInlineRender(t *testing.T) {
	db := inlineFixture(t, 2)
	c := inlineConfig()
	c.Set.MaxForms, c.Extra = 3, 5
	parses := 0
	c.Set.Model.Fields[0].Parse = func(raw string) (any, error) {
		parses++
		return raw, nil
	}
	inline := AdminInline(c)
	got := renderInline(t, inline, db, nil, nil)
	if parses != 0 {
		t.Fatal("GET parsed stored rows")
	}
	values := inlineInput(2)
	values.Set("rows-TOTAL_FORMS", "3")
	want := renderInline(t, inline, db, values, nil)
	if parses != 2 || got != want {
		t.Fatalf("GET and equivalent POST differ or wrong parse count (%d)\nGET %s\nPOST %s", parses, got, want)
	}
	for _, part := range []string{`name="rows-TOTAL_FORMS" value="3"`, `name="rows-0-_version" value="3"`, `name="rows-2-title" type="text" aria-`, `value="note"`, `value="on" checked`} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %s in %s", part, got)
		}
	}

	values.Set("rows-0-title", "<changed>")
	values.Set("rows-1-DELETE", "on")
	saved := rowError(0, "title", "saved field error")
	saved.row(1, "", "lower priority")
	saved.row(1, "DELETE", "saved row error")
	saved.General = []string{"saved collection error"}
	got = renderInline(t, inline, db, values, fmt.Errorf("wrapped: %w", saved))
	for _, part := range []string{"&lt;changed&gt;", "saved field error", "saved row error", "saved collection error"} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %s in %s", part, got)
		}
	}
	if parses != 2 || strings.Contains(got, "lower priority") {
		t.Fatalf("revalidated saved errors or changed error priority: %d parses, %s", parses, got)
	}
	values.Set("rows-TOTAL_FORMS", "999999999")
	if html := renderInline(t, inline, db, values, saved); !strings.Contains(html, `name="rows-TOTAL_FORMS" value="0"`) {
		t.Fatal(html)
	}
}

func TestAdminInlineConcurrentSchemas(t *testing.T) {
	inline := AdminInline(inlineConfig())
	a, b := testDB(t, false), testDB(t, false)
	b.NamingStrategy = schema.NamingStrategy{NoLowerCase: true}
	for i := range 12 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			db, name := a, "title"
			if i%2 != 0 {
				db, name = b, "Title"
			}
			value := fmt.Sprintf("value-%d", i)
			values := input(url.Values{name: {value}})
			got := renderInline(t, inline, db.WithContext(t.Context()), values, nil)
			if !strings.Contains(got, `name="rows-0-`+name+`"`) || !strings.Contains(got, `value="`+value+`"`) {
				t.Fatal(got)
			}
		})
	}
}

func TestAdminInlineTransactionFirst(t *testing.T) {
	db := inlineFixture(t, 1)
	c := inlineConfig()
	c.ParentScope = func(r *http.Request, db *gorm.DB) *gorm.DB {
		return db.Where("owner_id = ?", r.Header.Get("Owner"))
	}
	inline := AdminInline(c)
	values := inlineInput(1)
	values.Set("rows-0-title", "updated")
	rollback := errors.New("rollback")
	save := func(owner string, result error) error {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Owner", owner)
		return database.Atomic(t.Context(), db, func(tx *gorm.DB) error {
			if err := inline.Save(r, tx, &parent{ID: 1}, values); err != nil {
				return err
			}
			return result
		})
	}
	if err := save("10", rollback); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := save("20", nil); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("wrong scope for second transaction: %v", err)
	}
	if err := save("10", nil); err != nil {
		t.Fatal(err)
	}
	if got := renderInline(t, inline, db, nil, nil); !strings.Contains(got, `value="updated"`) || !strings.Contains(got, `name="rows-0-_version" value="4"`) {
		t.Fatal(got)
	}
}
