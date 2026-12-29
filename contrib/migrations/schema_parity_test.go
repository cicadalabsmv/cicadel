package migrations

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
	"gorm.io/gorm"
)

type parityArticle struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	Title     string `gorm:"not null"`
	Status    string `gorm:"not null;default:draft"`
	Score     int32  `gorm:"not null;default:10"`
	Active    bool   `gorm:"not null;default:true"`
	Summary   *string
	CreatedAt time.Time `gorm:"not null;default:CURRENT_TIMESTAMP"`
}

func (parityArticle) TableName() string { return "parity_articles" }

type parityMissingTable struct {
	ID   int64  `gorm:"primaryKey"`
	Name string `gorm:"not null"`
}

func (parityMissingTable) TableName() string { return "parity_ghosts" }

type parityDriftedArticle struct {
	ID        int64  `gorm:"primaryKey;autoIncrement"`
	Title     string `gorm:"column:wrong_title_col;not null"`
	Status    string `gorm:"not null;default:published"`
	Score     string `gorm:"not null"`               // live column is integer -> column_type_mismatch
	Active    bool   `gorm:"not null;default:maybe"` // invalid GORM default
	Summary   string `gorm:"not null"`               // live column is NULL -> nullable_mismatch
	CreatedAt time.Time
}

func (parityDriftedArticle) TableName() string { return "parity_articles" }

type parityPointerNotNullDrift struct {
	ID    int64   `gorm:"primaryKey;autoIncrement"`
	Title *string // live column is NOT NULL -> nullable_mismatch
}

func (parityPointerNotNullDrift) TableName() string { return "parity_articles" }

type parityPKDrift struct {
	ID    int64  // missing primaryKey tag while live column is PRIMARY KEY
	Title string `gorm:"primaryKey;not null"` // marked primaryKey while live column is not PK
}

func (parityPKDrift) TableName() string { return "parity_articles" }

func openParityTestDB(t *testing.T, usePostgres bool) *gorm.DB {
	t.Helper()
	if usePostgres {
		return postgres.New(t).DB
	}
	s := settings.Defaults()
	s.DatabaseURL = ":memory:"
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { database.Close(db) })
	return db
}

func runSchemaParitySuite(t *testing.T, usePostgres bool) {
	ctx := t.Context()
	db := openParityTestDB(t, usePostgres)

	// 1. Apply recorded Cicadel migration for parityArticle on the target backend.
	d := Definition{
		Name:      "parity",
		Directory: t.TempDir(),
		Models:    []any{parityArticle{}},
	}
	if !usePostgres {
		d.Provider = "sqlite"
	}
	if _, err := Generate(d, Options{Name: "initial"}); err != nil {
		t.Fatalf("Generate migration: %v", err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatalf("Load catalog: %v", err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB(): %v", err)
	}
	if err := (Runner{DB: pool, Catalog: catalog}).Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatalf("Runner.Apply: %v", err)
	}

	// 2. Clean migrated model has ZERO parity findings (including nextval/serial PKs,
	//    'draft'::text / 'draft' defaults, boolean true/1, integer 10, CURRENT_TIMESTAMP).
	reg := []cicadel.RegisteredModel{
		{App: "parity", Model: cicadel.ModelOf[parityArticle]("article", "parity_articles")},
	}
	findings, err := CheckRegisteredSchemaParity(ctx, db, reg)
	if err != nil {
		t.Fatalf("CheckRegisteredSchemaParity clean: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected 0 findings on cleanly migrated table, got: %+v", findings)
	}

	// 3. Missing table is caught.
	missingFindings, err := CheckSchemaParity(ctx, db, []any{parityMissingTable{}})
	if err != nil {
		t.Fatalf("CheckSchemaParity missing table: %v", err)
	}
	if len(missingFindings) != 1 || missingFindings[0].Kind != SchemaMissingTable || missingFindings[0].Table != "parity_ghosts" {
		t.Fatalf("expected single missing_table finding, got: %+v", missingFindings)
	}

	// 4. Missing column (wrong gorm:"column:..."), default mismatch, column type mismatch,
	//    invalid GORM default, and NOT NULL vs NULL mismatch are all caught cleanly.
	driftFindings, err := CheckSchemaParity(ctx, db, []any{parityDriftedArticle{}})
	if err != nil {
		t.Fatalf("CheckSchemaParity drifted: %v", err)
	}
	byKey := map[string]SchemaFinding{}
	for _, f := range driftFindings {
		byKey[f.Kind+":"+f.Column] = f
	}
	for _, want := range []string{
		SchemaMissingColumn + ":wrong_title_col",
		SchemaDefaultMismatch + ":status",
		SchemaColumnTypeMismatch + ":score",
		SchemaInvalidGORMDefault + ":active",
		SchemaNullableMismatch + ":summary",
	} {
		if _, ok := byKey[want]; !ok {
			t.Errorf("missing expected finding %q; all findings: %+v", want, driftFindings)
		}
	}

	// 5. Pointer Go field on NOT NULL column is caught.
	ptrFindings, err := CheckSchemaParity(ctx, db, []any{parityPointerNotNullDrift{}})
	if err != nil {
		t.Fatalf("CheckSchemaParity pointer drift: %v", err)
	}
	var foundPtrNull bool
	for _, f := range ptrFindings {
		if f.Kind == SchemaNullableMismatch && f.Column == "title" && f.Expected == "NULL" && f.Actual == "NOT NULL" {
			foundPtrNull = true
		}
	}
	if !foundPtrNull {
		t.Fatalf("expected nullable_mismatch for *string on NOT NULL column, got: %+v", ptrFindings)
	}

	// 6. Primary key mismatches (both directions) are caught.
	pkFindings, err := CheckSchemaParity(ctx, db, []any{parityPKDrift{}})
	if err != nil {
		t.Fatalf("CheckSchemaParity PK drift: %v", err)
	}
	var foundIDPK, foundTitlePK bool
	for _, f := range pkFindings {
		if f.Kind == SchemaPrimaryKeyMismatch && f.Column == "id" {
			foundIDPK = true
		}
		if f.Kind == SchemaPrimaryKeyMismatch && f.Column == "title" {
			foundTitlePK = true
		}
	}
	if !foundIDPK || !foundTitlePK {
		t.Fatalf("expected primary_key_mismatch for both id and title, got: %+v", pkFindings)
	}

	// 7. Hand-written DDL with Postgres-style casts / SQLite native types does not false-positive.
	var ddl string
	if usePostgres {
		ddl = `CREATE TABLE parity_manual (
			id BIGSERIAL PRIMARY KEY,
			code VARCHAR(32) NOT NULL DEFAULT 'abc'::character varying,
			retries INTEGER NOT NULL DEFAULT 0,
			enabled BOOLEAN NOT NULL DEFAULT false,
			payload JSONB NOT NULL DEFAULT '{}'::jsonb
		)`
	} else {
		ddl = `CREATE TABLE parity_manual (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			code VARCHAR(32) NOT NULL DEFAULT 'abc',
			retries INTEGER NOT NULL DEFAULT 0,
			enabled BOOLEAN NOT NULL DEFAULT 0,
			payload TEXT NOT NULL DEFAULT '{}'
		)`
	}
	if _, err := pool.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("create parity_manual: %v", err)
	}
	manualFindings, err := CheckSchemaParity(ctx, db, []any{parityManualModel{}})
	if err != nil {
		t.Fatalf("CheckSchemaParity parity_manual: %v", err)
	}
	if len(manualFindings) != 0 {
		t.Fatalf("expected 0 findings on parity_manual (casts/serial normalization), got: %+v", manualFindings)
	}
}

