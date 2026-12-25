package inspectdb_test

import (
	"context"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/inspectdb"
)

func TestInspectAndGeneratePostgresLegacySchema(t *testing.T) {
	fixture := postgres.New(t)
	ctx := t.Context()

	ddl := `
CREATE TYPE legacy_status AS ENUM ('draft', 'published', 'archived');
CREATE DOMAIN positive_cents AS integer CHECK (VALUE >= 0);

CREATE TABLE river_job (id BIGSERIAL PRIMARY KEY);
CREATE TABLE cicadel_migrations (id BIGSERIAL PRIMARY KEY);

CREATE TABLE legacy_authors (
	id BIGSERIAL PRIMARY KEY,
	external_id UUID NOT NULL DEFAULT gen_random_uuid(),
	name VARCHAR(120) NOT NULL,
	email TEXT NOT NULL,
	bio TEXT,
	balance NUMERIC(12,2) NOT NULL DEFAULT 0,
	metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
	legacy_payload JSON,
	score_ids BIGINT[],
	tags TEXT[],
	avatar BYTEA,
	active BOOLEAN NOT NULL DEFAULT true,
	status legacy_status NOT NULL DEFAULT 'draft',
	cents positive_cents NOT NULL DEFAULT 0,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	deleted_at TIMESTAMPTZ,
	CONSTRAINT legacy_authors_name_nonempty CHECK (length(name) > 0),
	CONSTRAINT legacy_authors_email_deferrable UNIQUE (email) DEFERRABLE INITIALLY DEFERRED
);
COMMENT ON TABLE legacy_authors IS 'Legacy author directory';
COMMENT ON COLUMN legacy_authors.bio IS 'Optional biography text';

CREATE UNIQUE INDEX idx_legacy_authors_active_email ON legacy_authors (email) WHERE deleted_at IS NULL;
CREATE INDEX idx_legacy_authors_metadata_gin ON legacy_authors USING gin (metadata);
CREATE INDEX idx_legacy_authors_lower_email ON legacy_authors (lower(email));

CREATE TABLE legacy_articles (
	id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	author_id BIGINT NOT NULL REFERENCES legacy_authors(id) ON DELETE CASCADE,
	parent_id BIGINT REFERENCES legacy_articles(id) ON DELETE SET NULL,
	title TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'post',
	"select" BOOLEAN NOT NULL DEFAULT false,
	search_doc TSVECTOR,
	slug_upper TEXT GENERATED ALWAYS AS (upper(title)) STORED,
	published_on DATE
);

CREATE TABLE legacy_memberships (
	org_id BIGINT NOT NULL,
	author_id BIGINT NOT NULL REFERENCES legacy_authors(id) ON DELETE CASCADE,
	role TEXT NOT NULL,
	PRIMARY KEY (org_id, author_id)
);

CREATE TABLE legacy_audit_events (
	payload TEXT NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE VIEW legacy_active_authors AS
	SELECT id, name, email FROM legacy_authors WHERE active = true;

CREATE MATERIALIZED VIEW legacy_author_counts AS
	SELECT active, count(*) AS total FROM legacy_authors GROUP BY active;
`
	if err := fixture.DB.WithContext(ctx).Exec(ddl).Error; err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}

	// Default inspection excludes internal tables and views.
	s, err := inspectdb.Inspect(ctx, fixture.DB, inspectdb.Config{})
	if err != nil {
		t.Fatalf("Inspect default: %v", err)
	}
	if s.Name != "public" || s.ServerVersion == "" {
		t.Fatalf("unexpected schema header: %+v", s)
	}
	if len(s.Enums) != 1 || s.Enums[0].Name != "legacy_status" || !slices.Equal(s.Enums[0].Values, []string{"draft", "published", "archived"}) {
		t.Fatalf("unexpected enums: %+v", s.Enums)
	}
	var names []string
	for _, tbl := range s.Tables {
		names = append(names, tbl.Name)
	}
	if slices.Contains(names, "river_job") || slices.Contains(names, "cicadel_migrations") {
		t.Fatalf("internal tables leaked into default inspect: %v", names)
	}
	if slices.Contains(names, "legacy_active_authors") || slices.Contains(names, "legacy_author_counts") {
		t.Fatalf("views leaked into default inspect: %v", names)
	}
	wantTables := []string{"legacy_articles", "legacy_audit_events", "legacy_authors", "legacy_memberships"}
	if !slices.Equal(names, wantTables) {
		t.Fatalf("got tables %v, want %v", names, wantTables)
	}

	// Full inspection including views.
	full, err := inspectdb.Inspect(ctx, fixture.DB, inspectdb.Config{IncludeViews: true})
	if err != nil {
		t.Fatalf("Inspect with views: %v", err)
	}
	out, err := inspectdb.Generate(full, inspectdb.GenerateOptions{
		Package:      "legacy",
		IncludeViews: true,
		EmitRegistry: true,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	src := string(out.Source)

	// Deterministic generation: running Generate twice produces identical bytes.
	out2, err := inspectdb.Generate(full, inspectdb.GenerateOptions{
		Package:      "legacy",
		IncludeViews: true,
		EmitRegistry: true,
	})
	if err != nil || string(out2.Source) != src {
		t.Fatalf("Generate is not deterministic")
	}

	// Verify expected Go types, Cicadel fields, GORM tags and review comments.
	// Collapse runs of whitespace per line so gofmt struct-column padding does not affect substring checks.
	var normLines []string
	for _, line := range strings.Split(src, "\n") {
		normLines = append(normLines, strings.Join(strings.Fields(line), " "))
	}
	normSrc := strings.Join(normLines, "\n")
	for _, want := range []string{
		"package legacy",
		`"github.com/cicadalabsmv/cicadel/pkg/fields"`,
		`"gorm.io/gorm"`,
		"type LegacyAuthor struct {",
		"ExternalID fields.UUID",
		"Balance fields.Decimal",
		"type:numeric(12,2)",
		"Metadata fields.JSON[map[string]any]",
		"ScoreIDs *fields.Int64Array",
		"Tags *fields.TextArray",
		"DeletedAt gorm.DeletedAt",
		"type:gin",
		"option:DEFERRABLE INITIALLY DEFERRED",
		"func (LegacyAuthor) TableName() string { return \"legacy_authors\" }",
		"type LegacyArticle struct {",
		"Author LegacyAuthor `gorm:\"foreignKey:AuthorID;references:ID;constraint:OnDelete:CASCADE\"`",
		"Parent *LegacyArticle `gorm:\"foreignKey:ParentID;references:ID;constraint:OnDelete:SET NULL\"`",
		"SlugUpper *string `gorm:\"column:slug_upper;->\"`",
		"type LegacyActiveAuthor struct {",
		"func Models() []cicadel.Model",
	} {
		if !strings.Contains(normSrc, want) {
			t.Errorf("generated source missing %q\n--- source ---\n%s", want, src)
		}
	}

	// Verify all important diagnostics were emitted.
	codes := map[string]bool{}
	for _, d := range out.Diagnostics {
		codes[d.Code] = true
	}
	for _, wantCode := range []string{
		"enum_type",
		"domain_type",
		"unmapped_type",
		"expression_index",
		"check_constraint",
		"composite_primary_key",
		"missing_primary_key",
		"generated_column",
		"read_only_view",
		"json_type",
	} {
		if !codes[wantCode] {
			t.Errorf("missing expected diagnostic code %q; got %v", wantCode, out.Diagnostics)
		}
	}

	// Compile the generated Go file against this checkout to prove it is valid,
	// type-checked Go code!
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	goMod := "module example.com/inspectcheck\n\ngo 1.26.12\n\nrequire github.com/cicadalabsmv/cicadel v0.0.0\n\nreplace github.com/cicadalabsmv/cicadel => " + root + "\n"
	for _, name := range []string{"accounts", "formsets", "migrations", "querygen"} {
		goMod += "replace github.com/cicadalabsmv/cicadel/contrib/" + name + " => " + filepath.Join(root, "contrib", name) + "\n"
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(tmpDir, "legacy")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "models.go"), out.Source, 0o644); err != nil {
		t.Fatal(err)
	}
	testFile := `package legacy

import (
	"testing"
	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/inspectdb"
)

func TestGeneratedModelsRegisterAndParse(t *testing.T) {
	models, err := cicadel.ModelRegistry([]cicadel.App{{Name: "legacy", Models: Models()}})
	if err != nil {
		t.Fatalf("ModelRegistry: %v", err)
	}
	reports, err := inspectdb.InspectModels(t.Context(), models, nil, "")
	if err != nil {
		t.Fatalf("InspectModels: %v", err)
	}
	if len(reports) != 4 {
		t.Fatalf("got %d model reports, want 4", len(reports))
	}
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "models_test.go"), []byte(testFile), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, goArgs := range [][]string{{"mod", "tidy"}, {"test", "./..."}} {
		cmd := exec.CommandContext(ctx, "go", goArgs...)
		cmd.Dir = tmpDir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if combined, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v on generated models failed: %v\n%s\n--- generated ---\n%s", goArgs, err, combined, src)
		}
	}

	// Table filtering and error paths.
	subset, err := inspectdb.Inspect(ctx, fixture.DB, inspectdb.Config{Tables: []string{"legacy_authors", "river_job"}})
	if err != nil {
		t.Fatalf("Inspect table subset: %v", err)
	}
	if len(subset.Tables) != 2 {
		t.Fatalf("expected 2 tables, got %d", len(subset.Tables))
	}
	if _, err := inspectdb.Inspect(ctx, fixture.DB, inspectdb.Config{Tables: []string{"does_not_exist"}}); err == nil {
		t.Fatal("expected error for unknown table filter")
	}
	if _, err := inspectdb.Inspect(ctx, fixture.DB, inspectdb.Config{Schema: "nonexistent_schema"}); err == nil {
		t.Fatal("expected error for unknown schema")
	}
	if _, err := inspectdb.Inspect(ctx, nil, inspectdb.Config{}); err == nil {
		t.Fatal("expected error for nil DB")
	}
	if _, err := inspectdb.Generate(full, inspectdb.GenerateOptions{Package: "func"}); err == nil {
		t.Fatal("expected error for Go keyword package name")
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := inspectdb.Inspect(cancelled, fixture.DB, inspectdb.Config{}); err == nil {
		t.Fatal("expected error on cancelled context")
	}
}

type sampleProduct struct {
	ID    int64          `gorm:"primaryKey"`
	SKU   string         `gorm:"uniqueIndex:idx_sample_products_sku;not null"`
	Price fields.Decimal `gorm:"type:numeric(10,2);not null"`
}

func (sampleProduct) TableName() string { return "sample_products" }

type sampleGhost struct {
	ID int64 `gorm:"primaryKey"`
}

func (sampleGhost) TableName() string { return "sample_ghosts" }

func TestInspectModelsOfflineAndLive(t *testing.T) {
	fixture := postgres.New(t)
	ctx := t.Context()

	registered, err := cicadel.ModelRegistry([]cicadel.App{{
		Name: "shop",
		Models: []cicadel.Model{
			cicadel.ModelOf[sampleProduct]("product", "sample_products"),
			cicadel.ModelOf[sampleGhost]("ghost", "sample_ghosts"),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Offline inspection works with nil DB.
	offline, err := inspectdb.InspectModels(ctx, registered, nil, "")
	if err != nil {
		t.Fatalf("offline InspectModels: %v", err)
	}
	if len(offline) != 2 || offline[0].Table != "sample_products" || offline[0].Live != nil {
		t.Fatalf("unexpected offline report: %+v", offline)
	}
	if !slices.Equal(offline[0].PrimaryKeys, []string{"id"}) || len(offline[0].Columns) != 3 {
		t.Fatalf("unexpected product columns: %+v", offline[0])
	}

	// Create sample_products with one missing column (price) and one extra column (legacy_code).
	if err := fixture.DB.WithContext(ctx).Exec(`
		CREATE TABLE sample_products (
			id BIGSERIAL PRIMARY KEY,
			sku TEXT NOT NULL,
			legacy_code TEXT
		);
	`).Error; err != nil {
		t.Fatal(err)
	}

	live, err := inspectdb.InspectModels(ctx, registered, fixture.DB, "public")
	if err != nil {
		t.Fatalf("live InspectModels: %v", err)
	}
	if live[0].Live == nil || !live[0].Live.TableExists {
		t.Fatalf("expected sample_products to exist: %+v", live[0].Live)
	}
	if !slices.Equal(live[0].Live.MissingColumns, []string{"price"}) || !slices.Equal(live[0].Live.ExtraColumns, []string{"legacy_code"}) {
		t.Fatalf("unexpected live drift: %+v", live[0].Live)
	}
	if live[1].Live == nil || live[1].Live.TableExists {
		t.Fatalf("expected sample_ghosts to be reported missing: %+v", live[1].Live)
	}
}

func FuzzGenerateIdentifiers(f *testing.F) {
	f.Add("users", "id", "text")
	f.Add("123-weird table", "type", "varchar(50)")
	f.Add("select", "table_name", "numeric(10,2)")
	f.Add("___", "___", "custom_thing")
	f.Add("order_items", "range", "int8")

	f.Fuzz(func(t *testing.T, tableName, colName, sqlType string) {
		if len(tableName) == 0 || len(colName) == 0 || len(tableName) > 63 || len(colName) > 63 {
			return
		}
		if strings.ContainsRune(tableName, 0) || strings.ContainsRune(colName, 0) || strings.ContainsRune(sqlType, 0) {
			return
		}
		s := &inspectdb.Schema{
			Name: "public",
			Tables: []inspectdb.Table{{
				Schema: "public",
				Name:   tableName,
				Kind:   "table",
				Columns: []inspectdb.Column{{
					Name:     colName,
					Position: 1,
					SQLType:  sqlType,
					TypeName: strings.ToLower(sqlType),
					TypeKind: "b",
				}},
			}},
		}
		out, err := inspectdb.Generate(s, inspectdb.GenerateOptions{Package: "models"})
		if err != nil {
			t.Fatalf("Generate failed for table=%q col=%q type=%q: %v", tableName, colName, sqlType, err)
		}
		fset := token.NewFileSet()
		if _, err := parser.ParseFile(fset, "models.go", out.Source, parser.ParseComments); err != nil {
			t.Fatalf("generated unparseable Go for table=%q col=%q: %v\n%s", tableName, colName, err, out.Source)
		}
	})
}
