package migrations

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type migIndexModel struct {
	ID      int64
	Name    string `gorm:"index:mig_name,expression:lower(name),sort:desc,collate:C"`
	Rank    int64  `gorm:"index:mig_rank,sort:ASC NULLS LAST"`
	Payload string
}

type migPKBefore struct {
	ID   int64
	Code string
}

func (migPKBefore) TableName() string { return "mig_gen" }

type migPKAfter struct {
	LegacyID int64 `gorm:"column:id;not null"`
	Key      int64 `gorm:"primaryKey"`
	Code     string
}

func (migPKAfter) TableName() string { return "mig_gen" }

func TestMIG01GeneratePrimaryKeyHistory(t *testing.T) {
	d := Definition{Name: "miggen", Directory: t.TempDir(), Models: []any{migPKBefore{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{migPKAfter{}}
	if _, err := Generate(d, Options{}); err == nil || !strings.Contains(err.Error(), "primary") {
		t.Fatalf("undeclared change: %v", err)
	}
	s, err := Snapshot(d.Models, nil)
	if err != nil {
		t.Fatal(err)
	}
	var key Column
	for _, col := range s.Tables[0].Columns {
		if col.Name == "key" {
			key = col
		}
	}
	r, err := Generate(d, Options{Changes: []Change{{Kind: "change_primary_key", Table: "mig_gen", PrimaryKey: []string{"key"}, Column: &key}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.SQL, `ADD CONSTRAINT "mig_gen_pkey" PRIMARY KEY ("key")`) {
		t.Fatal(r.SQL)
	}
	if r, err := Generate(d, Options{Check: true}); err != nil || r.Changed {
		t.Fatal(r, err)
	}
}

func (migIndexModel) TableName() string { return "mig_index_model" }

func TestMIG01IndexAndExclusionGeneration(t *testing.T) {
	s, err := Snapshot([]any{migIndexModel{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyIndexAndExclusionDeclarations(&s, map[string][]string{"mig_name": {"payload"}}, map[string][]ExclusionConstraint{"mig_index_model": {{Name: "mig_exclude", Expressions: []string{"rank"}, Operators: []string{"="}, Method: "btree"}}}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(s)
	var round State
	if err := json.Unmarshal(data, &round); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, round) {
		t.Fatal("snapshot round trip changed")
	}
	ops, err := Diff(State{}, s)
	if err != nil {
		t.Fatal(err)
	}
	up, down, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`(lower(name)) COLLATE "C" DESC`, `INCLUDE ("payload")`, `"rank" ASC NULLS LAST`, `EXCLUDE USING btree ((rank) WITH =)`, `DROP CONSTRAINT "mig_exclude"`} {
		if !strings.Contains(up+down, part) {
			t.Fatalf("missing %s in %s", part, up+down)
		}
	}
	if ops, err := Diff(round, s); err != nil || len(ops) != 0 {
		t.Fatal(ops, err)
	}
	changed := s
	changed.Tables = append([]Table(nil), s.Tables...)
	changed.Tables[0].Indexes = append([]Index(nil), s.Tables[0].Indexes...)
	changed.Tables[0].Indexes[0].Include = nil
	if _, err := Diff(s, changed); err == nil {
		t.Fatal("changed index accepted without drop")
	}
	adjusted, _, _, _, err := declared(s, []Change{{Kind: "drop_index", Table: "mig_index_model", Name: "mig_name"}, {Kind: "drop_exclusion", Table: "mig_index_model", Name: "mig_exclude"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(adjusted.Tables[0].Indexes) != 1 || len(adjusted.Tables[0].Exclusions) != 0 {
		t.Fatal(adjusted)
	}
	indexOnly, _, _, _, err := declared(s, []Change{{Kind: "drop_index", Table: "mig_index_model", Name: "mig_name"}})
	if err != nil {
		t.Fatal(err)
	}
	if ops, err := Diff(indexOnly, changed); err != nil || len(ops) != 1 || ops[0].Kind != "create_index" {
		t.Fatal(ops, err)
	}
	replacement := s
	replacement.Tables = append([]Table(nil), s.Tables...)
	replacement.Tables[0].Exclusions = append([]ExclusionConstraint(nil), s.Tables[0].Exclusions...)
	replacement.Tables[0].Exclusions[0].Where = "rank > 0"
	if _, err := Diff(s, replacement); err == nil {
		t.Fatal("changed exclusion accepted without drop")
	}
	withoutExclusion, _, _, _, err := declared(s, []Change{{Kind: "drop_exclusion", Table: "mig_index_model", Name: "mig_exclude"}})
	if err != nil {
		t.Fatal(err)
	}
	if ops, err := Diff(withoutExclusion, replacement); err != nil || len(ops) != 1 || ops[0].Kind != "add_exclusion" {
		t.Fatal(ops, err)
	}
	d := Definition{Name: "migidx", Directory: t.TempDir(), Models: []any{migIndexModel{}}, IndexIncludes: map[string][]string{"mig_name": {"payload"}}, Exclusions: map[string][]ExclusionConstraint{"mig_index_model": {{Name: "mig_exclude", Expressions: []string{"rank"}, Operators: []string{"="}, Method: "btree"}}}}
	r, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.SQL, `INCLUDE ("payload")`) || !strings.Contains(r.SQL, `EXCLUDE USING btree`) {
		t.Fatal(r.SQL)
	}
	if r, err := Generate(d, Options{Check: true}); err != nil || r.Changed {
		t.Fatal(r, err)
	}
}

func TestMIG01PrimaryKeyChangePostgres(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	cfg := settings.Defaults()
	cfg.DatabaseURL = dsn
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	db.Exec(`DROP TABLE IF EXISTS mig_child, mig_parent CASCADE`)
	defer db.Exec(`DROP TABLE IF EXISTS mig_child, mig_parent CASCADE`)
	parent := Table{Name: "mig_parent", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true, Identity: true}, {Name: "code", Type: "text", NotNull: true}}}
	child := Table{Name: "mig_child", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true, Identity: true}, {Name: "parent_id", Type: "int64", NotNull: true}}, ForeignKeys: []ForeignKey{{Name: "mig_child_parent", Column: "parent_id", Table: "mig_parent", Reference: "id"}}}
	before := State{Tables: []Table{child, parent}}
	ops, err := Diff(State{}, before)
	if err != nil {
		t.Fatal(err)
	}
	sql, _, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(sql).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO mig_parent(code) VALUES ('a'),('b'); INSERT INTO mig_child(parent_id) VALUES (1),(2)`).Error; err != nil {
		t.Fatal(err)
	}
	key := Column{Name: "key", Type: "int64", Primary: true, NotNull: true, Identity: true}
	adjusted, prefix, suffix, _, err := declared(before, []Change{{Kind: "change_primary_key", Table: "mig_parent", PrimaryKey: []string{"key"}, Column: &key}})
	if err != nil {
		t.Fatal(err)
	}
	copyBefore, _ := json.Marshal(before)
	var after State
	if err := json.Unmarshal(copyBefore, &after); err != nil {
		t.Fatal(err)
	}
	after.Tables[1].Columns[0].Primary = false
	after.Tables[1].Columns[0].Identity = false
	after.Tables[1].Columns = append(after.Tables[1].Columns, key)
	after.Tables[1].Indexes = []Index{{Name: "mig_parent_old_id", Unique: true, Columns: []string{"id"}}}
	ops, err = Diff(adjusted, after)
	if err != nil {
		t.Fatal(err)
	}
	up, down, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(prefix + "\n" + up).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Raw(`SELECT count(*) FROM mig_child c JOIN mig_parent p ON c.parent_id=p.id WHERE p.key IS NOT NULL`).Scan(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := db.Exec(down + "\n" + suffix).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT count(*) FROM mig_child c JOIN mig_parent p ON c.parent_id=p.id`).Scan(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
	// Replace the key with an already populated column while preserving the FK.
	adjusted, prefix, suffix, _, err = declared(before, []Change{{Kind: "change_primary_key", Table: "mig_parent", PrimaryKey: []string{"code"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(copyBefore, &after); err != nil {
		t.Fatal(err)
	}
	after.Tables[1].Columns[0].Primary, after.Tables[1].Columns[0].Identity = false, false
	after.Tables[1].Columns[1].Primary = true
	after.Tables[1].Indexes = []Index{{Name: "mig_parent_old_id", Unique: true, Columns: []string{"id"}}}
	ops, err = Diff(adjusted, after)
	if err != nil {
		t.Fatal(err)
	}
	up, down, err = postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(prefix + "\n" + up).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT count(*) FROM mig_child c JOIN mig_parent p ON c.parent_id=p.id`).Scan(&count).Error; err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := db.Exec(down + "\n" + suffix).Error; err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := declared(before, []Change{{Kind: "change_primary_key", Table: "mig_parent", PrimaryKey: []string{"missing"}}}); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func TestMIG01AdvancedIndexesPostgres(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	cfg := settings.Defaults()
	cfg.DatabaseURL = dsn
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	db.Exec(`DROP TABLE IF EXISTS mig_index_model CASCADE`)
	defer db.Exec(`DROP TABLE IF EXISTS mig_index_model CASCADE`)
	s, err := Snapshot([]any{migIndexModel{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyIndexAndExclusionDeclarations(&s, map[string][]string{"mig_name": {"payload"}}, map[string][]ExclusionConstraint{"mig_index_model": {{Name: "mig_exclude", Expressions: []string{"rank"}, Operators: []string{"="}, Method: "btree"}}}); err != nil {
		t.Fatal(err)
	}
	ops, err := Diff(State{}, s)
	if err != nil {
		t.Fatal(err)
	}
	up, _, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(up).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO mig_index_model(name,rank,payload) VALUES ('Abc',1,'x')`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO mig_index_model(name,rank,payload) VALUES ('Def',1,'y')`).Error; err == nil {
		t.Fatal("exclusion did not reject duplicate rank")
	}
	var n int64
	if err := db.Raw(`SELECT count(*) FROM pg_indexes WHERE tablename='mig_index_model' AND indexdef LIKE '%INCLUDE (payload)%'`).Scan(&n).Error; err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestMIG01SerialKeyReplacementPostgres(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	cfg := settings.Defaults()
	cfg.DatabaseURL = dsn
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	db.Exec(`DROP TABLE IF EXISTS mig_serial CASCADE`)
	defer db.Exec(`DROP TABLE IF EXISTS mig_serial CASCADE`)
	before := State{Tables: []Table{{Name: "mig_serial", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true, Serial: true}, {Name: "code", Type: "text", NotNull: true}}}}}
	ops, err := Diff(State{}, before)
	if err != nil {
		t.Fatal(err)
	}
	up, _, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(up).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO mig_serial(code) VALUES ('a'),('b')`).Error; err != nil {
		t.Fatal(err)
	}
	_, up, down, _, err := declared(before, []Change{{Kind: "change_primary_key", Table: "mig_serial", PrimaryKey: []string{"code"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(up).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(down).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO mig_serial(code) VALUES ('c')`).Error; err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.Raw(`SELECT id FROM mig_serial WHERE code='c'`).Scan(&id).Error; err != nil || id != 3 {
		t.Fatal(id, err)
	}
}
