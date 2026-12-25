package formsets

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"sync"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	model "github.com/cicadalabsmv/cicadel/pkg/forms/model"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type parent struct{ ID, OwnerID int64 }

func (parent) TableName() string { return "formset_parents" }

type item struct {
	ID, ParentID int64
	Title        string
	Count        int
}

func (item) TableName() string { return "formset_items" }
func config() Config[item] {
	return Config[item]{Model: model.Config[item]{Fields: []model.Field{{Name: "Title", Required: true}, {Name: "Count"}}}, AllowDelete: true, MaxForms: 5, MaxItems: 5}
}
func testDB(t testing.TB, live bool) *gorm.DB {
	t.Helper()
	dsn := "host=localhost user=unused dbname=unused"
	if live {
		dsn = os.Getenv("CICADEL_TEST_DATABASE_URL")
		if dsn == "" {
			t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
		}
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{DisableAutomaticPing: !live, TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	t.Cleanup(func() { pool.Close() })
	if live {
		if err := db.Exec(`DROP TABLE IF EXISTS formset_audits,formset_items,formset_parents;
 CREATE TABLE formset_parents(id bigint PRIMARY KEY,owner_id bigint NOT NULL);
 CREATE TABLE formset_items(id bigserial PRIMARY KEY,parent_id bigint NOT NULL REFERENCES formset_parents(id),title text NOT NULL, count bigint NOT NULL,UNIQUE(parent_id,title));
 CREATE TABLE formset_audits(item_id bigint NOT NULL);
 INSERT INTO formset_parents VALUES(1,10),(2,20);
 INSERT INTO formset_items(parent_id,title,count) VALUES(1,'one',1),(1,'two',2),(2,'other',3);`).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Exec("DROP TABLE IF EXISTS formset_audits,formset_items,formset_parents") })
	}
	return db
}
func mustSet(t testing.TB, db *gorm.DB, c Config[item]) *Set[item] {
	t.Helper()
	s, err := New[item](db, c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func input(rows ...url.Values) url.Values {
	v := url.Values{"rows-TOTAL_FORMS": {strconv.Itoa(len(rows))}}
	for i, r := range rows {
		for k, values := range r {
			v[fmt.Sprintf("rows-%d-%s", i, k)] = append([]string(nil), values...)
		}
	}
	return v
}
func collection(id int64) Collection[item] {
	return Inline[parent, item](id, "ParentID", func(db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", 10) })
}
func TestBinding(t *testing.T) {
	s := mustSet(t, testDB(t, false), config())
	for _, v := range []url.Values{
		{}, {"rows-TOTAL_FORMS": {"-1"}}, {"rows-TOTAL_FORMS": {"1000000000"}}, {"rows-TOTAL_FORMS": {"01"}}, {"rows-TOTAL_FORMS": {"0", "1"}},
		{"rows-TOTAL_FORMS": {"0"}, "rows-0-title": {"forged"}},
		input(url.Values{"id": {"1", "2"}, "title": {"x"}}), input(url.Values{"id": {"01"}, "title": {"x"}}),
		input(url.Values{"id": {"-1"}, "title": {"x"}}), input(url.Values{"id": {"1"}, "title": {"x"}}, url.Values{"id": {"1"}, "title": {"y"}}),
		input(url.Values{"title": {"x"}, "DELETE": {"maybe"}}), input(url.Values{"title": {"x"}, "DELETE": {"1", "0"}}),
		input(url.Values{"title": {"x"}, "count": {"bad"}}),
	} {
		if s.Bind(v).Errors() == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
	v := input(url.Values{"title": {"original"}})
	b := s.Bind(v)
	v.Set("rows-0-title", "changed")
	b.Values(0).Set("title", "changed again")
	if b.Errors() != nil || b.Values(0).Get("title") != "original" {
		t.Fatal("mutable snapshot")
	}
	if s.Bind(input(url.Values{"DELETE": {"on"}})).Errors() != nil {
		t.Fatal("deleted extra row validated required fields")
	}
	c := config()
	c.AllowDelete = false
	if mustSet(t, testDB(t, false), c).Bind(input(url.Values{"DELETE": {"on"}})).Errors() == nil {
		t.Fatal("deletion allowed")
	}
	for _, c := range []Config[item]{{}, {Model: config().Model, Prefix: "bad-prefix"}, {Model: config().Model, MaxForms: 1001}, {Model: config().Model, MinItems: 4, MaxItems: 3}} {
		if _, err := New[item](testDB(t, false), c); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}
func TestAtomicFormsetsParity(t *testing.T) {
	db := apptest.NewDatabase(t).DB
	identity := "bigserial PRIMARY KEY"
	if db.Dialector.Name() == "sqlite" {
		identity = "INTEGER PRIMARY KEY AUTOINCREMENT"
	}
	if err := db.Exec(`CREATE TABLE formset_parents(id bigint PRIMARY KEY,owner_id bigint NOT NULL);
 CREATE TABLE formset_items(id ` + identity + `,parent_id bigint NOT NULL REFERENCES formset_parents(id),title text NOT NULL,count bigint NOT NULL,UNIQUE(parent_id,title));
 CREATE TABLE formset_audits(item_id bigint NOT NULL);
 INSERT INTO formset_parents VALUES(1,10),(2,20);
 INSERT INTO formset_items(parent_id,title,count) VALUES(1,'one',1),(1,'two',2),(2,'other',3);`).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := mustSet(t, db, config())
	snapshot := func() []item {
		t.Helper()
		var rows []item
		if err := db.Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		return rows
	}
	assertUnchanged := func(before []item) {
		t.Helper()
		if after := snapshot(); !reflect.DeepEqual(before, after) {
			t.Fatalf("partial writes: before %+v after %+v", before, after)
		}
	}
	before := snapshot()
	t.Run("forged identity", func(t *testing.T) {
		for _, id := range []string{"3", "999"} {
			_, err := s.Bind(input(url.Values{"id": {"1"}, "title": {"changed"}}, url.Values{"id": {id}, "DELETE": {"on"}})).Save(ctx, collection(1))
			var ve *Errors
			if !errors.As(err, &ve) || ve.Rows[1]["id"] == "" {
				t.Fatalf("%v", err)
			}
			assertUnchanged(before)
		}
		if _, err := s.Bind(input(url.Values{"title": {"x"}})).Save(ctx, collection(2)); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("unauthorized parent: %v", err)
		}
	})
	t.Run("constraint rollback includes deletion", func(t *testing.T) {
		_, err := s.Bind(input(url.Values{"id": {"2"}, "DELETE": {"on"}}, url.Values{"title": {"one"}})).Save(ctx, collection(1))
		var ve *Errors
		if !errors.As(err, &ve) {
			t.Fatalf("%v", err)
		}
		assertUnchanged(before)
	})
	t.Run("hook rollback", func(t *testing.T) {
		c := config()
		stop := errors.New("stop")
		c.AfterDelete = func(ctx context.Context, tx *gorm.DB, row *item) error {
			return tx.Exec("INSERT INTO formset_audits VALUES (?)", row.ID).Error
		}
		c.Model.AfterSave = func(context.Context, *gorm.DB, *item) error { return stop }
		_, err := mustSet(t, db, c).Bind(input(url.Values{"id": {"2"}, "DELETE": {"on"}}, url.Values{"title": {"new"}})).Save(ctx, collection(1))
		if !errors.Is(err, stop) {
			t.Fatal(err)
		}
		assertUnchanged(before)
		var n int64
		db.Table("formset_audits").Count(&n)
		if n != 0 {
			t.Fatal("audit survived rollback")
		}
	})
	t.Run("commit hooks", func(t *testing.T) {
		c := config()
		var sent []string
		c.Model.AfterSave = func(ctx context.Context, tx *gorm.DB, row *item) error {
			title := row.Title
			return database.OnCommit(tx, func(context.Context) error { sent = append(sent, title); return nil })
		}
		c.Validate = func(context.Context, *gorm.DB) error { return &Errors{General: []string{"Invalid combination."}} }
		// A failing collection rolls back every row's hooks.
		if _, err := mustSet(t, db, c).Bind(input(url.Values{"title": {"hooked"}}, url.Values{"title": {"hooked 2"}})).Save(ctx, collection(1)); err == nil {
			t.Fatal("validation ignored")
		}
		assertUnchanged(before)
		if len(sent) != 0 {
			t.Fatalf("hooks ran for a rolled-back formset: %q", sent)
		}
		c.Validate = nil
		if _, err := mustSet(t, db, c).Bind(input(url.Values{"title": {"hooked"}}, url.Values{"title": {"hooked 2"}})).Save(ctx, collection(1)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(sent, []string{"hooked", "hooked 2"}) {
			t.Fatalf("hooks after commit: %q", sent)
		}
		if err := db.Exec("DELETE FROM formset_items WHERE title LIKE 'hooked%'").Error; err != nil {
			t.Fatal(err)
		}
		assertUnchanged(before)
	})
	t.Run("collection validation rollback", func(t *testing.T) {
		c := config()
		c.Validate = func(context.Context, *gorm.DB) error { return &Errors{General: []string{"Invalid combination."}} }
		_, err := mustSet(t, db, c).Bind(input(url.Values{"title": {"new"}})).Save(ctx, collection(1))
		if err == nil {
			t.Fatal("validation ignored")
		}
		assertUnchanged(before)
	})
	t.Run("protected ownership", func(t *testing.T) {
		c := config()
		c.Model.Fields = append(c.Model.Fields, model.Field{Name: "ParentID"})
		if _, err := mustSet(t, db, c).Bind(input(url.Values{"title": {"new"}})).Save(ctx, collection(1)); err == nil {
			t.Fatal("editable parent accepted")
		}
		c = config()
		c.Model.BeforeSave = func(ctx context.Context, tx *gorm.DB, r *item) error { r.ParentID = 2; return nil }
		if _, err := mustSet(t, db, c).Bind(input(url.Values{"id": {"1"}, "title": {"one"}})).Save(ctx, collection(1)); err == nil {
			t.Fatal("parent mutation accepted")
		}
		assertUnchanged(before)
	})
	t.Run("minimum and maximum", func(t *testing.T) {
		c := config()
		c.MinItems = 2
		c.MaxItems = 2
		limited := mustSet(t, db, c)
		for _, v := range []url.Values{input(url.Values{"title": {"third"}}), input(url.Values{"id": {"1"}, "DELETE": {"on"}})} {
			if _, err := limited.Bind(v).Save(ctx, collection(1)); err == nil {
				t.Fatal("limit ignored")
			}
			assertUnchanged(before)
		}
	})
	t.Run("mixed save preserves omitted rows", func(t *testing.T) {
		result, err := s.Bind(input(url.Values{"id": {"1"}, "title": {"edited"}, "count": {"0"}}, url.Values{"title": {"added"}, "parent_id": {"2"}}, url.Values{"DELETE": {"on"}})).Save(ctx, collection(1))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Saved) != 2 || result.Saved[0].Count != 0 || result.Saved[1].ParentID != 1 {
			t.Fatalf("%+v", result)
		}
		var row item
		if err := db.First(&row, 2).Error; err != nil || row.Title != "two" {
			t.Fatalf("omitted row changed: %+v %v", row, err)
		}
	})
	t.Run("delete then replace unique value", func(t *testing.T) {
		result, err := s.Bind(input(url.Values{"id": {"1"}, "DELETE": {"on"}}, url.Values{"title": {"edited"}})).Save(ctx, collection(1))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Deleted) != 1 || result.Deleted[0] != 1 || len(result.Saved) != 1 {
			t.Fatalf("%+v", result)
		}
	})
	t.Run("concurrent additions respect maximum", func(t *testing.T) {
		c := config()
		c.MaxItems = 4
		limited := mustSet(t, db, c)
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for _, title := range []string{"race1", "race2"} {
			wg.Go(func() {
				_, err := limited.Bind(input(url.Values{"title": {title}})).Save(ctx, collection(1))
				results <- err
			})
		}
		wg.Wait()
		close(results)
		ok, invalid := 0, 0
		for err := range results {
			if err == nil {
				ok++
			} else {
				var ve *Errors
				if !errors.As(err, &ve) {
					t.Fatal(err)
				}
				invalid++
			}
		}
		if ok != 1 || invalid != 1 {
			t.Fatalf("%d successful %d rejected", ok, invalid)
		}
	})
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Bind(input()).Save(cancelled, collection(1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}
func FuzzManagement(f *testing.F) {
	s := mustSet(f, testDB(f, false), config())
	f.Add("2", "1", "on")
	f.Add("999999999", "-1", "no")
	f.Fuzz(func(t *testing.T, total, id, del string) {
		v := url.Values{"rows-TOTAL_FORMS": {total}, "rows-0-id": {id}, "rows-0-DELETE": {del}}
		b := s.Bind(v)
		if b.Len() > 5 {
			t.Fatal("unbounded row allocation")
		}
		b.Errors()
		b.Values(0)
	})
}
