package pgsearch_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/pgsearch"
	"gorm.io/gorm"
)

type docMeta struct {
	Category string   `json:"category"`
	Tags     []string `json:"tags"`
	Author   struct {
		Role string `json:"role"`
	} `json:"author"`
}

type articleDoc struct {
	ID    int64                `gorm:"primaryKey"`
	Title string               `gorm:"not null"`
	Body  string               `gorm:"not null"`
	Meta  fields.JSON[docMeta] `gorm:"type:jsonb;not null"`
}

func (articleDoc) TableName() string { return "pgsearch_articles" }

func TestValidationAndPrefixQuery(t *testing.T) {
	if got := pgsearch.PrefixQuery(`PostgreSQL & "full-text"! (search):*`); got != "postgresql:* & full:* & text:* & search:*" {
		t.Fatalf("PrefixQuery = %q", got)
	}
	if got := pgsearch.PrefixQuery("!!! --- &&&"); got != "" {
		t.Fatalf("PrefixQuery on punctuation = %q, want empty", got)
	}

	// Validation rejects bad identifiers, empty vectors, conflicting vector fields, bad weights/modes/configs.
	v := pgsearch.Vector{Columns: []pgsearch.Column{{Name: "title"}}}
	if _, err := pgsearch.Match(v, "   ", pgsearch.Options{}); !errors.Is(err, pgsearch.ErrEmptyQuery) {
		t.Fatalf("empty query err = %v, want ErrEmptyQuery", err)
	}
	if _, err := pgsearch.Match(pgsearch.Vector{}, "go", pgsearch.Options{}); err == nil {
		t.Fatal("empty vector accepted")
	}
	if _, err := pgsearch.Match(pgsearch.Vector{TSVectorColumn: "tsv", Columns: []pgsearch.Column{{Name: "title"}}}, "go", pgsearch.Options{}); err == nil {
		t.Fatal("both TSVectorColumn and Columns accepted")
	}
	if _, err := pgsearch.Match(pgsearch.Vector{Columns: []pgsearch.Column{{Name: `title"; DROP TABLE x;--`}}}, "go", pgsearch.Options{}); err == nil {
		t.Fatal("SQL injection in column accepted")
	}
	if _, err := pgsearch.Match(v, "go", pgsearch.Options{Config: `english'; DROP TABLE x;--`}); err == nil {
		t.Fatal("SQL injection in config accepted")
	}
	if _, err := pgsearch.Match(pgsearch.Vector{Columns: []pgsearch.Column{{Name: "title", Weight: "Z"}}}, "go", pgsearch.Options{}); err == nil {
		t.Fatal("invalid weight accepted")
	}
	if _, err := pgsearch.Match(v, "go", pgsearch.Options{Mode: "raw"}); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if _, err := pgsearch.RankExpr(v, "go", pgsearch.Options{Normalization: -1}); err == nil {
		t.Fatal("negative normalization accepted")
	}
	if _, err := pgsearch.HeadlineExpr("body", "go", pgsearch.Options{}, pgsearch.HeadlineOptions{StartSel: "<b>, HighlightAll=true"}); err == nil {
		t.Fatal("option injection in StartSel accepted")
	}
	if _, err := pgsearch.JSONHasKey(`meta"; DROP TABLE x;--`, "category"); err == nil {
		t.Fatal("SQL injection in jsonb column accepted")
	}
	if _, err := pgsearch.JSONHasAnyKey("meta", nil); err == nil {
		t.Fatal("empty JSONHasAnyKey accepted")
	}
	if _, err := pgsearch.JSONPathEquals("meta", nil, "x"); err == nil {
		t.Fatal("empty JSONPathEquals accepted")
	}
}

