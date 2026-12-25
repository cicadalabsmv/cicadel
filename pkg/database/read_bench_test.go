package database_test

import (
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/internal/gormquery"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
)

type benchAuthor struct {
	ID             int64
	Name, Username string
	CreatedAt      time.Time
}

type benchChirp struct {
	ID, AuthorID         int64
	Body                 string
	CreatedAt, UpdatedAt time.Time
	Author               benchAuthor
}

func scanChirp(row pgx.CollectableRow) (benchChirp, error) {
	var c benchChirp
	err := row.Scan(&c.ID, &c.AuthorID, &c.Body, &c.CreatedAt, &c.UpdatedAt,
		&c.Author.ID, &c.Author.Name, &c.Author.Username, &c.Author.CreatedAt)
	return c, err
}

func BenchmarkChirps(b *testing.B) {
	f := postgres.New(b)
	if _, err := f.SQL.ExecContext(b.Context(), `
		CREATE TABLE bench_authors (id bigint PRIMARY KEY, name text, username text, created_at timestamptz);
		CREATE TABLE bench_chirps (id bigint PRIMARY KEY, author_id bigint REFERENCES bench_authors,
			body text, created_at timestamptz, updated_at timestamptz);
		INSERT INTO bench_authors SELECT i, 'Author ' || i, 'user' || i, now() FROM generate_series(1,10) i;
		INSERT INTO bench_chirps SELECT i, 1 + i % 10, 'Chirp ' || i, now(), now() FROM generate_series(1,200) i;
		ANALYZE bench_authors;
		ANALYZE bench_chirps`); err != nil {
		b.Fatal(err)
	}
	s := settings.Defaults()
	s.DatabaseURL = f.URL
	db, err := database.Open(b.Context(), s)
	if err != nil {
		b.Fatal(err)
	}
	defer database.Close(db)

	const list = `SELECT c.id, c.author_id, c.body, c.created_at, c.updated_at,
		a.id, a.name, a.username, a.created_at FROM bench_chirps c
		LEFT JOIN bench_authors a ON c.author_id = a.id ORDER BY c.id DESC LIMIT $1`
	for _, name := range []string{"GORM", "GORMMinimal", "PGX"} {
		b.Run(name, func(b *testing.B) {
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				var rows []benchChirp
				var err error
				if name == "PGX" {
					rows, err = database.Query(ctx, db, list, scanChirp, 20)
				} else {
					var q *gorm.DB
					if name == "GORM" {
						q = db.WithContext(ctx).Model(&benchChirp{})
					} else {
						q = gormquery.New(ctx, db).Model(&benchChirp{})
					}
					rows = make([]benchChirp, 0, 20)
					err = q.Joins("Author").Order("bench_chirps.id DESC").Limit(20).Find(&rows).Error
				}
				if err != nil || len(rows) != 20 || rows[0].ID != 200 || rows[19].Author.Username != "user2" {
					b.Fatalf("got %d chirps, err = %v", len(rows), err)
				}
			}
		})
	}
}
