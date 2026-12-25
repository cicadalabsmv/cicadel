package migrations

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestGeneratedName(t *testing.T) {
	for _, n := range []int{1, 63} {
		name := strings.Repeat("a", n)
		if generatedName(name) != name {
			t.Fatalf("changed %d-byte name", n)
		}
	}
	long := strings.Repeat("a", 64)
	if got := generatedName(long); len(got) != 63 || got == long || got != generatedName(long) {
		t.Fatalf("unstable shortening: %q", got)
	}
	if generatedName(long) == generatedName(long+"b") {
		t.Fatal("distinct full names collided")
	}
	unicodeName := strings.Repeat("é", 40)
	if got := generatedName(unicodeName); len(got) > 63 || !utf8.ValidString(got) {
		t.Fatalf("invalid UTF-8 boundary: %q", got)
	}
	r := &nameRegistry{}
	if err := r.add("relations", generatedName(long), "index from first column"); err != nil {
		t.Fatal(err)
	}
	if err := r.add("relations", generatedName(long), "explicit table"); err == nil || !strings.Contains(err.Error(), "first column") || !strings.Contains(err.Error(), "explicit table") {
		t.Fatalf("missing collision sources: %v", err)
	}
	if err := r.add("constraints:other", generatedName(long), "another table"); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedNameCollisionWithExplicitIndex(t *testing.T) {
	table := Table{Name: "name_collision", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}}}
	table.Indexes = []Index{{Name: primaryName(table.Name), Columns: []string{"id"}}}
	if err := (State{Tables: []Table{table}}).validateGenerated(); err == nil || !strings.Contains(err.Error(), "primary key of name_collision") || !strings.Contains(err.Error(), "index name_collision") {
		t.Fatalf("missing both collision sources: %v", err)
	}
	if err := validIdentifier(strings.Repeat("x", 64)); err == nil || !strings.Contains(err.Error(), "64 bytes") {
		t.Fatalf("overlong explicit name was accepted: %v", err)
	}
}