type parityManualModel struct {
	ID      int64  `gorm:"primaryKey;autoIncrement"`
	Code    string `gorm:"size:32;not null;default:abc"`
	Retries int32  `gorm:"not null;default:0"`
	Enabled bool   `gorm:"not null;default:false"`
	Payload string `gorm:"type:jsonb;not null;default:'{}'::jsonb"`
}

func (parityManualModel) TableName() string { return "parity_manual" }

func TestCheckSchemaParitySQLite(t *testing.T) {
	runSchemaParitySuite(t, false)
}

func TestCheckSchemaParityPostgres(t *testing.T) {
	if os.Getenv("CICADEL_TEST_DATABASE_URL") == "" {
		t.Skip("set CICADEL_TEST_DATABASE_URL to run PostgreSQL schema parity tests")
	}
	runSchemaParitySuite(t, true)
}

func TestCheckSchemaParityInvalidGORMDefaults(t *testing.T) {
	db := openParityTestDB(t, false)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(t.Context(), `CREATE TABLE bad_defaults (
		id INTEGER PRIMARY KEY,
		n INTEGER NOT NULL DEFAULT 1,
		s TEXT NOT NULL DEFAULT 'ok',
		b INTEGER NOT NULL DEFAULT 1
	)`); err != nil {
		t.Fatal(err)
	}
	findings, err := CheckSchemaParity(t.Context(), db, []any{badDefaultsModel{}})
	if err != nil {
		t.Fatalf("CheckSchemaParity: %v", err)
	}
	if len(findings) != 3 {
		t.Fatalf("expected 3 invalid_gorm_default findings, got: %+v", findings)
	}
	for _, f := range findings {
		if f.Kind != SchemaInvalidGORMDefault {
			t.Errorf("expected %s, got %+v", SchemaInvalidGORMDefault, f)
		}
		if !strings.Contains(f.FixHint, "gorm:\"default:") {
			t.Errorf("expected actionable fix hint, got %q", f.FixHint)
		}
	}
}

type badDefaultsModel struct {
	ID int64  `gorm:"primaryKey"`
	N  int    `gorm:"not null;default:not_an_int"`
	S  string `gorm:"not null;default:'unclosed"`
	B  bool   `gorm:"not null;default:yes_please"`
}

func (badDefaultsModel) TableName() string { return "bad_defaults" }
