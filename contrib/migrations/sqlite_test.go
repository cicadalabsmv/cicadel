package migrations

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/cicadalabsmv/cicadel/pkg/apptest/postgres"
	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/settings"
)

func TestRecordedSchemaParity(t *testing.T) {
	ctx := t.Context()
	d := Definition{Name: "portable", Directory: t.TempDir(), Provider: "sqlite"}
	state := State{Tables: []Table{{Name: "things", Columns: []Column{{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true}, {Name: "title", Type: "text", NotNull: true}}}}}
	if _, err := Record(d, state, Options{}); err != nil {
		t.Fatal(err)
	}
	state.Tables[0].Columns = append(state.Tables[0].Columns, Column{Name: "amount", Type: "int32", NotNull: true, Default: &Literal{Kind: "integer", Value: "1"}})
	state.Tables[0].Indexes = []Index{{Name: "thing_titles", Unique: true, Columns: []string{"title"}}}
	if _, err := Record(d, state, Options{}); err != nil {
		t.Fatal(err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	r := Runner{Catalog: catalog}
	if os.Getenv("CICADEL_TEST_DATABASE_URL") != "" {
		r.DB = postgres.New(t).SQL
	} else {
		s := settings.Defaults()
		s.DatabaseURL = ":memory:"
		db, err := database.Open(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { database.Close(db) })
		r.DB, err = db.DB()
		if err != nil {
			t.Fatal(err)
		}
	}
	first := ApplyOptions{Targets: map[string]int64{"portable": 1}}
	if err := r.Apply(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DB.Exec("INSERT INTO things(title) VALUES('saved')"); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if status, err := r.Status(ctx); err != nil || len(status) != 2 || !status[1].Applied {
		t.Fatal(status, err)
	}
	var n int
	if err := r.DB.QueryRow("SELECT amount FROM things WHERE title='saved'").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	_, err = r.DB.Exec("INSERT INTO things(title) VALUES('saved')")
	if e, ok := database.Classify(err); !ok || !errors.Is(e, database.ErrUniqueViolation) {
		t.Fatal(err)
	}
	first.AllowDataLoss = true
	if err := r.Apply(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DB.Exec("ALTER TABLE things ADD COLUMN rogue TEXT"); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err == nil {
		t.Fatal("schema drift missed")
	}
	if err := r.Apply(ctx, ApplyOptions{}); err == nil {
		t.Fatal("applied over drift")
	}
}

func TestSQLiteCapabilities(t *testing.T) {
	renderer, err := Renderer("sqlite")
	if err != nil || renderer.Capabilities().ContractVersion != 1 {
		t.Fatal(renderer, err)
	}
	s := State{Tables: []Table{{Name: "things", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}}}}}
	a, err := renderer.Render(State{}, s, RenderOptions{})
	if err != nil || !strings.Contains(a.Up, " STRICT") {
		t.Fatal(a, err)
	}
	if b, err := renderer.Render(State{}, s, RenderOptions{Version: 1}); err != nil || a != b {
		t.Fatal(b, err)
	}
	for _, opts := range []RenderOptions{{ConcurrentIndex: "things_idx"}, {Version: 2}, {Changes: []Change{{Kind: "data", Up: "SELECT 1"}}}} {
		if _, err := renderer.Render(State{}, s, opts); err == nil {
			t.Fatalf("accepted %+v", opts)
		}
	}
	s.Tables[0].Exclusions = []ExclusionConstraint{{Name: "exclusive", Expressions: []string{"id"}, Operators: []string{"="}}}
	if _, err := renderer.Render(State{}, s, RenderOptions{}); err == nil {
		t.Fatal("accepted exclusion")
	}
}

func TestSQLiteRejectsDataBeforeDDL(t *testing.T) {
	d := Definition{Name: "mixed", Directory: t.TempDir(), Models: []any{changeV1{}}}
	if _, err := Generate(d, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordData(d, "SELECT 1;", "SELECT 2;", Options{}); err != nil {
		t.Fatal(err)
	}
	catalog, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	s := settings.Defaults()
	s.DatabaseURL = ":memory:"
	db, err := database.Open(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close(db)
	pool, _ := db.DB()
	if err := (Runner{DB: pool, Catalog: catalog}).Apply(t.Context(), ApplyOptions{}); err == nil || !strings.Contains(err.Error(), "requires PostgreSQL") {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow("SELECT count(*) FROM sqlite_schema").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
