package migrations

import (
	"context"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
	"os"
)

type m2mTag struct {
	ID    int64
	Name  string    `gorm:"size:40;uniqueIndex:ym_m2m_tags_name"`
	Posts []m2mPost `gorm:"many2many:ym_m2m_post_tags;constraint:OnDelete:CASCADE"`
}

func (m2mTag) TableName() string { return "ym_m2m_tags" }

type m2mPost struct {
	ID      int64
	Title   string
	Tags    []m2mTag  `gorm:"many2many:ym_m2m_post_tags;constraint:OnDelete:CASCADE"`
	Related []m2mPost `gorm:"many2many:ym_m2m_related"`
}

func (m2mPost) TableName() string { return "ym_m2m_posts" }

func tableNamed(t *testing.T, state State, name string) Table {
	t.Helper()
	for _, table := range state.Tables {
		if table.Name == name {
			return table
		}
	}
	t.Fatalf("missing table %s in %+v", name, state.Tables)
	return Table{}
}

func TestImplicitManyToManyJoinTables(t *testing.T) {
	state, err := Snapshot([]any{m2mTag{}, m2mPost{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Tables) != 4 {
		t.Fatalf("tables %+v", state.Tables)
	}
	join := tableNamed(t, state, "ym_m2m_post_tags")
	if len(join.Columns) != 2 || join.Columns[0].Name != "m2m_post_id" || join.Columns[1].Name != "m2m_tag_id" {
		t.Fatalf("join columns %+v", join.Columns)
	}
	for _, column := range join.Columns {
		if !column.Primary || !column.NotNull || column.Type != "int64" || column.Identity {
			t.Fatalf("join column %+v", column)
		}
	}
	if len(join.Indexes) != 1 || join.Indexes[0].Name != "idx_ym_m2m_post_tags_m2m_tag_id" || join.Indexes[0].Columns[0] != "m2m_tag_id" {
		t.Fatalf("join indexes %+v", join.Indexes)
	}
	if len(join.ForeignKeys) != 2 {
		t.Fatalf("join foreign keys %+v", join.ForeignKeys)
	}
	for _, fk := range join.ForeignKeys {
		if fk.OnDelete != "CASCADE" || fk.Reference != "id" {
			t.Fatalf("join foreign key %+v", fk)
		}
	}
	related := tableNamed(t, state, "ym_m2m_related")
	if related.Columns[0].Name != "m2m_post_id" || related.Columns[1].Name != "related_id" {
		t.Fatalf("self-referential join columns %+v", related.Columns)
	}
	for _, fk := range related.ForeignKeys {
		if fk.Table != "ym_m2m_posts" || fk.OnDelete != "" {
			t.Fatalf("self-referential foreign key %+v", fk)
		}
	}
	ops, err := Diff(State{}, state)
	if err != nil {
		t.Fatal(err)
	}
	up, down, err := postgresSQL(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		`CREATE TABLE "ym_m2m_post_tags"`,
		`PRIMARY KEY ("m2m_post_id", "m2m_tag_id")`,
		`CREATE INDEX "idx_ym_m2m_post_tags_m2m_tag_id" ON "ym_m2m_post_tags" ("m2m_tag_id")`,
		`REFERENCES "ym_m2m_tags" ("id") ON DELETE CASCADE`,
		`CREATE TABLE "ym_m2m_related"`,
	} {
		if !strings.Contains(up, fragment) {
			t.Errorf("up SQL lacks %s:\n%s", fragment, up)
		}
	}
	if !strings.Contains(down, `DROP TABLE "ym_m2m_post_tags"`) {
		t.Errorf("down SQL:\n%s", down)
	}
	// Registration order and the side declaring the relation do not matter.
	again, err := Snapshot([]any{m2mPost{}, m2mTag{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ops, err := Diff(state, again); err != nil || len(ops) != 0 {
		t.Fatalf("unstable snapshot: %v %v", ops, err)
	}
}

type m2mLooseTag struct {
	ID    int64
	Posts []m2mLoosePost `gorm:"many2many:ym_m2m_loose"`
}

func (m2mLooseTag) TableName() string { return "ym_m2m_loose_tags" }

type m2mLoosePost struct {
	ID   int64
	Tags []m2mLooseTag `gorm:"many2many:ym_m2m_loose;constraint:OnDelete:CASCADE"`
}

func (m2mLoosePost) TableName() string { return "ym_m2m_loose_posts" }

type m2mExplicitJoin struct {
	PostID    int64 `gorm:"primaryKey"`
	TagID     int64 `gorm:"primaryKey"`
	CreatedBy string
}

func (m2mExplicitJoin) TableName() string { return "ym_m2m_explicit" }

type m2mExplicitPost struct {
	ID   int64
	Tags []m2mExplicitTag `gorm:"many2many:ym_m2m_explicit;joinForeignKey:PostID;joinReferences:TagID"`
}

func (m2mExplicitPost) TableName() string { return "ym_m2m_explicit_posts" }

type m2mExplicitTag struct{ ID int64 }

func (m2mExplicitTag) TableName() string { return "ym_m2m_explicit_tags" }

type m2mOrphanPost struct {
	ID   int64
	Tags []m2mExplicitTag `gorm:"many2many:ym_m2m_orphan"`
}

func (m2mOrphanPost) TableName() string { return "ym_m2m_orphan_posts" }

func TestImplicitManyToManyBoundaries(t *testing.T) {
	if _, err := Snapshot([]any{m2mLooseTag{}, m2mLoosePost{}}, nil); err == nil || !strings.Contains(err.Error(), "declare different join tables ym_m2m_loose") {
		t.Fatalf("disagreeing sides: %v", err)
	}
	state, err := Snapshot([]any{m2mExplicitJoin{}, m2mExplicitPost{}, m2mExplicitTag{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	explicit := tableNamed(t, state, "ym_m2m_explicit")
	if len(explicit.Columns) != 3 || len(explicit.Indexes) != 0 {
		t.Fatalf("an explicit join model must take precedence: %+v", explicit)
	}
	if _, err := Snapshot([]any{m2mOrphanPost{}}, nil); err == nil || !strings.Contains(err.Error(), "register referenced table ym_m2m_explicit_tags") {
		t.Fatalf("unregistered target: %v", err)
	}
	// The other side lives in a recorded dependency app.
	tags, err := Snapshot([]any{m2mExplicitTag{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cross, err := SnapshotWithReferences([]any{m2mOrphanPost{}}, nil, []ReferenceState{{Ref: Ref{App: "tags", Version: 1}, Tables: tags.Tables}})
	if err != nil {
		t.Fatal(err)
	}
	join := tableNamed(t, cross, "ym_m2m_orphan")
	if len(join.ForeignKeys) != 2 {
		t.Fatalf("cross-app join keys %+v", join.ForeignKeys)
	}
	owned := append(tags.Tables, Table{Name: "ym_m2m_orphan", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}}})
	if _, err := SnapshotWithReferences([]any{m2mOrphanPost{}}, nil, []ReferenceState{{Ref: Ref{App: "tags", Version: 1}, Tables: owned}}); err == nil || !strings.Contains(err.Error(), "recorded by another app") {
		t.Fatalf("join table owned elsewhere: %v", err)
	}
}

func TestPostgresImplicitManyToMany(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_m2m_post_tags,ym_m2m_related,ym_m2m_posts,ym_m2m_tags,cicadel_m2m_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='m2m'")
	}
	cleanup()
	defer cleanup()
	d := Definition{Name: "m2m", Directory: t.TempDir(), Models: []any{m2mPost{}, m2mTag{}}}
	if result, err := Generate(d, Options{Name: "initial"}); err != nil || !result.Changed {
		t.Fatal(result, err)
	}
	if result, err := Generate(d, Options{Name: "noop"}); err != nil || result.Changed {
		t.Fatalf("unchanged models generated a migration: %+v %v", result, err)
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
	s := settings.Defaults()
	s.DatabaseURL = os.Getenv("CICADEL_TEST_DATABASE_URL")
	db, err := database.Open(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}
	db = db.Session(&gorm.Session{Context: ctx})
	golang, sql := m2mTag{Name: "go"}, m2mTag{Name: "sql"}
	post := m2mPost{Title: "Joins", Tags: []m2mTag{golang, sql}}
	if err := db.Create(&post).Error; err != nil {
		t.Fatal(err)
	}
	other := m2mPost{Title: "Other", Related: []m2mPost{post}}
	if err := db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	var loaded m2mTag
	if err := db.Preload("Posts").Where("name = ?", "go").First(&loaded).Error; err != nil || len(loaded.Posts) != 1 || loaded.Posts[0].Title != "Joins" {
		t.Fatalf("reverse side: %+v %v", loaded, err)
	}
	if n := db.Model(&post).Association("Tags").Count(); n != 2 {
		t.Fatalf("association count %d", n)
	}
	if _, err := pool.Exec("INSERT INTO ym_m2m_post_tags(m2m_post_id,m2m_tag_id) VALUES($1,999)", post.ID); err == nil {
		t.Fatal("join row accepted an unknown tag")
	}
	if _, err := pool.Exec("INSERT INTO ym_m2m_post_tags(m2m_post_id,m2m_tag_id) SELECT m2m_post_id,m2m_tag_id FROM ym_m2m_post_tags LIMIT 1"); err == nil {
		t.Fatal("duplicate join row accepted")
	}
	if _, err := pool.Exec("DELETE FROM ym_m2m_tags WHERE name='sql'"); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow("SELECT count(*) FROM ym_m2m_post_tags").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("cascade left %d join rows: %v", rows, err)
	}
	if _, err := pool.Exec("DELETE FROM ym_m2m_posts WHERE id=$1", post.ID); err == nil {
		t.Fatal("related posts lost their non-cascading foreign key")
	}
	if err := runner.Apply(ctx, ApplyOptions{Targets: map[string]int64{"m2m": 0}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := pool.QueryRow("SELECT to_regclass('ym_m2m_post_tags') IS NOT NULL").Scan(&exists); err != nil || exists {
		t.Fatalf("rollback kept the join table: %v", err)
	}
}

type m2mUUIDGroup struct {
	ID      fields.UUID     `gorm:"primaryKey"`
	Members []m2mUUIDMember `gorm:"many2many:ym_m2m_memberships"`
}

func (m2mUUIDGroup) TableName() string { return "ym_m2m_groups" }

type m2mUUIDMember struct {
	ID fields.UUID `gorm:"primaryKey"`
}

func (m2mUUIDMember) TableName() string { return "ym_m2m_members" }

type m2mTagV2 struct {
	ID   int64
	Name string `gorm:"size:40;uniqueIndex:ym_m2m_tags_name"`
}

func (m2mTagV2) TableName() string { return "ym_m2m_tags" }

type m2mPostV2 struct {
	ID      int64
	Title   string
	Related []m2mPostV2 `gorm:"many2many:ym_m2m_related"`
}

func (m2mPostV2) TableName() string { return "ym_m2m_posts" }

func TestImplicitManyToManyKeysAndRemoval(t *testing.T) {
	state, err := Snapshot([]any{m2mUUIDGroup{}, m2mUUIDMember{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	join := tableNamed(t, state, "ym_m2m_memberships")
	for _, column := range join.Columns {
		if !column.Primary || column.Custom == nil || column.Custom.SQL != "uuid" {
			t.Fatalf("uuid join column %+v", column)
		}
	}
	before, err := Snapshot([]any{m2mPost{}, m2mTag{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Snapshot([]any{m2mPostV2{}, m2mTagV2{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Removing the relation removes its join table, which loses data and so
	// needs an explicit drop_table declaration.
	if _, err := Diff(before, after); err == nil || !strings.Contains(err.Error(), "ym_m2m_post_tags") {
		t.Fatalf("join table removal without a declaration: %v", err)
	}
}
