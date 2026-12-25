package model

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"testing"

	"gorm.io/gorm"
)

type versioned struct {
	ID, Revision int64
	Title        string
}

func (versioned) TableName() string { return "form_versioned" }
func TestPostgresVersionConflict(t *testing.T) {
	db := integrationDB(t)
	if err := db.Exec("CREATE TABLE form_versioned(id bigserial PRIMARY KEY,revision bigint NOT NULL,title text NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DROP TABLE form_versioned")
	f, err := New[versioned](db, Config[versioned]{VersionField: "Revision", Fields: []Field{{Name: "Title"}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	item, err := f.Bind(url.Values{"title": {"first"}}).Create(ctx, versioned{})
	if err != nil || item.Revision != 1 {
		t.Fatal(item, err)
	}
	scope := func(db *gorm.DB) *gorm.DB { return db }
	edit := f.Bind(url.Values{"title": {"second"}, "_version": {"1"}})
	if err := edit.CheckVersion(ctx, item); err != nil {
		t.Fatal(err)
	}
	item, err = edit.Update(ctx, item.ID, scope)
	if err != nil || item.Revision != 2 {
		t.Fatal(item, err)
	}
	if _, err := edit.Update(ctx, item.ID, scope); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.Bind(url.Values{"title": {"missing"}}).Update(ctx, item.ID, scope); err == nil {
		t.Fatal("missing revision accepted")
	}
	var persisted versioned
	db.First(&persisted, item.ID)
	if persisted.Title != "second" || persisted.Revision != 2 {
		t.Fatal(persisted)
	}
}

type versionedInt struct {
	ID       int64
	Revision int
	Title    string
}

func (versionedInt) TableName() string { return "form_versioned_int" }

func TestPostgresVersionIntConflict(t *testing.T) {
	db := integrationDB(t)
	if err := db.Exec("CREATE TABLE form_versioned_int(id bigserial PRIMARY KEY,revision bigint NOT NULL,title text NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DROP TABLE form_versioned_int")
	f, err := New[versionedInt](db, Config[versionedInt]{VersionField: "Revision", Fields: []Field{{Name: "Title"}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	item, err := f.Bind(url.Values{"title": {"first"}}).Create(ctx, versionedInt{})
	if err != nil || item.Revision != 1 {
		t.Fatal(item, err)
	}
	if got := f.Version(ctx, item); got != "1" {
		t.Fatalf("Version = %q, want 1", got)
	}
	scope := func(db *gorm.DB) *gorm.DB { return db }
	item, err = f.Bind(url.Values{"title": {"second"}, "_version": {"1"}}).Update(ctx, item.ID, scope)
	if err != nil || item.Revision != 2 {
		t.Fatal(item, err)
	}
	if _, err := f.Bind(url.Values{"title": {"stale"}, "_version": {"1"}}).Update(ctx, item.ID, scope); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := f.CheckVersion(ctx, item, url.Values{"_version": {"2"}}); err != nil {
		t.Fatalf("CheckVersion valid int revision failed: %v", err)
	}
	if err := f.CheckVersion(ctx, item, url.Values{"_version": {"1"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("CheckVersion stale int revision = %v, want ErrConflict", err)
	}
	var persisted versionedInt
	db.First(&persisted, item.ID)
	if persisted.Title != "second" || persisted.Revision != 2 {
		t.Fatal(persisted)
	}
}

func TestBoundCheckVersion(t *testing.T) {
	f, err := New[versioned](offline(t), Config[versioned]{VersionField: "Revision", Fields: []Field{{Name: "Title"}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	row := versioned{Revision: 2}
	for _, values := range []url.Values{nil, {"_version": {"0"}}, {"_version": {"02"}}, {"_version": {"2", "2"}}} {
		got := f.Bind(values).CheckVersion(ctx, &row)
		want := f.CheckVersion(ctx, &row, values)
		var validation Errors
		if !errors.As(got, &validation) || validation["_version"] == "" || !reflect.DeepEqual(got, want) {
			t.Fatalf("revision %v: got %#v, want %#v", values, got, want)
		}
	}
	b := f.Bind(url.Values{"_version": {"2"}})
	if err := b.CheckVersion(ctx, &row); err != nil {
		t.Fatal(err)
	}
	row.Revision++
	if err := b.CheckVersion(ctx, &row); !errors.Is(err, ErrConflict) {
		t.Fatalf("reusing a checked form with a newer revision: %v", err)
	}
}
