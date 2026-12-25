package formsets

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type statementLog struct {
	logger.Interface
	sql []string
}

func (l *statementLog) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	l.sql = append(l.sql, sql)
}

func (l *statementLog) assertCounts(t *testing.T, updates, inserts, deletes int) {
	t.Helper()
	got := map[string]int{}
	for _, sql := range l.sql {
		if strings.Contains(sql, "SAVEPOINT") {
			t.Fatalf("unexpected savepoint: %s", sql)
		}
		kind := strings.Fields(sql)[0]
		switch {
		case strings.Contains(sql, "FOR UPDATE"):
			kind = "lock"
		case strings.HasPrefix(sql, "SELECT count("):
			kind = "count"
		}
		got[kind]++
	}
	want := map[string]int{"lock": 2, "count": 2, "SELECT": 1, "UPDATE": updates, "INSERT": inserts, "DELETE": deletes}
	for kind, n := range want {
		if n == 0 {
			delete(want, kind)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SQL counts %v, want %v\n%s", got, want, strings.Join(l.sql, "\n"))
	}
	l.sql = nil
}

func TestPostgresFormsetSaveStatements(t *testing.T) {
	db := testDB(t, true)
	if err := db.Exec(`INSERT INTO formset_items(parent_id,title,count)
		SELECT 1, 'original-' || i, 1 FROM generate_series(4,101) i`).Error; err != nil {
		t.Fatal(err)
	}
	log := &statementLog{Interface: db.Logger}
	c := config()
	c.MaxForms, c.MaxItems = 100, 100
	c.Model.VersionField = "Count"
	c.Model.Fields = c.Model.Fields[:1]
	var parses, checks, hooks int
	c.Model.Fields[0].Parse = func(raw string) (any, error) {
		parses++
		return raw, nil
	}
	c.Model.Fields[0].Check = func(context.Context, *gorm.DB, any) error { checks++; return nil }
	c.Model.AfterSave = func(context.Context, *gorm.DB, *item) error { hooks++; return nil }
	set := mustSet(t, db.Session(&gorm.Session{Logger: log}), c)
	var rows []url.Values
	for i := 101; i > 0; i-- {
		if i == 3 { // belongs to the other parent
			continue
		}
		id := strconv.Itoa(i)
		version := "1"
		if i == 2 {
			version = "2"
		}
		rows = append(rows, url.Values{"id": {id}, "title": {"edited-" + id}, "_version": {version}})
	}
	bound := set.Bind(input(rows...))
	if bound.Errors() != nil || parses != 100 || checks != 0 || hooks != 0 {
		t.Fatalf("bind: parses=%d checks=%d hooks=%d", parses, checks, hooks)
	}
	result, err := bound.Save(t.Context(), collection(1))
	if err != nil {
		t.Fatal(err)
	}
	log.assertCounts(t, 100, 0, 0)
	if len(result.Saved) != 100 || result.Saved[0].ID != 101 || result.Saved[99].ID != 1 || result.Saved[98].Count != 3 {
		t.Fatalf("unexpected order or revisions: %+v", result.Saved)
	}
	if parses != 100 || checks != 100 || hooks != 100 {
		t.Fatalf("save: parses=%d checks=%d hooks=%d", parses, checks, hooks)
	}

	result, err = set.Bind(input(
		url.Values{"id": {"2"}, "DELETE": {"on"}, "_version": {"3"}},
		url.Values{"title": {"edited-2"}},
		url.Values{"id": {"1"}, "DELETE": {"on"}, "_version": {"2"}},
		url.Values{"title": {"edited-1"}},
	)).Save(t.Context(), collection(1))
	if err != nil {
		t.Fatal(err)
	}
	log.assertCounts(t, 0, 2, 1)
	if !reflect.DeepEqual(result.Deleted, []uint64{2, 1}) || len(result.Saved) != 2 || parses != 102 || checks != 102 || hooks != 102 {
		t.Fatalf("mixed save: %+v parses=%d checks=%d hooks=%d", result, parses, checks, hooks)
	}
}

func TestPostgresVersionPreflight(t *testing.T) {
	db := testDB(t, true)
	c := config()
	c.Model.VersionField = "Count"
	c.Model.Fields = c.Model.Fields[:1]
	c.BeforeDelete = func(context.Context, *gorm.DB, *item) error {
		t.Fatal("delete hook ran before checking all revisions")
		return nil
	}
	set := mustSet(t, db, c)
	_, err := set.Bind(input(
		url.Values{"id": {"1"}, "DELETE": {"on"}, "_version": {"1"}},
		url.Values{"id": {"2"}, "title": {"changed"}, "_version": {"1"}},
	)).Save(t.Context(), collection(1))
	var invalid *Errors
	if !errors.Is(err, model.ErrConflict) || !errors.As(err, &invalid) || invalid.Rows[1]["_version"] == "" {
		t.Fatalf("expected a row 1 conflict, got %#v", err)
	}
}

type hookedItem item

func (hookedItem) TableName() string { return "formset_items" }
func (i *hookedItem) BeforeDelete(tx *gorm.DB) error {
	return tx.Exec("INSERT INTO formset_audits VALUES (?)", i.ID).Error
}

func TestPostgresBatchDeleteGuards(t *testing.T) {
	values := input(url.Values{"id": {"2"}, "DELETE": {"on"}}, url.Values{"id": {"1"}, "DELETE": {"on"}})
	t.Run("formset hooks", func(t *testing.T) {
		db := testDB(t, true)
		c := config()
		var ids []int64
		c.AfterDelete = func(_ context.Context, _ *gorm.DB, row *item) error {
			ids = append(ids, row.ID)
			return nil
		}
		if _, err := mustSet(t, db, c).Bind(values).Save(t.Context(), collection(1)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ids, []int64{2, 1}) {
			t.Fatalf("delete hooks saw %v", ids)
		}
	})
	t.Run("GORM hooks", func(t *testing.T) {
		db := testDB(t, true)
		set, err := New(db, Config[hookedItem]{AllowDelete: true, Model: model.Config[hookedItem]{Fields: config().Model.Fields}})
		if err != nil {
			t.Fatal(err)
		}
		scope := Inline[parent, hookedItem](int64(1), "ParentID", func(db *gorm.DB) *gorm.DB { return db })
		if _, err := set.Bind(values).Save(t.Context(), scope); err != nil {
			t.Fatal(err)
		}
		var ids []int64
		if err := db.Table("formset_audits").Order("item_id").Pluck("item_id", &ids).Error; err != nil || !reflect.DeepEqual(ids, []int64{1, 2}) {
			t.Fatalf("delete hooks saw %v: %v", ids, err)
		}
	})
	t.Run("short delete rolls back", func(t *testing.T) {
		db := testDB(t, true)
		if err := db.Exec(`CREATE FUNCTION pg_temp.skip_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
			CREATE TRIGGER skip_delete BEFORE DELETE ON formset_items FOR EACH ROW WHEN (OLD.id = 1)
			EXECUTE FUNCTION pg_temp.skip_delete()`).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := mustSet(t, db, config()).Bind(values).Save(t.Context(), collection(1)); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("short batch: %v", err)
		}
		var n int64
		if err := db.Model(&item{}).Where("parent_id = 1").Count(&n).Error; err != nil || n != 2 {
			t.Fatalf("remaining rows=%d: %v", n, err)
		}
	})
}

type pointerItem struct {
	ID, ParentID int64
	Title        *string
	Count        int
}

func (pointerItem) TableName() string { return "formset_items" }

func TestPostgresRetryAfterHookMutation(t *testing.T) {
	db := testDB(t, true)
	stop := errors.New("retry")
	attempts := 0
	set, err := New(db, Config[pointerItem]{Model: model.Config[pointerItem]{
		Fields: []model.Field{{Name: "Title"}},
		BeforeSave: func(_ context.Context, _ *gorm.DB, row *pointerItem) error {
			attempts++
			if attempts == 1 {
				*row.Title = "mutated"
				return stop
			}
			return nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	scope := Inline[parent, pointerItem](int64(1), "ParentID", func(db *gorm.DB) *gorm.DB { return db })
	bound := set.Bind(input(url.Values{"id": {"1"}, "title": {"submitted"}}))
	if _, err := bound.Save(t.Context(), scope); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	result, err := bound.Save(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if got := *result.Saved[0].Title; got != "submitted" {
		t.Fatalf("retry saved %q", got)
	}
}
