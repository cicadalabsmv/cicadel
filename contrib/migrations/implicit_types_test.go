package migrations

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// These stand-ins mirror the core fields package (fields.UUID, fields.JSON,
// fields.Int64Array): Scanner/Valuer types that report their storage type
// through GormDataType. The migrations module recognises them by that type
// alone and never imports their implementation.
type implicitUUID string

func (implicitUUID) GormDataType() string           { return "uuid" }
func (u implicitUUID) Value() (driver.Value, error) { return string(u), nil }
func (u *implicitUUID) Scan(src any) error {
	switch v := src.(type) {
	case string:
		*u = implicitUUID(v)
	case []byte:
		*u = implicitUUID(v)
	}
	return nil
}

type implicitDoc map[string]any

func (implicitDoc) GormDataType() string { return "jsonb" }
func (d implicitDoc) Value() (driver.Value, error) {
	b, err := json.Marshal(map[string]any(d))
	return string(b), err
}
func (d *implicitDoc) Scan(src any) error {
	var b []byte
	switch v := src.(type) {
	case string:
		b = []byte(v)
	case []byte:
		b = v
	}
	return json.Unmarshal(b, (*map[string]any)(d))
}

type implicitIDs string // PostgreSQL array text, enough for the round trip.

func (implicitIDs) GormDataType() string           { return "bigint[]" }
func (a implicitIDs) Value() (driver.Value, error) { return string(a), nil }
func (a *implicitIDs) Scan(src any) error {
	switch v := src.(type) {
	case string:
		*a = implicitIDs(v)
	case []byte:
		*a = implicitIDs(v)
	}
	return nil
}

type implicitRecord struct {
	ID       implicitUUID `gorm:"primaryKey"`
	Total    string       `gorm:"type:numeric(12,2);not null;default:0"`
	Rate     string       `gorm:"type:DECIMAL(5, 4)"`
	Scaled   string       `gorm:"type:numeric;precision:8;scale:3"`
	Doc      implicitDoc  `gorm:"not null"`
	Raw      string       `gorm:"type:json"`
	IDs      implicitIDs  `gorm:"not null;default:'{}'"`
	Tags     string       `gorm:"type:text[]"`
	Parent   *string      `gorm:"type:uuid"`
	Day      string       `gorm:"type:date"`
	Created  time.Time
	Settings map[string]any `gorm:"serializer:json;type:jsonb"`
}

func (implicitRecord) TableName() string { return "ym_implicit" }

func columnsByName(t *testing.T, s State) map[string]Column {
	t.Helper()
	out := map[string]Column{}
	for _, c := range s.Tables[0].Columns {
		out[c.Name] = c
	}
	return out
}

