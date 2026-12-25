package model

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type record struct {
	ID        int64
	OwnerID   int64
	Title     string
	Count     int16
	Enabled   bool
	Note      *string
	ParentID  *int64
	Private   string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type parent struct {
	ID      int64
	OwnerID int64
}

func (parent) TableName() string { return "form_model_parents" }

func (record) TableName() string { return "form_model_records" }
func offline(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: "host=localhost user=unused dbname=unused", PreferSimpleProtocol: true}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	return db
}
func definition(t *testing.T, db *gorm.DB, extra ...Field) *Form[record] {
	t.Helper()
	fields := []Field{{Name: "Title", Required: true, MaxRunes: 12}, {Name: "Count"}, {Name: "Enabled"}, {Name: "Note"}}
	fields = append(fields, extra...)
	f, err := New[record](db, Config[record]{Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func TestDefinition(t *testing.T) {
	db := offline(t)
	for _, fields := range [][]Field{nil, {{Name: "ID"}}, {{Name: "Missing"}}, {{Name: "CreatedAt"}}, {{Name: "UpdatedAt"}}, {{Name: "Title"}, {Name: "Title"}}, {{Name: "Title", Input: "x"}, {Name: "Count", Input: "x"}}, {{Name: "Title", MaxRunes: -1}}} {
		if _, err := New[record](db, Config[record]{Fields: fields}); err == nil {
			t.Fatalf("accepted %+v", fields)
		}
	}
	if _, err := New[*record](db, Config[*record]{Fields: []Field{{Name: "Title"}}}); err == nil {
		t.Fatal("accepted pointer model")
	}
}
func TestBinding(t *testing.T) {
	f := definition(t, offline(t))
	for _, test := range []struct {
		values url.Values
		bad    string
	}{
		{url.Values{}, "title"}, {url.Values{"title": {"ok", "bad"}}, "title"}, {url.Values{"title": {"\xff"}}, "title"},
		{url.Values{"title": {"longer than twelve"}}, "title"}, {url.Values{"title": {"ok"}, "count": {"32768"}}, "count"},
		{url.Values{"title": {"ok"}, "enabled": {"maybe"}}, "enabled"},
	} {
		if e := f.Bind(test.values).Errors(); e[test.bad] == "" {
			t.Fatalf("missing error %s: %v", test.bad, e)
		}
	}
	v := url.Values{"title": {"ހށނ"}, "count": {"-2"}, "enabled": {"on"}, "private": {"injected"}, "id": {"99"}}
	b := f.Bind(v)
	v.Set("title", "changed")
	b.Values().Set("title", "also changed")
	clean, e := b.clean()
	if len(e) != 0 || clean["Title"] != "ހށނ" || clean["Count"] != int16(-2) || clean["Enabled"] != true || len(clean) != 4 {
		t.Fatalf("%v %v", clean, e)
	}
	if clean["Note"].(*string) != nil {
		t.Fatal("empty optional field is not nil")
	}
	if _, err := b.Update(context.Background(), 1, nil); err == nil {
		t.Fatal("missing scope accepted")
	}
}
func TestParsers(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		typ   reflect.Type
		valid bool
	}{
		{"-1", reflect.TypeFor[uint](), false}, {"256", reflect.TypeFor[uint8](), false},
		{"NaN", reflect.TypeFor[float64](), false}, {"Inf", reflect.TypeFor[float64](), false},
		{"1e999", reflect.TypeFor[float32](), false}, {"1.5", reflect.TypeFor[float64](), true},
		{"2026-10-31T12:00:00+05:00", timeType, true}, {"2026-10-31", timeType, false},
		{"true", reflect.TypeFor[bool](), true}, {"", reflect.TypeFor[*int64](), true},
	} {
		_, err := parse(tc.raw, tc.typ)
		if (err == nil) != tc.valid {
			t.Fatalf("%q %v: %v", tc.raw, tc.typ, err)
		}
	}
}
func integrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL: CICADEL_TEST_DATABASE_URL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	t.Cleanup(func() { pool.Close() })
	ddl := `DROP TABLE IF EXISTS form_model_records, form_model_parents, form_model_audits;
 CREATE TABLE form_model_parents(id bigint PRIMARY KEY, owner_id bigint NOT NULL);
 CREATE TABLE form_model_records(id bigserial PRIMARY KEY, owner_id bigint NOT NULL, title text NOT NULL UNIQUE, count smallint NOT NULL, enabled boolean NOT NULL, note text, parent_id bigint REFERENCES form_model_parents(id), private text NOT NULL, created_at timestamptz, updated_at timestamptz);
 CREATE TABLE form_model_audits(record_id bigint NOT NULL);
 INSERT INTO form_model_parents VALUES (1,10),(2,20);`
	if err := db.Exec(ddl).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP TABLE IF EXISTS form_model_records, form_model_parents, form_model_audits") })
	return db
}
func owner(id int64) Scope { return func(db *gorm.DB) *gorm.DB { return db.Where("owner_id = ?", id) } }
func TestPostgresModelForms(t *testing.T) {
	db := integrationDB(t)
	ctx := context.Background()
	f := definition(t, db)
	b := f.Bind(url.Values{"title": {"first"}, "count": {"7"}, "enabled": {"on"}, "owner_id": {"20"}, "private": {"attack"}, "id": {"100"}})
	created, err := b.Create(ctx, record{OwnerID: 10, Private: "server"})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == 100 || created.OwnerID != 10 || created.Private != "server" || created.CreatedAt.IsZero() {
		t.Fatalf("unsafe creation: %+v", created)
	}
	if _, err := b.Create(ctx, record{ID: 4}); err == nil {
		t.Fatal("explicit create identity accepted")
	}
	if _, err := b.Create(ctx, record{OwnerID: 10}); err == nil {
		t.Fatal("duplicate accepted")
	} else {
		var ve Errors
		if !errors.As(err, &ve) || ve[""] == "" {
			t.Fatalf("unsafe duplicate: %v", err)
		}
	}
	update := f.Bind(url.Values{"title": {"updated"}})
	if _, err := update.Update(ctx, created.ID, owner(20)); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("authorization: %v", err)
	}
	if _, err := update.Update(ctx, int64(999999), owner(10)); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing: %v", err)
	}
	updated, err := update.Update(ctx, created.ID, owner(10))
	if err != nil {
		t.Fatal(err)
	}
	if updated.Count != 0 || updated.Enabled || updated.Private != "server" || updated.OwnerID != 10 {
		t.Fatalf("update: %+v", updated)
	}
	var persisted record
	if err := db.First(&persisted, created.ID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.Count != 0 || persisted.Enabled || persisted.Title != "updated" {
		t.Fatalf("zero fields not persisted: %+v", persisted)
	}
	t.Run("relationships", func(t *testing.T) {
		rf := definition(t, db, Field{Name: "ParentID", Check: Related[parent]("parent_id", owner(10))})
		for _, id := range []string{"2", "999"} {
			if _, err := rf.Bind(url.Values{"title": {"related"}, "parent_id": {id}}).Create(ctx, record{OwnerID: 10}); err == nil {
				t.Fatal("invalid relation accepted")
			}
		}
		if _, err := rf.Bind(url.Values{"title": {"related"}, "parent_id": {"1"}}).Create(ctx, record{OwnerID: 10}); err != nil {
			t.Fatal(err)
		}
		raw := definition(t, db, Field{Name: "ParentID"})
		_, err := raw.Bind(url.Values{"title": {"badfk"}, "parent_id": {"999"}}).Create(ctx, record{OwnerID: 10})
		var ve Errors
		if !errors.As(err, &ve) {
			t.Fatalf("FK: %v", err)
		}
	})
	t.Run("hooks rollback", func(t *testing.T) {
		sentinel := errors.New("stop")
		hf, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title"}}, BeforeSave: func(ctx context.Context, tx *gorm.DB, r *record) error { r.Private = "changed"; return nil }, AfterSave: func(ctx context.Context, tx *gorm.DB, r *record) error {
			if err := tx.Exec("INSERT INTO form_model_audits VALUES (?)", r.ID).Error; err != nil {
				return err
			}
			return sentinel
		}})
		if err != nil {
			t.Fatal(err)
		}
		if result, err := hf.Bind(url.Values{"title": {"rollback"}}).Update(ctx, created.ID, owner(10)); result != nil || !errors.Is(err, sentinel) {
			t.Fatalf("%+v %v", result, err)
		}
		var row record
		db.First(&row, created.ID)
		var n int64
		db.Table("form_model_audits").Count(&n)
		if row.Title != "updated" || row.Private != "server" || n != 0 {
			t.Fatalf("rollback failed %+v %d", row, n)
		}
		if result, err := hf.Bind(url.Values{"title": {"rollback"}}).Create(ctx, record{OwnerID: 10}); result != nil || !errors.Is(err, sentinel) {
			t.Fatal(err)
		}
		db.Model(&record{}).Where("title = ?", "rollback").Count(&n)
		if n != 0 {
			t.Fatal("create survived rollback")
		}
	})
	t.Run("concurrent uniqueness", func(t *testing.T) {
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for range 2 {
			wg.Go(func() {
				_, err := f.Bind(url.Values{"title": {"race"}}).Create(ctx, record{OwnerID: 10})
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
				var ve Errors
				if errors.As(err, &ve) {
					invalid++
				} else {
					t.Fatal(err)
				}
			}
		}
		if ok != 1 || invalid != 1 {
			t.Fatalf("%d %d", ok, invalid)
		}
	})
	t.Run("concurrent updates preserve server state", func(t *testing.T) {
		hf, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title"}}, BeforeSave: func(ctx context.Context, tx *gorm.DB, r *record) error { r.Count++; return nil }})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		results := make(chan error, 2)
		for range 2 {
			wg.Go(func() {
				_, err := hf.Bind(url.Values{"title": {"updated"}}).Update(ctx, created.ID, owner(10))
				results <- err
			})
		}
		wg.Wait()
		close(results)
		for err := range results {
			if err != nil {
				t.Fatal(err)
			}
		}
		var r record
		db.First(&r, created.ID)
		if r.Count != 2 {
			t.Fatalf("lost update: %d", r.Count)
		}
	})
	t.Run("related row is locked through hooks", func(t *testing.T) {
		hf, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title"}, {Name: "ParentID", Check: Related[parent]("parent_id", owner(10))}}, AfterSave: func(ctx context.Context, tx *gorm.DB, r *record) error {
			err := db.Transaction(func(other *gorm.DB) error {
				if err := other.Exec("SET LOCAL lock_timeout = '50ms'").Error; err != nil {
					return err
				}
				return other.Exec("UPDATE form_model_parents SET owner_id = 20 WHERE id = 1").Error
			})
			var state interface{ SQLState() string }
			if !errors.As(err, &state) || state.SQLState() != "55P03" {
				return fmt.Errorf("related row not locked: %v", err)
			}
			return nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hf.Bind(url.Values{"title": {"locked"}, "parent_id": {"1"}}).Create(ctx, record{OwnerID: 10}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("invalid binding never runs hooks", func(t *testing.T) {
		ran := false
		hf, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title", Required: true}}, BeforeSave: func(context.Context, *gorm.DB, *record) error { ran = true; return nil }})
		if err != nil {
			t.Fatal(err)
		}
		result, err := hf.Bind(nil).Create(ctx, record{OwnerID: 10})
		var validation Errors
		if result != nil || !errors.As(err, &validation) || ran {
			t.Fatalf("invalid form reached persistence: %v", err)
		}
	})
	t.Run("hook identity mutation rejected", func(t *testing.T) {
		hf, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title"}}, BeforeSave: func(ctx context.Context, tx *gorm.DB, r *record) error { r.ID++; return nil }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hf.Bind(url.Values{"title": {"identity"}}).Update(ctx, created.ID, owner(10)); err == nil {
			t.Fatal("identity change accepted")
		}
	})

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := b.Create(cancelled, record{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestCustomParser(t *testing.T) {
	db := offline(t)
	f, err := New[record](db, Config[record]{Fields: []Field{{Name: "Count", Parse: func(raw string) (any, error) {
		if raw == "two" {
			return int16(2), nil
		}
		return nil, errors.New("private parser detail")
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	values, errs := f.Bind(url.Values{"count": {"two"}}).clean()
	if len(errs) != 0 || values["Count"] != int16(2) {
		t.Fatalf("%v %v", values, errs)
	}
	if msg := f.Bind(url.Values{"count": {"bad"}}).Errors()["count"]; msg != "Enter a valid value." {
		t.Fatal(msg)
	}
	f, err = New[record](db, Config[record]{Fields: []Field{{Name: "Count", Parse: func(string) (any, error) { return int64(2), nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Bind(url.Values{}).Errors()) == 0 {
		t.Fatal("incorrect parser type accepted")
	}
}

func FuzzBinding(f *testing.F) {
	db, err := gorm.Open(postgres.New(postgres.Config{DSN: "host=localhost user=unused dbname=unused"}), &gorm.Config{DisableAutomaticPing: true})
	if err != nil {
		f.Fatal(err)
	}
	form, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title", Required: true, MaxRunes: 12}, {Name: "Count"}, {Name: "Enabled"}, {Name: "Note"}}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add("valid", "32767", "on")
	f.Add("\xff", "999999999999999999999999", "false")
	f.Fuzz(func(t *testing.T, title, count, enabled string) {
		b := form.Bind(url.Values{"title": {title}, "count": {count}, "enabled": {enabled}})
		a, e := b.clean()
		c, d := b.clean()
		if !reflect.DeepEqual(a, c) || !reflect.DeepEqual(e, d) {
			t.Fatal("nondeterministic binding")
		}
	})
}

func TestTransactionComposition(t *testing.T) {
	db := integrationDB(t)
	f := definition(t, db)
	if _, err := f.InTransaction(db); err == nil {
		t.Fatal("nontransaction accepted")
	}
	if _, err := f.InTransaction(nil); err == nil {
		t.Fatal("nil transaction accepted")
	}
	stop := errors.New("rollback outer transaction")
	err := db.Transaction(func(tx *gorm.DB) error {
		nested, err := f.InTransaction(tx)
		if err != nil {
			return err
		}
		if _, err := nested.Bind(url.Values{"title": {"composed"}}).Create(context.Background(), record{OwnerID: 10}); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&record{}).Where("title = ?", "composed").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("outer rollback: %d %v", count, err)
	}
}

// TestCommitHooks schedules side effects from AfterSave with database.OnCommit:
// they run after a standalone save commits, never for failed saves, and inside
// a caller's Atomic transaction they wait for (and die with) the outer commit.
func TestCommitHooks(t *testing.T) {
	db := integrationDB(t)
	ctx := context.Background()
	var sent []string
	f, err := New[record](db, Config[record]{Fields: []Field{{Name: "Title", Required: true}}, AfterSave: func(ctx context.Context, tx *gorm.DB, r *record) error {
		title := r.Title
		if err := database.OnCommit(tx, func(context.Context) error { sent = append(sent, title); return nil }); err != nil {
			return err
		}
		if title == "reject" {
			return Errors{"title": "Rejected after save."}
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Bind(url.Values{"title": {"alone"}}).Create(ctx, record{OwnerID: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Bind(url.Values{"title": {"reject"}}).Create(ctx, record{OwnerID: 10}); err == nil {
		t.Fatal("rejected save succeeded")
	}
	if _, err := f.Bind(url.Values{"title": {"alone"}}).Create(ctx, record{OwnerID: 10}); err == nil {
		t.Fatal("duplicate save succeeded")
	}
	if !reflect.DeepEqual(sent, []string{"alone"}) {
		t.Fatalf("standalone hooks: %q", sent)
	}
	sent = nil
	stop := errors.New("rollback outer")
	for _, outer := range []error{nil, stop} {
		before := len(sent)
		err := database.Atomic(ctx, db, func(tx *gorm.DB) error {
			nested, err := f.InTransaction(tx)
			if err != nil {
				return err
			}
			title := fmt.Sprint("composed-", outer == nil)
			if _, err := nested.Bind(url.Values{"title": {title}}).Create(ctx, record{OwnerID: 10}); err != nil {
				return err
			}
			// A failed nested save rolls back its savepoint and its hooks only.
			if _, err := nested.Bind(url.Values{"title": {"reject"}}).Create(ctx, record{OwnerID: 10}); err == nil {
				return errors.New("rejected nested save succeeded")
			}
			if len(sent) != before {
				return fmt.Errorf("hooks ran before the outer commit: %q", sent)
			}
			return outer
		})
		if !errors.Is(err, outer) {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(sent, []string{"composed-true"}) {
		t.Fatalf("composed hooks: %q", sent)
	}
}
