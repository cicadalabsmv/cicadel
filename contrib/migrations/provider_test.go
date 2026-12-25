package migrations

import (
	"context"
	"strings"
	"testing"
)

func TestPostgresReferenceSchemaNamespace(t *testing.T) {
	remote := Table{Name: "provider_remote", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true, Identity: true}}, Indexes: []Index{{Name: "provider_remote_lookup", Columns: []string{"id"}}}}
	local := Table{Name: "provider_local", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}}}
	state := State{References: []ReferenceState{{Ref: Ref{"remote", 1}, Tables: []Table{remote}}}, Tables: []Table{local}}
	if err := state.validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"provider_remote", "provider_remote_pkey", "provider_remote_id_seq", "provider_remote_lookup"} {
		state.Tables[0].Indexes = []Index{{Name: name, Columns: []string{"id"}}}
		// Generation reserves referenced apps' relation names; recorded
		// history is not rechecked (see TestV053RecordedHistoryKeepsWorking).
		if err := state.validateGenerated(); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("schema object %s was not reserved: %v", name, err)
		}
	}
}

func TestPostgresProviderTypesConstraintsAndTransactionalDDL(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	const table = "ym_provider_conformance"
	defer pool.Exec("DROP TABLE IF EXISTS " + table)
	pool.Exec("DROP TABLE IF EXISTS " + table)
	custom := func(name, sql string) Column {
		return Column{Name: name, Type: "custom", Custom: &CustomType{Name: name, Version: 1, SQL: sql}}
	}
	state := State{Tables: []Table{{Name: table, Columns: []Column{
		{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true},
		{Name: "email", Type: "varchar", Size: 120, NotNull: true},
		{Name: "payload", Type: "bytes"},
		{Name: "created_at", Type: "time", NotNull: true, Default: &Literal{Kind: "expression", Value: "now()"}},
		custom("document", "jsonb"), custom("amount", "numeric(12,2)"), custom("tags", "text[]"), custom("uuid", "uuid"),
	}, Indexes: []Index{
		{Name: "ym_provider_amount_live", Columns: []string{"amount"}, Unique: true, Where: "amount IS NOT NULL"},
		{Name: "ym_provider_document_gin", Columns: []string{"document"}, Method: "gin", OpClasses: []string{"jsonb_path_ops"}},
		{Name: "ym_provider_email_deferred", Columns: []string{"email"}, Unique: true, Constraint: true, Deferrable: true, InitiallyDeferred: true},
	}, Checks: []CheckConstraint{{Name: "ym_provider_amount_positive", Expression: "amount >= 0"}}}}}
	rendered, err := (PostgreSQLRenderer{}).Render(State{}, state, RenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, rendered.Up); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := pool.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", table).Scan(&exists); err != nil || exists {
		t.Fatalf("transactional DDL did not roll back: exists=%v err=%v", exists, err)
	}
	if _, err := pool.ExecContext(ctx, rendered.Up); err != nil {
		t.Fatal(err)
	}
	insert := "INSERT INTO " + table + " (email,payload,document,amount,tags,uuid) VALUES ($1,$2,$3,$4,$5,$6)"
	args := []any{"a@example.test", []byte{0, 1, 255}, `{"ok":true}`, "12.50", `{one,two}`, "00000000-0000-0000-0000-000000000001"}
	if _, err := pool.ExecContext(ctx, insert, args...); err != nil {
		t.Fatal(err)
	}
	var amount, document, uuid, tags string
	var payload []byte
	if err := pool.QueryRowContext(ctx, "SELECT amount::text,document::text,uuid::text,tags::text,payload FROM "+table).Scan(&amount, &document, &uuid, &tags, &payload); err != nil {
		t.Fatal(err)
	}
	if amount != "12.50" || document != `{"ok": true}` || uuid != args[5] || tags != "{one,two}" || string(payload) != string(args[1].([]byte)) {
		t.Fatalf("stored types: amount=%q document=%q uuid=%q tags=%q payload=%v", amount, document, uuid, tags, payload)
	}
	var created bool
	if err := pool.QueryRowContext(ctx, "SELECT created_at <= now() FROM "+table).Scan(&created); err != nil || !created {
		t.Fatalf("timestamptz default missing: %v", err)
	}
	bad := append([]any(nil), args...)
	bad[0] = "b@example.test"
	bad[3] = "-1.00"
	if _, err := pool.ExecContext(ctx, insert, bad...); err == nil {
		t.Fatal("check constraint accepted negative amount")
	}
	bad[3] = args[3]
	if _, err := pool.ExecContext(ctx, insert, bad...); err == nil {
		t.Fatal("partial unique index accepted duplicate non-null amount")
	}
	deferred, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	bad[0], bad[3] = args[0], nil
	if _, err := deferred.ExecContext(ctx, insert, bad...); err != nil {
		deferred.Rollback()
		t.Fatalf("deferred constraint rejected insert before commit: %v", err)
	}
	if err := deferred.Commit(); err == nil {
		t.Fatal("deferred unique constraint accepted duplicate email at commit")
	}
	var indexes int
	if err := pool.QueryRowContext(ctx, "SELECT count(*) FROM pg_indexes WHERE tablename=$1 AND indexname IN ('ym_provider_amount_live','ym_provider_document_gin','ym_provider_email_deferred')", table).Scan(&indexes); err != nil || indexes != 3 {
		t.Fatalf("expected three PostgreSQL indexes, got %d: %v", indexes, err)
	}
	if _, err := pool.ExecContext(ctx, rendered.Down); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresSchemaConformance(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS ym_matrix,cicadel_matrix_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='matrix'")
	}
	cleanup()
	defer cleanup()
	renderer, err := Renderer("postgres")
	if err != nil {
		t.Fatal(err)
	}
	if renderer.Capabilities().ContractVersion != CurrentRendererVersion {
		t.Fatal("unversioned renderer")
	}
	if _, err := Renderer("unsupported"); err == nil {
		t.Fatal("accepted another database")
	}
	d := Definition{Name: "matrix", Directory: t.TempDir()}
	state := State{Tables: []Table{{Name: "ym_matrix", Columns: []Column{{Name: "id", Type: "int64", Primary: true, Identity: true, NotNull: true}, {Name: "score", Type: "int64"}}, Indexes: []Index{{Name: "ym_matrix_score", Columns: []string{"score"}, Unique: true}}, Checks: []CheckConstraint{{Name: "ym_matrix_positive", Expression: "score >= 0"}}}}}
	apply := func(after State, changes ...Change) {
		t.Helper()
		if _, err := Record(d, after, Options{Changes: changes}); err != nil {
			t.Fatal(err)
		}
		c, err := Load(d)
		if err != nil {
			t.Fatal(err)
		}
		r := Runner{pool, c}
		if err := r.Apply(ctx, ApplyOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := r.Verify(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rendered, err := renderer.Render(State{}, state, RenderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	apply(state)
	history, err := ReadHistory(d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(history[0].Up) != rendered.Up {
		t.Fatal("provider contract differs from artifact SQL")
	}
	if _, err := pool.Exec("INSERT INTO ym_matrix(score) VALUES(NULL)"); err != nil {
		t.Fatal(err)
	}
	state.Tables[0].Columns[1].Default = &Literal{Kind: "integer", Value: "5"}
	col := state.Tables[0].Columns[1]
	apply(state, Change{Kind: "alter_column", Table: "ym_matrix", Name: "score", Column: &col})
	if _, err := pool.Exec("INSERT INTO ym_matrix DEFAULT VALUES"); err != nil {
		t.Fatal(err)
	}
	var score int
	if err := pool.QueryRow("SELECT score FROM ym_matrix WHERE id=2").Scan(&score); err != nil || score != 5 {
		t.Fatal(score, err)
	}
	state.Tables[0].Columns[1].NotNull = true
	col = state.Tables[0].Columns[1]
	apply(state, Change{Kind: "alter_column", Table: "ym_matrix", Name: "score", Column: &col, Backfill: "0"})
	state.Tables[0].Columns[1].NotNull = false
	state.Tables[0].Columns[1].Default = nil
	state.Tables[0].Indexes[0].Unique = false
	state.Tables[0].Checks[0].Expression = "score >= -1"
	col = state.Tables[0].Columns[1]
	apply(state, Change{Kind: "alter_column", Table: "ym_matrix", Name: "score", Column: &col}, Change{Kind: "drop_index", Table: "ym_matrix", Name: "ym_matrix_score"}, Change{Kind: "drop_check", Table: "ym_matrix", Name: "ym_matrix_positive"})
	if _, err := pool.Exec("INSERT INTO ym_matrix(score) VALUES(-1),(-1),(NULL)"); err != nil {
		t.Fatal(err)
	}
	apply(State{}, Change{Kind: "drop_table", Table: "ym_matrix", Reason: "deliberately retire exported test data"})
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Runner{pool, c}).Apply(ctx, ApplyOptions{Targets: map[string]int64{d.Name: 0}, AllowDataLoss: true}); err == nil {
		t.Fatal("pretended dropped data is recoverable")
	}
}