type explicitLongJoin struct {
	ID   int64         `gorm:"primaryKey"`
	Tags []longNameTag `gorm:"many2many:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
}

func TestExplicitLongJoinNameRejected(t *testing.T) {
	_, err := Snapshot([]any{&explicitLongJoin{}, &longNameTag{}}, nil)
	if err == nil || !strings.Contains(err.Error(), "explicit many-to-many join table") || !strings.Contains(err.Error(), "64 bytes") {
		t.Fatalf("overlong explicit join name accepted: %v", err)
	}
}

type longNameParent struct {
	ID    int64         `gorm:"primaryKey;autoIncrement"`
	Code  string        `gorm:"uniqueIndex;check:code <> ''"`
	Token string        `gorm:"unique"`
	Tags  []longNameTag `gorm:"many2many:mig06_join_long_names"`
}

func (longNameParent) TableName() string { return "mig06_parent_" + strings.Repeat("a", 49) }

type longNameChild struct {
	ID       int64          `gorm:"primaryKey;autoIncrement"`
	ParentID int64          `gorm:"index"`
	Parent   longNameParent `gorm:"foreignKey:ParentID"`
}

func (longNameChild) TableName() string { return "mig06_child_" + strings.Repeat("b", 50) }

type longNameTag struct {
	ID int64 `gorm:"primaryKey;autoIncrement"`
}

func (longNameTag) TableName() string { return "mig06_tag_" + strings.Repeat("c", 51) }

func TestGeneratedLongNamesPostgres(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	state, err := Snapshot([]any{&longNameParent{}, &longNameChild{}, &longNameTag{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundKinds := map[string]bool{}
	for _, table := range state.Tables {
		if primaryName(table.Name) != table.Name+"_pkey" {
			foundKinds["primary"] = true
		}
		if len(primaryName(table.Name)) > 63 {
			t.Fatal("long primary key")
		}
		for _, col := range table.Columns {
			if col.Identity && len(sequenceName(table.Name, col.Name)) > 63 {
				t.Fatal("long sequence")
			}
			if col.Identity && sequenceName(table.Name, col.Name) != table.Name+"_"+col.Name+"_seq" {
				foundKinds["sequence"] = true
			}
		}
		for _, index := range table.Indexes {
			if len(index.Name) > 63 {
				t.Fatal(index.Name)
			}
			if table.Name == (longNameParent{}).TableName() && index.Name == generatedName("idx_"+table.Name+"_code") {
				foundKinds["index"] = true
			}
			if table.Name == (longNameParent{}).TableName() && index.Name == generatedName("uni_"+table.Name+"_token") {
				foundKinds["unique"] = true
			}
		}
		for _, fk := range table.ForeignKeys {
			if len(fk.Name) > 63 {
				t.Fatal(fk.Name)
			}
			if table.Name == (longNameChild{}).TableName() && fk.Name == generatedName("fk_"+table.Name+"_parent") {
				foundKinds["foreign_key"] = true
			}
		}
		for _, check := range table.Checks {
			if len(check.Name) > 63 {
				t.Fatal(check.Name)
			}
			if table.Name == (longNameParent{}).TableName() && check.Name == generatedName("chk_"+table.Name+"_code") {
				foundKinds["check"] = true
			}
		}
		if table.Name == "mig06_join_long_names" {
			foundKinds["join"] = true
		}
	}
	for _, kind := range []string{"primary", "sequence", "index", "unique", "foreign_key", "check", "join"} {
		if !foundKinds[kind] {
			t.Errorf("generated %s name not exercised", kind)
		}
	}
	ctx := context.Background()
	s := settings.Defaults()
	s.DatabaseURL = dsn
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	if _, err := pool.ExecContext(ctx, "DROP TABLE IF EXISTS cicadel_mig06names_versions"); err != nil {
		t.Fatal(err)
	}
	for _, table := range state.Tables {
		if _, err := pool.ExecContext(ctx, "DROP TABLE IF EXISTS "+quote(table.Name)+" CASCADE"); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		for _, table := range state.Tables {
			pool.ExecContext(ctx, "DROP TABLE IF EXISTS "+quote(table.Name)+" CASCADE")
		}
	}()
	d := Definition{Name: "mig06names", Directory: t.TempDir(), Models: []any{&longNameParent{}, &longNameChild{}, &longNameTag{}}}
	if _, err := Generate(d, Options{Name: "initial"}); err != nil {
		t.Fatal(err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	runner := Runner{pool, catalog}
	if err := runner.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range state.Tables {
		var found string
		if err := pool.QueryRowContext(ctx, "SELECT relname FROM pg_class WHERE relname=$1", primaryName(table.Name)).Scan(&found); err != nil {
			t.Fatal(err)
		}
		for _, col := range table.Columns {
			if col.Identity || col.Serial {
				if err := pool.QueryRowContext(ctx, "SELECT relname FROM pg_class WHERE relname=$1", sequenceName(table.Name, col.Name)).Scan(&found); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, index := range table.Indexes {
			if err := pool.QueryRowContext(ctx, "SELECT relname FROM pg_class WHERE relname=$1", index.Name).Scan(&found); err != nil {
				t.Fatal(err)
			}
		}
		for _, fk := range table.ForeignKeys {
			if err := pool.QueryRowContext(ctx, "SELECT conname FROM pg_constraint WHERE conname=$1 AND conrelid=$2::regclass", fk.Name, table.Name).Scan(&found); err != nil {
				t.Fatal(err)
			}
		}
		for _, check := range table.Checks {
			if err := pool.QueryRowContext(ctx, "SELECT conname FROM pg_constraint WHERE conname=$1 AND conrelid=$2::regclass", check.Name, table.Name).Scan(&found); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := runner.Apply(ctx, ApplyOptions{Targets: map[string]int64{"mig06names": 0}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	if err := runner.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
