package codegen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectModelAndAppModels(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	appDir := filepath.Join(root, "apps", "books")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}

	modelsGo := `package books

import (
	"time"

	"github.com/cicadalabsmv/cicadel"
	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"gorm.io/gorm"
)

type Author struct {
	ID   int64  ` + "`gorm:\"primaryKey\"`" + `
	Name string ` + "`gorm:\"size:120;not null\"`" + `
}

type Book struct {
	ID          int64          ` + "`gorm:\"primaryKey\"`" + `
	OwnerID     int64          ` + "`gorm:\"not null\"`" + `
	Title       string         ` + "`gorm:\"size:200;not null\"`" + `
	AuthorID    int64          ` + "`gorm:\"not null\"`" + `
	Author      Author
	Pages       int            ` + "`gorm:\"not null\"`" + `
	Price       fields.Decimal ` + "`gorm:\"type:numeric(10,2)\"`" + `
	Published   bool
	Summary     string         ` + "`gorm:\"type:text;not null;default:''\"`" + `
	Notes       string
	Email       string         ` + "`gorm:\"type:varchar(160)\"`" + `
	Website     string
	PublishedAt time.Time
	Version     int            ` + "`gorm:\"not null;default:1\"`" + `
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   gorm.DeletedAt
	Ignored     string         ` + "`gorm:\"-\"`" + `
}

func (Book) TableName() string { return "library_books" }

func Models() []cicadel.Model {
	return []cicadel.Model{
		cicadel.ModelOf[Author]("author", "books_authors"),
		cicadel.ModelOf[Book]("book", "library_books"),
	}
}
`
	if err := os.WriteFile(filepath.Join(appDir, "models.go"), []byte(modelsGo), 0o644); err != nil {
		t.Fatal(err)
	}
	// Ensure *_test.go and *_templ.go are excluded from inspection.
	if err := os.WriteFile(filepath.Join(appDir, "models_test.go"), []byte("package books\ntype TestOnly struct { ID int64 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "pages_templ.go"), []byte("package books\ntype TemplOnly struct { ID int64 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	models, err := InspectAppModels(root, "books")
	if err != nil {
		t.Fatalf("InspectAppModels: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("len(models) = %d, want 2: %+v", len(models), models)
	}
	if models[0].ModelName != "Author" || models[0].TableName != "books_authors" {
		t.Fatalf("unexpected Author model: %+v", models[0])
	}

	book, err := InspectModel(root, "books", "Book")
	if err != nil {
		t.Fatalf("InspectModel(Book): %v", err)
	}
	if book.TableName != "library_books" || book.PrimaryKey != "ID" || book.VersionField != "Version" {
		t.Fatalf("unexpected Book metadata: %+v", book)
	}

	byName := map[string]FieldInfo{}
	for _, f := range book.Fields {
		byName[f.Name] = f
	}
	if _, exists := byName["Ignored"]; exists {
		t.Fatalf("gorm:\"-\" field should be excluded")
	}

	checks := []struct {
		name         string
		widget       string
		required     bool
		maxRunes     int
		readOnly     bool
		skipForm     bool
		isFK         bool
		isTimestamp  bool
		isSoftDelete bool
	}{
		{name: "ID", widget: "number", readOnly: true, skipForm: true},
		{name: "OwnerID", widget: "number", readOnly: true, skipForm: true, isFK: true},
		{name: "Title", widget: "text", required: true, maxRunes: 200},
		{name: "AuthorID", widget: "number", required: true, isFK: true},
		{name: "Author", widget: "text", readOnly: true, skipForm: true},
		{name: "Pages", widget: "number", required: true},
		{name: "Price", widget: "number"},
		{name: "Published", widget: "checkbox"},
		{name: "Summary", widget: "textarea"},
		{name: "Notes", widget: "textarea"},
		{name: "Email", widget: "email", maxRunes: 160},
		{name: "Website", widget: "url"},
		{name: "PublishedAt", widget: "datetime-local"},
		{name: "Version", widget: "number", readOnly: true, skipForm: true},
		{name: "CreatedAt", widget: "datetime-local", readOnly: true, skipForm: true, isTimestamp: true},
		{name: "UpdatedAt", widget: "datetime-local", readOnly: true, skipForm: true, isTimestamp: true},
		{name: "DeletedAt", widget: "datetime-local", readOnly: true, skipForm: true, isTimestamp: true, isSoftDelete: true},
	}
	for _, tc := range checks {
		f, ok := byName[tc.name]
		if !ok {
			t.Fatalf("missing field %s", tc.name)
		}
		if f.Widget != tc.widget || f.Required != tc.required || f.MaxRunes != tc.maxRunes ||
			f.ReadOnly != tc.readOnly || f.SkipForm != tc.skipForm || f.IsForeignKey != tc.isFK ||
			f.IsTimestamp != tc.isTimestamp || f.IsSoftDelete != tc.isSoftDelete {
			t.Errorf("field %s = %+v, want widget=%q req=%v max=%d ro=%v skip=%v fk=%v ts=%v sd=%v",
				tc.name, f, tc.widget, tc.required, tc.maxRunes, tc.readOnly, tc.skipForm, tc.isFK, tc.isTimestamp, tc.isSoftDelete)
		}
	}

	_, err = InspectModel(root, "books", "MissingModel")
	if err == nil {
		t.Fatal("expected error for missing model")
	}
	if !strings.Contains(err.Error(), "Author") || !strings.Contains(err.Error(), "Book") {
		t.Fatalf("expected available models list in error, got: %v", err)
	}
}