func TestPostgreSQLFullTextAndJSONB(t *testing.T) {
	db := postgres.New(t)
	ctx := context.Background()

	// Create table with a generated tsvector column + GIN indexes on both tsvector and jsonb.
	ddl := `
		CREATE TABLE pgsearch_articles (
			id BIGSERIAL PRIMARY KEY,
			title TEXT NOT NULL,
			body TEXT NOT NULL,
			meta JSONB NOT NULL DEFAULT '{}'::jsonb,
			search_vec TSVECTOR GENERATED ALWAYS AS (
				setweight(to_tsvector('english', coalesce(title, '')), 'A') ||
				setweight(to_tsvector('english', coalesce(body, '')), 'B')
			) STORED
		);
		CREATE INDEX idx_pgsearch_articles_vec ON pgsearch_articles USING GIN (search_vec);
		CREATE INDEX idx_pgsearch_articles_meta ON pgsearch_articles USING GIN (meta);
	`
	if err := db.DB.WithContext(ctx).Exec(ddl).Error; err != nil {
		t.Fatal(err)
	}

	seed := []articleDoc{
		{
			Title: "PostgreSQL Full-Text Search Guide",
			Body:  "Learn how GIN indexes accelerate weighted tsvector queries in Go.",
			Meta: fields.NewJSON(docMeta{
				Category: "database",
				Tags:     []string{"postgres", "search"},
				Author: struct {
					Role string `json:"role"`
				}{Role: "maintainer"},
			}),
		},
		{
			Title: "Web Routing in Cicadel",
			Body:  "PostgreSQL backs the application while routes stay typed and fast.",
			Meta: fields.NewJSON(docMeta{
				Category: "http",
				Tags:     []string{"routing", "go"},
				Author: struct {
					Role string `json:"role"`
				}{Role: "contributor"},
			}),
		},
		{
			Title: "Draft Notes on Baking",
			Body:  "Sourdough starter needs flour, water, and patience.",
			Meta: fields.NewJSON(docMeta{
				Category: "misc",
				Tags:     []string{"bread"},
				Author: struct {
					Role string `json:"role"`
				}{Role: "guest"},
			}),
		},
	}
	if err := db.DB.WithContext(ctx).Create(&seed).Error; err != nil {
		t.Fatal(err)
	}

	// 1. Weighted computed vector + ranking: title hit ("PostgreSQL") outranks body-only hit.
	computedVec := pgsearch.Vector{
		Columns: []pgsearch.Column{
			{Name: "title", Weight: pgsearch.WeightA},
			{Name: "body", Weight: pgsearch.WeightB},
		},
	}
	searchScope, err := pgsearch.Search(computedVec, "postgresql", pgsearch.Options{
		Config:        "english",
		Mode:          pgsearch.ModeWebSearch,
		Normalization: 1,
	}, "id")
	if err != nil {
		t.Fatal(err)
	}
	var ranked []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(searchScope).Find(&ranked).Error; err != nil {
		t.Fatal(err)
	}
	if len(ranked) != 2 || ranked[0].Title != "PostgreSQL Full-Text Search Guide" {
		t.Fatalf("unexpected weighted ranking: %+v", ranked)
	}

	// 2. Stored/generated TSVectorColumn with websearch exclusion ("postgresql -routing").
	storedVec := pgsearch.Vector{TSVectorColumn: "search_vec"}
	exclScope, err := pgsearch.Match(storedVec, "postgresql -routing", pgsearch.Options{
		Config: "english",
		Mode:   pgsearch.ModeWebSearch,
	})
	if err != nil {
		t.Fatal(err)
	}
	var filtered []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(exclScope).Find(&filtered).Error; err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].ID != seed[0].ID {
		t.Fatalf("websearch exclusion got %+v", filtered)
	}

	// 3. Prefix search with hostile tsquery characters safely sanitized.
	prefixScope, err := pgsearch.Match(storedVec, "postgre' | (hack):* !", pgsearch.Options{
		Config: "english",
		Mode:   pgsearch.ModePrefix,
	})
	if err != nil {
		t.Fatal(err)
	}
	var prefixed []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(prefixScope).Find(&prefixed).Error; err != nil {
		t.Fatal(err)
	}
	if len(prefixed) != 0 {
		// "hack" is ANDed in prefix query, so no article has both postgre* and hack*.
		t.Fatalf("expected 0 results for ANDed prefix with hack, got %d", len(prefixed))
	}
	prefixGood, err := pgsearch.Match(storedVec, "postgre! ind", pgsearch.Options{
		Config: "english",
		Mode:   pgsearch.ModePrefix,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DB.WithContext(ctx).Scopes(prefixGood).Find(&prefixed).Error; err != nil {
		t.Fatal(err)
	}
	if len(prefixed) != 1 || prefixed[0].ID != seed[0].ID {
		t.Fatalf("prefix search got %+v", prefixed)
	}

	// 4. Headline generation with custom markers.
	headline, err := pgsearch.HeadlineExpr("body", "tsvector", pgsearch.Options{
		Config: "english",
		Mode:   pgsearch.ModePlain,
	}, pgsearch.HeadlineOptions{
		StartSel: "[[",
		StopSel:  "]]",
	})
	if err != nil {
		t.Fatal(err)
	}
	var snippet struct {
		ID      int64
		Snippet string
	}
	if err := db.DB.WithContext(ctx).
		Model(&articleDoc{}).
		Select("id, ? AS snippet", headline).
		Where("id = ?", seed[0].ID).
		Take(&snippet).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snippet.Snippet, "[[tsvector]]") {
		t.Fatalf("unexpected headline snippet: %q", snippet.Snippet)
	}

	// 5. JSONB scopes: JSONContains, JSONHasKey, JSONHasAnyKey, JSONHasAllKeys, JSONPathEquals.
	containsScope, err := pgsearch.JSONContains("meta", map[string]any{"tags": []string{"postgres"}})
	if err != nil {
		t.Fatal(err)
	}
	var jRows []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(containsScope).Find(&jRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(jRows) != 1 || jRows[0].ID != seed[0].ID {
		t.Fatalf("JSONContains got %+v", jRows)
	}

	hasKeyScope, err := pgsearch.JSONHasKey("meta", "category")
	if err != nil {
		t.Fatal(err)
	}
	var keyCount int64
	if err := db.DB.WithContext(ctx).Model(&articleDoc{}).Scopes(hasKeyScope).Count(&keyCount).Error; err != nil {
		t.Fatal(err)
	}
	if keyCount != 3 {
		t.Fatalf("JSONHasKey count = %d, want 3", keyCount)
	}

	hasAllScope, err := pgsearch.JSONHasAllKeys("meta", []string{"category", "tags", "author"})
	if err != nil {
		t.Fatal(err)
	}
	var allCount int64
	if err := db.DB.WithContext(ctx).Model(&articleDoc{}).Scopes(hasAllScope).Count(&allCount).Error; err != nil {
		t.Fatal(err)
	}
	if allCount != 3 {
		t.Fatalf("JSONHasAllKeys count = %d, want 3", allCount)
	}

	hasAnyScope, err := pgsearch.JSONHasAnyKey("meta", []string{"nonexistent", "tags"})
	if err != nil {
		t.Fatal(err)
	}
	var anyCount int64
	if err := db.DB.WithContext(ctx).Model(&articleDoc{}).Scopes(hasAnyScope).Count(&anyCount).Error; err != nil {
		t.Fatal(err)
	}
	if anyCount != 3 {
		t.Fatalf("JSONHasAnyKey count = %d, want 3", anyCount)
	}

	pathScope, err := pgsearch.JSONPathEquals("meta", []string{"author", "role"}, "maintainer")
	if err != nil {
		t.Fatal(err)
	}
	var pRows []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(pathScope).Find(&pRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(pRows) != 1 || pRows[0].ID != seed[0].ID {
		t.Fatalf("JSONPathEquals got %+v", pRows)
	}

	// 6. Phrase mode, cover-density ranking with custom weights, and JSONContainedBy.
	phraseScope, err := pgsearch.Search(storedVec, "full-text search", pgsearch.Options{
		Config:       "english",
		Mode:         pgsearch.ModePhrase,
		CoverDensity: true,
		RankWeights:  &[4]float32{0.1, 0.2, 0.4, 1.0},
	}, "id")
	if err != nil {
		t.Fatal(err)
	}
	var phrased []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(phraseScope).Find(&phrased).Error; err != nil {
		t.Fatal(err)
	}
	if len(phrased) != 1 || phrased[0].ID != seed[0].ID {
		t.Fatalf("ModePhrase + CoverDensity got %+v", phrased)
	}

	containedByScope, err := pgsearch.JSONContainedBy("meta", map[string]any{
		"category": "misc",
		"tags":     []string{"bread", "extra"},
		"author":   map[string]any{"role": "guest"},
		"unused":   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var contained []articleDoc
	if err := db.DB.WithContext(ctx).Scopes(containedByScope).Find(&contained).Error; err != nil {
		t.Fatal(err)
	}
	if len(contained) != 1 || contained[0].ID != seed[2].ID {
		t.Fatalf("JSONContainedBy got %+v", contained)
	}

	// 7. Context cancellation propagates cleanly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.DB.WithContext(cancelCtx).Scopes(searchScope).Find(&ranked).Error; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestGINIndexUsageExplain(t *testing.T) {
	db := postgres.New(t)
	ctx := t.Context()

	ddl := []string{
		`CREATE TABLE gin_docs (
			id BIGSERIAL PRIMARY KEY,
			title TEXT NOT NULL,
			meta JSONB NOT NULL DEFAULT '{}'::jsonb
		)`,
		`CREATE INDEX idx_gin_docs_meta ON gin_docs USING GIN (meta)`,
		`CREATE INDEX idx_gin_docs_tsv ON gin_docs USING GIN (to_tsvector('english'::regconfig, coalesce(title, '')))`,
		`INSERT INTO gin_docs (title, meta)
		 SELECT CASE WHEN g % 500 = 0 THEN 'cicadel postgres gin needle' ELSE 'ordinary filler document ' || g END,
		        CASE WHEN g % 500 = 0 THEN jsonb_build_object('needle', g, 'alpha', 1, 'beta', 2) ELSE jsonb_build_object('other', g) END
		 FROM generate_series(1, 5000) g`,
		`ANALYZE gin_docs`,
	}
	for _, stmt := range ddl {
		if err := db.DB.WithContext(ctx).Exec(stmt).Error; err != nil {
			t.Fatalf("setup %q: %v", stmt, err)
		}
	}

	explainPlan := func(name string, scope func(*gorm.DB) *gorm.DB) string {
		t.Helper()
		var lines []string
		err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL plan_cache_mode = force_generic_plan").Error; err != nil {
				return err
			}
			stmt := tx.Session(&gorm.Session{DryRun: true}).Table("gin_docs").Scopes(scope).Find(&[]struct{ ID int64 }{}).Statement
			rows, err := tx.Statement.ConnPool.QueryContext(ctx, "EXPLAIN "+stmt.SQL.String(), stmt.Vars...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return err
				}
				lines = append(lines, line)
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatalf("%s explain: %v", name, err)
		}
		return strings.Join(lines, "\n")
	}

	s1, err := pgsearch.JSONHasKey("meta", "needle")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := pgsearch.JSONHasAnyKey("meta", []string{"needle", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	s3, err := pgsearch.JSONHasAllKeys("meta", []string{"needle", "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	s4, err := pgsearch.Match(pgsearch.Vector{Columns: []pgsearch.Column{{Name: "title"}}}, "needle", pgsearch.Options{Config: "english"})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		scope func(*gorm.DB) *gorm.DB
	}{
		{"JSONHasKey", s1},
		{"JSONHasAnyKey", s2},
		{"JSONHasAllKeys", s3},
		{"MatchExpressionGIN", s4},
	} {
		plan := explainPlan(tc.name, tc.scope)
		if !strings.Contains(plan, "Index Scan") {
			t.Fatalf("%s did not use GIN index:\n%s", tc.name, plan)
		}
	}
}

func FuzzPrefixQuery(f *testing.F) {
	f.Add("hello world")
	f.Add("'; DROP TABLE users; --")
	f.Add("a & b | !c <-> d:* (e)")
	f.Add("日本語 café 123")
	f.Fuzz(func(t *testing.T, input string) {
		got := pgsearch.PrefixQuery(input)
		if strings.ContainsAny(got, "'\";()|!\\<>\r\n\x00") {
			t.Fatalf("PrefixQuery emitted unsafe characters: %q", got)
		}
	})
}
