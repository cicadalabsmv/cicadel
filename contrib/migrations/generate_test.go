package migrations

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

type author struct {
	ID   int64  `gorm:"primaryKey"`
	Name string `gorm:"size:120;uniqueIndex"`
}

func (author) TableName() string { return "ym_authors" }

type note struct {
	ID       int64 `gorm:"primaryKey"`
	AuthorID int64
	Author   author `gorm:"constraint:OnDelete:CASCADE"`
	Body     string
}

func (note) TableName() string { return "ym_notes" }

type noteV2 struct {
	ID        int64 `gorm:"primaryKey"`
	AuthorID  int64
	Author    author `gorm:"constraint:OnDelete:CASCADE"`
	Body      string
	Published bool `gorm:"not null;default:false"`
}

func (noteV2) TableName() string { return "ym_notes" }

type noteV3 struct {
	ID        int64 `gorm:"primaryKey"`
	AuthorID  int64
	Author    author `gorm:"constraint:OnDelete:CASCADE"`
	Body      string `gorm:"uniqueIndex"`
	Published bool   `gorm:"not null;default:false"`
	Extra     string
}

func (noteV3) TableName() string { return "ym_notes" }
func definition(t *testing.T) Definition {
	t.Helper()
	return Definition{Name: "modeltest", Directory: filepath.Join(t.TempDir(), "migrations"), Models: []any{&author{}, &note{}}}
}

func TestGenerateHistory(t *testing.T) {
	d := definition(t)
	preview, err := Generate(d, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(d.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview wrote directory", err)
	}
	if _, err = Generate(d, Options{Check: true}); !errors.Is(err, ErrChanges) {
		t.Fatal(err)
	}
	first, err := Generate(d, Options{Name: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.SQL != first.SQL || first.Version != 1 {
		t.Fatal("nondeterministic initial migration")
	}
	if !strings.Contains(first.SQL, "FOREIGN KEY") || !strings.Contains(first.SQL, "CREATE UNIQUE INDEX") {
		t.Fatal(first.SQL)
	}
	d.Models = []any{&note{}, &author{}}
	same, err := Generate(d, Options{})
	if err != nil || same.Changed {
		t.Fatal(same, err)
	}
	d.Models = []any{&author{}, &noteV2{}}
	second, err := Generate(d, Options{Name: "published"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Version != 2 || !strings.Contains(second.SQL, `ADD COLUMN "published" BOOLEAN NOT NULL DEFAULT FALSE`) {
		t.Fatal(second.SQL)
	}
	if _, err = Generate(d, Options{Check: true}); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{&author{}, &note{}}
	if _, err = Generate(d, Options{}); err == nil {
		t.Fatal("allowed column removal")
	}
	data, err := os.ReadFile(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(first.Path, append(data, []byte("-- edit\n")...), 0644); err != nil {
		t.Fatal(err)
	}
	d.Models = []any{&author{}, &noteV2{}}
	if _, err = Generate(d, Options{}); err == nil {
		t.Fatal("accepted edited history")
	}
}

func TestDiffReportsFirstUnsupportedRemovalDeterministically(t *testing.T) {
	before, err := Snapshot([]any{&author{}, &note{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		_, err := Diff(before, State{})
		if err == nil || !strings.Contains(err.Error(), "ym_authors") {
			t.Fatal(err)
		}
	}
}
func TestRejectUnsupported(t *testing.T) {
	type expression struct {
		ID   int64
		Name string `gorm:"default:random()"`
	}
	type custom struct {
		ID    int64
		Value string `gorm:"type:hstore"`
	}
	type composite struct {
		A int64 `gorm:"primaryKey"`
		B int64 `gorm:"primaryKey"`
	}
	type partial struct {
		ID   int64
		Name string `gorm:"index:idx_partial,where:name != '' -- comment"`
	}
	for _, model := range []any{&expression{}, &custom{}, &partial{}} {
		d := definition(t)
		d.Models = []any{model}
		if _, err := Generate(d, Options{}); err == nil {
			t.Fatalf("accepted %T", model)
		}
		if _, err := os.Stat(d.Directory); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rejected model wrote directory")
		}
	}
	d := definition(t)
	d.Provider = "mysql"
	if _, err := Generate(d, Options{}); err == nil {
		t.Fatal("accepted mysql")
	}
	d = definition(t)
	if err := os.MkdirAll(d.Directory, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Directory, "00001_manual.sql"), []byte("-- +goose Up\nSELECT 1;"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(d, Options{}); err == nil {
		t.Fatal("adopted manual history")
	}
}
func TestLockDoesNotOverwrite(t *testing.T) {
	d := definition(t)
	os.MkdirAll(d.Directory, 0755)
	os.WriteFile(filepath.Join(d.Directory, ".cicadel-generation.lock"), nil, 0600)
	if _, err := Generate(d, Options{}); err == nil {
		t.Fatal("ignored lock")
	}
	entries, _ := os.ReadDir(d.Directory)
	if len(entries) != 1 {
		t.Fatal("created migration under lock")
	}
}
func TestPostgresGeneratedMigrations(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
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
	cleanup := func() { db.Exec("DROP TABLE IF EXISTS ym_notes, ym_authors, cicadel_modeltest_versions CASCADE") }
	cleanup()
	defer cleanup()
	d := definition(t)
	if _, err = Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	if err = legacyMigrate(ctx, pool, d.Name, os.DirFS(d.Directory)); err != nil {
		t.Fatal(err)
	}
	a := author{Name: "Ada"}
	if err = db.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	n := note{AuthorID: a.ID, Body: "preserved"}
	if err = db.Create(&n).Error; err != nil {
		t.Fatal(err)
	}
	d.Models = []any{&author{}, &noteV2{}}
	if _, err = Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	if err = legacyMigrate(ctx, pool, d.Name, os.DirFS(d.Directory)); err != nil {
		t.Fatal(err)
	}
	var upgraded noteV2
	if err = db.First(&upgraded, n.ID).Error; err != nil {
		t.Fatal(err)
	}
	if upgraded.Body != "preserved" || upgraded.Published {
		t.Fatal(upgraded)
	}
	if err = db.Create(&author{Name: "Ada"}).Error; err == nil {
		t.Fatal("unique index absent")
	}
	if err = db.Create(&noteV2{AuthorID: 999999}).Error; err == nil {
		t.Fatal("foreign key absent")
	}
	provider, err := legacyMigrator(pool, d.Name, os.DirFS(d.Directory))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasColumn(&noteV2{}, "Published") {
		t.Fatal("down failed")
	}
	if err = legacyMigrate(ctx, pool, d.Name, os.DirFS(d.Directory)); err != nil {
		t.Fatal(err)
	}
	if err = db.First(&upgraded, n.ID).Error; err != nil {
		t.Fatal(err)
	}
	// Adding a unique index over duplicate live data must roll back the entire
	// migration, including the earlier additive column in that same file.
	if err = db.Create(&noteV2{AuthorID: a.ID, Body: "preserved"}).Error; err != nil {
		t.Fatal(err)
	}
	d.Models = []any{&author{}, &noteV3{}}
	if _, err = Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	if err = legacyMigrate(ctx, pool, d.Name, os.DirFS(d.Directory)); err == nil {
		t.Fatal("accepted duplicate live data")
	}
	if db.Migrator().HasColumn(&noteV3{}, "Extra") {
		t.Fatal("failed migration was not rolled back")
	}
}
