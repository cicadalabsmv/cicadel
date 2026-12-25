package migrations

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
)

// aliasTagged spells every built-in mapping explicitly; aliasPlain is the same
// model without type tags. Both must record identical state.
type aliasTagged struct {
	ID       int64     `gorm:"primaryKey;type:bigint"`
	Settings string    `gorm:"type:text;not null;default:'{}'"`
	Title    string    `gorm:"type:varchar(255)"`
	Code     string    `gorm:"type:VARCHAR( 32 );not null"`
	Legacy   string    `gorm:"type:character varying(64)"`
	Wide     string    `gorm:"type:Character  Varying"`
	Loose    string    `gorm:"type:varchar"`
	Sized    string    `gorm:"type:varchar;size:40"`
	Same     string    `gorm:"type:varchar(40);size:40"`
	Body     *string   `gorm:"type:TEXT"`
	Active   bool      `gorm:"type:boolean;not null;default:true"`
	Small    int       `gorm:"type:smallint"`
	Count    int       `gorm:"type:integer"`
	Total    uint32    `gorm:"type:bigint"`
	Ratio    float64   `gorm:"type:double precision"`
	Seen     time.Time `gorm:"type:timestamptz"`
	Blob     []byte    `gorm:"type:bytea"`
}

func (aliasTagged) TableName() string { return "ym_alias" }

type aliasPlain struct {
	ID       int64  `gorm:"primaryKey"`
	Settings string `gorm:"not null;default:'{}'"`
	Title    string `gorm:"size:255"`
	Code     string `gorm:"size:32;not null"`
	Legacy   string `gorm:"size:64"`
	Wide     string
	Loose    string
	Sized    string `gorm:"size:40"`
	Same     string `gorm:"size:40"`
	Body     *string
	Active   bool `gorm:"not null;default:true"`
	Small    int16
	Count    int32
	Total    uint32
	Ratio    float64
	Seen     time.Time
	Blob     []byte
}

func (aliasPlain) TableName() string { return "ym_alias" }

// The model from the CIC-005 report: a plain string with an explicit text tag.
type aliasReported struct {
	ID     int64  `gorm:"primaryKey"`
	Config string `gorm:"type:text;not null;default:'{}'"`
	Name   string `gorm:"type:varchar(255)"`
}

func (aliasReported) TableName() string { return "ym_alias_reported" }

