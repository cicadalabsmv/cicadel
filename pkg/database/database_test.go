package database

import (
	"context"
	"errors"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
	"os"
	"testing"
	"testing/fstest"
)

type author struct {
	ID   int64
	Name string
}

func (author) TableName() string { return "prototype_authors" }

type article struct {
	ID       int64
	Title    string
	AuthorID int64
	Author   author
}

func (article) TableName() string { return "prototype_articles" }
func TestPostgresWorkflow(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set CICADEL_TEST_DATABASE_URL to an isolated PostgreSQL database")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	ctx := context.Background()
	db, e := Open(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	pool, _ := db.DB()
	defer pool.Close()
	pool.Exec("DROP TABLE IF EXISTS prototype_articles, prototype_authors, cicadel_prototype_versions CASCADE")
	defer pool.Exec("DROP TABLE IF EXISTS prototype_articles, prototype_authors, cicadel_prototype_versions CASCADE")
	migrations := fstest.MapFS{"00001_initial.sql": {Data: []byte(`-- +goose Up
CREATE TABLE prototype_authors (id BIGSERIAL PRIMARY KEY, name TEXT UNIQUE NOT NULL);
CREATE TABLE prototype_articles (id BIGSERIAL PRIMARY KEY, title TEXT NOT NULL, author_id BIGINT NOT NULL REFERENCES prototype_authors(id));
-- +goose Down
DROP TABLE prototype_articles;
DROP TABLE prototype_authors;
`)}}
	// Separate providers race to apply the same migration, exercising advisory locking.
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- Migrate(ctx, pool, "prototype", migrations) }()
	}
	for range 2 {
		if e = <-results; e != nil {
			t.Fatal(e)
		}
	}
	a := author{Name: "Ada"}
	if e = db.WithContext(ctx).Create(&a).Error; e != nil {
		t.Fatal(e)
	}
	if e = db.WithContext(ctx).Create(&author{Name: "Ada"}).Error; !errors.Is(e, gorm.ErrDuplicatedKey) {
		t.Fatalf("expected duplicate constraint: %v", e)
	}
	sentinel := errors.New("rollback")
	e = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Create(&article{Title: "discarded", AuthorID: a.ID}).Error; e != nil {
			return e
		}
		return sentinel
	})
	if !errors.Is(e, sentinel) {
		t.Fatal(e)
	}
	var count int64
	db.Model(&article{}).Count(&count)
	if count != 0 {
		t.Fatal("transaction was not rolled back")
	}
	for _, title := range []string{"one", "two"} {
		if e = db.WithContext(ctx).Create(&article{Title: title, AuthorID: a.ID}).Error; e != nil {
			t.Fatal(e)
		}
	}
	var rows []article
	if e = db.WithContext(ctx).Preload("Author").Order("id").Limit(1).Offset(1).Find(&rows).Error; e != nil || len(rows) != 1 || rows[0].Title != "two" || rows[0].Author.Name != "Ada" {
		t.Fatalf("related pagination: %+v %v", rows, e)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if e = db.WithContext(cancelled).Find(&rows).Error; e == nil {
		t.Fatal("cancelled query succeeded")
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	dsn := os.Getenv("CICADEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires PostgreSQL")
	}
	s := settings.Defaults()
	s.DatabaseURL = dsn
	ctx := context.Background()
	db, e := Open(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	pool, _ := db.DB()
	defer pool.Close()
	pool.Exec("DROP TABLE IF EXISTS cicadel_failed_change, cicadel_failure_versions CASCADE")
	defer pool.Exec("DROP TABLE IF EXISTS cicadel_failed_change, cicadel_failure_versions CASCADE")
	source := fstest.MapFS{"00001_fail.sql": {Data: []byte("-- +goose Up\nCREATE TABLE cicadel_failed_change(id INT);\nSELECT 1/0;\n")}}
	if e = Migrate(ctx, pool, "failure", source); e == nil {
		t.Fatal("invalid migration succeeded")
	}
	var exists bool
	if e = pool.QueryRow("SELECT to_regclass('cicadel_failed_change') IS NOT NULL").Scan(&exists); e != nil || exists {
		t.Fatalf("partial schema survived: %v %v", exists, e)
	}
	p, e := Migrator(pool, "failure", source)
	if e != nil {
		t.Fatal(e)
	}
	version, e := p.GetDBVersion(ctx)
	if e != nil || version != 0 {
		t.Fatalf("failed version recorded: %d %v", version, e)
	}
}