func TestImplicitStorageTypes(t *testing.T) {
	state, err := SnapshotWithOptions([]any{implicitRecord{}}, SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cols := columnsByName(t, state)
	want := map[string]CustomType{
		"id":       {Name: "uuid", Version: 1, SQL: "uuid"},
		"total":    {Name: "numeric_12_2", Version: 1, SQL: "numeric(12,2)"},
		"rate":     {Name: "numeric_5_4", Version: 1, SQL: "numeric(5,4)"},
		"scaled":   {Name: "numeric_8_3", Version: 1, SQL: "numeric(8,3)"},
		"doc":      {Name: "jsonb", Version: 1, SQL: "jsonb"},
		"raw":      {Name: "json", Version: 1, SQL: "json"},
		"ids":      {Name: "bigint_array", Version: 1, SQL: "bigint[]"},
		"tags":     {Name: "text_array", Version: 1, SQL: "text[]"},
		"parent":   {Name: "uuid", Version: 1, SQL: "uuid"},
		"day":      {Name: "date", Version: 1, SQL: "date"},
		"settings": {Name: "jsonb", Version: 1, SQL: "jsonb"},
	}
	for name, typ := range want {
		c := cols[name]
		if c.Type != "custom" || c.Custom == nil || *c.Custom != typ {
			t.Errorf("%s = %+v %+v; want %+v", name, c, c.Custom, typ)
		}
	}
	if c := cols["created"]; c.Type != "time" || c.Custom != nil {
		t.Fatalf("time.Time changed mapping: %+v", c)
	}
	if !cols["id"].Primary || !cols["doc"].NotNull || cols["parent"].NotNull {
		t.Fatal("constraints", cols)
	}
	if d := cols["total"].Default; d == nil || *d != (Literal{"numeric", "0"}) {
		t.Fatal("numeric default", d)
	}
	if d := cols["ids"].Default; d == nil || *d != (Literal{"string", "{}"}) {
		t.Fatal("array default", d)
	}

	// Deterministic, and the recorded JSON state round-trips unchanged.
	again, err := SnapshotWithOptions([]any{implicitRecord{}}, SnapshotOptions{})
	if err != nil || !reflect.DeepEqual(state, again) {
		t.Fatal("snapshot not deterministic", err)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var decoded State
	if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, state) {
		t.Fatal("state does not round-trip", err)
	}

	// An explicit registry entry still takes precedence.
	registered, err := SnapshotWithOptions([]any{implicitRecord{}}, SnapshotOptions{CustomTypes: map[string]CustomType{"numeric(12,2)": {Name: "money", Version: 2, SQL: "numeric(12,2)"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := columnsByName(t, registered)["total"].Custom; *got != (CustomType{Name: "money", Version: 2, SQL: "numeric(12,2)"}) {
		t.Fatal("registry did not win", got)
	}
	// A project that registered {Version: 1, SQL: "uuid"} records exactly what
	// the implicit mapping records, so dropping the entry generates nothing.
	legacy, err := SnapshotWithOptions([]any{implicitRecord{}}, SnapshotOptions{CustomTypes: map[string]CustomType{"uuid": {Version: 1, SQL: "uuid"}, "jsonb": {Version: 1, SQL: "jsonb"}}})
	if err != nil || !reflect.DeepEqual(legacy, state) {
		t.Fatal("registered plain types differ from implicit mapping", err)
	}

	for _, bad := range []any{
		&struct {
			ID int64
			V  string `gorm:"type:numeric(2000,2)"`
		}{},
		&struct {
			ID int64
			V  string `gorm:"type:hstore"`
		}{},
		&struct {
			ID int64
			V  string `gorm:"type:bigint[];default:7"`
		}{},
		&struct {
			ID int64
			V  string `gorm:"type:integer[][]"`
		}{},
	} {
		if _, err := SnapshotWithOptions([]any{bad}, SnapshotOptions{}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestPostgresImplicitStorageTypes(t *testing.T) {
	if os.Getenv("CICADEL_TEST_DATABASE_URL") == "" {
		t.Skip("requires PostgreSQL")
	}
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_implicit,cicadel_implicit_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='implicit'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "implicit", Directory: t.TempDir(), Models: []any{implicitRecord{}}}
	result, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`"total" numeric(12,2) NOT NULL DEFAULT 0`, `"ids" bigint[] NOT NULL DEFAULT '{}'`, `"tags" text[]`, `"id" uuid`} {
		if !strings.Contains(result.SQL, sql) {
			t.Errorf("generated SQL lacks %s:\n%s", sql, result.SQL)
		}
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{pool, c}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	row := implicitRecord{ID: "00000000-0000-0000-0000-0000000000a1", Total: "12.50", Rate: "0.0725", Scaled: "1.500", Doc: implicitDoc{"k": "v"}, Raw: `{"a": 1}`, IDs: "{1,2,3}", Tags: `{"a b","c"}`, Day: "2026-11-15", Created: time.Now()}
	if err := db.WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	var got implicitRecord
	if err := db.WithContext(ctx).First(&got, "id = ?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Total != "12.50" || got.Doc["k"] != "v" || got.IDs != "{1,2,3}" || got.Tags != `{"a b",c}` || got.Parent != nil {
		t.Fatalf("%+v", got)
	}
	// Old histories load without the models or any type registration.
	d.Models = nil
	if _, err := Load(d); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{implicitRecord{}}
	if again, err := Generate(d, Options{}); err != nil || again.Changed {
		t.Fatalf("regenerate = %+v, %v", again, err)
	}
}