func TestBuiltinTypeAliasesMatchUntaggedFields(t *testing.T) {
	tagged, err := Snapshot([]any{aliasTagged{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Snapshot([]any{aliasPlain{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tagged, plain) {
		t.Fatalf("explicit type tags changed recorded state:\n tagged %+v\n plain  %+v", tagged, plain)
	}
	cols := columnsByName(t, tagged)
	want := map[string]Column{
		"settings": {Type: "text"}, "title": {Type: "varchar", Size: 255}, "code": {Type: "varchar", Size: 32},
		"legacy": {Type: "varchar", Size: 64}, "wide": {Type: "text"}, "loose": {Type: "text"},
		"sized": {Type: "varchar", Size: 40}, "same": {Type: "varchar", Size: 40}, "body": {Type: "text"},
		"active": {Type: "bool"}, "small": {Type: "int16"}, "count": {Type: "int32"}, "total": {Type: "int64"},
		"ratio": {Type: "float64"}, "seen": {Type: "time"}, "blob": {Type: "bytes"}, "id": {Type: "int64"},
	}
	for name, expected := range want {
		got := cols[name]
		if got.Type != expected.Type || got.Size != expected.Size || got.Custom != nil {
			t.Errorf("%s = type %q size %d custom %v; want type %q size %d", name, got.Type, got.Size, got.Custom, expected.Type, expected.Size)
		}
	}
	if d := cols["settings"].Default; d == nil || *d != (Literal{"string", "{}"}) || !cols["settings"].NotNull {
		t.Fatalf("text default or not null lost: %+v", cols["settings"])
	}
	if !cols["id"].Identity || !cols["id"].Primary {
		t.Fatalf("explicit bigint primary key lost identity: %+v", cols["id"])
	}
	// Adding or removing an alias tag is not a schema change.
	if ops, err := Diff(plain, tagged); err != nil || len(ops) != 0 {
		t.Fatalf("alias tags produced operations: %v %v", ops, err)
	}
}

func TestMakemigrationsRendersExplicitTextAndVarchar(t *testing.T) {
	d := Definition{Name: "aliases", Directory: filepath.Join(t.TempDir(), "migrations"), Models: []any{&aliasReported{}}}
	result, err := Generate(d, Options{Name: "initial"})
	if err != nil {
		t.Fatalf("makemigrations rejected explicit text/varchar tags: %v", err)
	}
	for _, fragment := range []string{`"config" TEXT NOT NULL DEFAULT '{}'`, `"name" VARCHAR(255)`} {
		if !strings.Contains(result.SQL, fragment) {
			t.Fatalf("missing %s in:\n%s", fragment, result.SQL)
		}
	}
	// The recorded history is stable: nothing further to generate.
	if again, err := Generate(d, Options{Check: true}); err != nil || again.Changed {
		t.Fatalf("history not stable: %+v %v", again, err)
	}
}

func TestExplicitTextAndVarcharApplyOnPostgres(t *testing.T) {
	p := postgres.New(t)
	state, err := Snapshot([]any{aliasTagged{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := Diff(State{}, state)
	if err != nil {
		t.Fatal(err)
	}
	up, _, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.DB.Exec(up).Error; err != nil {
		t.Fatalf("apply:\n%s\n%v", up, err)
	}
	types := map[string]string{}
	rows, err := p.SQL.QueryContext(t.Context(), `SELECT column_name, data_type || COALESCE('(' || character_maximum_length || ')', '') FROM information_schema.columns WHERE table_name = 'ym_alias'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		types[name] = typ
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"settings": "text", "title": "character varying(255)", "code": "character varying(32)", "legacy": "character varying(64)",
		"wide": "text", "loose": "text", "sized": "character varying(40)", "active": "boolean", "small": "smallint",
		"count": "integer", "total": "bigint", "ratio": "double precision", "seen": "timestamp with time zone", "blob": "bytea",
	} {
		if types[name] != want {
			t.Errorf("%s is %q in PostgreSQL; want %q", name, types[name], want)
		}
	}
}

func TestUnsupportedExplicitTypesNameAcceptedSpellings(t *testing.T) {
	type wrongKind struct {
		ID    int64 `gorm:"primaryKey"`
		Count int   `gorm:"type:text"`
	}
	type conflicting struct {
		ID   int64  `gorm:"primaryKey"`
		Name string `gorm:"type:varchar(20);size:30"`
	}
	type zeroLength struct {
		ID   int64  `gorm:"primaryKey"`
		Name string `gorm:"type:varchar(0)"`
	}
	type tooLong struct {
		ID   int64  `gorm:"primaryKey"`
		Name string `gorm:"type:varchar(10485761)"`
	}
	type unknown struct {
		ID   int64  `gorm:"primaryKey"`
		Name string `gorm:"type:citext"`
	}
	type commented struct {
		ID   int64  `gorm:"primaryKey"`
		Name string `gorm:"comment:display name"`
	}
	type scaled struct {
		ID    int64  `gorm:"primaryKey"`
		Price string `gorm:"precision:8;scale:2"`
	}
	for name, test := range map[string]struct {
		model any
		want  []string
	}{
		"wrong Go kind":   {wrongKind{}, []string{`explicit type "text" needs a Go string field`, "CustomType"}},
		"conflicting":     {conflicting{}, []string{`"varchar(20)" conflicts with size:30`}},
		"zero length":     {zeroLength{}, []string{"length between 1 and 10485760"}},
		"too long":        {tooLong{}, []string{"length between 1 and 10485760"}},
		"unknown type":    {unknown{}, []string{`unsupported explicit SQL type "citext"`, "text, varchar, varchar(n), character varying", "numeric(p,s)", "CustomType"}},
		"comment":         {commented{}, []string{"column comments are unsupported"}},
		"precision/scale": {scaled{}, []string{"type:numeric(p,s)"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Snapshot([]any{test.model}, nil)
			if err == nil {
				t.Fatal("accepted unsupported field")
			}
			for _, fragment := range test.want {
				if !strings.Contains(err.Error(), fragment) {
					t.Fatalf("error %q does not mention %q", err, fragment)
				}
			}
		})
	}
}

func TestRegisteredCustomTypeStillWinsOverAlias(t *testing.T) {
	type owned struct {
		ID   int64  `gorm:"primaryKey"`
		Body string `gorm:"type:text"`
	}
	state, err := SnapshotWithOptions([]any{owned{}}, SnapshotOptions{CustomTypes: map[string]CustomType{"text": {Name: "longtext", Version: 2, SQL: "text"}}})
	if err != nil {
		t.Fatal(err)
	}
	body := columnsByName(t, state)["body"]
	if body.Type != "custom" || body.Custom == nil || body.Custom.Name != "longtext" || body.Custom.Version != 2 {
		t.Fatalf("registered CustomType lost priority: %+v %+v", body, body.Custom)
	}
}
