package migrations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type dxAccount struct {
	ID        int64
	Email     string     `gorm:"not null;uniqueIndex:dx_account_live_email,where:deleted_at IS NULL"`
	Slug      string     `gorm:"not null;uniqueIndex:dx_account_slug,option:DEFERRABLE INITIALLY DEFERRED"`
	Position  int64      `gorm:"not null;uniqueIndex:dx_account_position,option:deferrable"`
	Data      string     `gorm:"type:jsonb;not null;index:dx_account_data,type:gin,expression:data jsonb_path_ops"`
	Token     string     `gorm:"not null;default:gen_random_uuid()"`
	Profile   string     `gorm:"not null;default:'{}'::jsonb"`
	CreatedOn time.Time  `gorm:"not null;default:CURRENT_DATE"`
	ExpiresAt time.Time  `gorm:"not null;default:now() + INTERVAL '7 days';index:dx_account_expires,type:brin"`
	DeletedAt *time.Time `gorm:"index:dx_account_deleted,where:deleted_at IS NOT NULL"`
}

func (dxAccount) TableName() string { return "dx_account" }

var dxJSONB = map[string]CustomType{"jsonb": {Name: "jsonb", Version: 1, SQL: "jsonb"}}

func dxDefinition(t *testing.T) Definition {
	return Definition{Name: "dxsixteen", Directory: t.TempDir(), Models: []any{&dxAccount{}}, CustomTypes: dxJSONB}
}

func TestAdvancedIndexesAndDefaultsSnapshot(t *testing.T) {
	state, err := SnapshotWithOptions([]any{&dxAccount{}}, SnapshotOptions{CustomTypes: dxJSONB})
	if err != nil {
		t.Fatal(err)
	}
	table := state.Tables[0]
	indexes := map[string]Index{}
	for _, idx := range table.Indexes {
		indexes[idx.Name] = idx
	}
	want := map[string]Index{
		"dx_account_live_email": {Name: "dx_account_live_email", Unique: true, Columns: []string{"email"}, Where: "deleted_at IS NULL"},
		"dx_account_slug":       {Name: "dx_account_slug", Unique: true, Constraint: true, Deferrable: true, InitiallyDeferred: true, Columns: []string{"slug"}},
		"dx_account_position":   {Name: "dx_account_position", Unique: true, Constraint: true, Deferrable: true, Columns: []string{"position"}},
		"dx_account_data":       {Name: "dx_account_data", Method: "gin", Columns: []string{"data"}, OpClasses: []string{"jsonb_path_ops"}},
		"dx_account_expires":    {Name: "dx_account_expires", Method: "brin", Columns: []string{"expires_at"}},
		"dx_account_deleted":    {Name: "dx_account_deleted", Columns: []string{"deleted_at"}, Where: "deleted_at IS NOT NULL"},
	}
	for name, idx := range want {
		data, _ := json.Marshal(indexes[name])
		expected, _ := json.Marshal(idx)
		if string(data) != string(expected) {
			t.Fatalf("%s: got %s want %s", name, data, expected)
		}
	}
	defaults := map[string]string{}
	for _, c := range table.Columns {
		if c.Default != nil {
			defaults[c.Name] = c.Default.Kind + ":" + c.Default.Value
		}
	}
	for name, value := range map[string]string{"token": "expression:gen_random_uuid()", "profile": "expression:'{}'::jsonb", "created_on": "expression:CURRENT_DATE", "expires_at": "expression:now() + interval '7 days'"} {
		if defaults[name] != value {
			t.Fatalf("%s default %q, want %q", name, defaults[name], value)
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
		`"token" TEXT NOT NULL DEFAULT gen_random_uuid()`,
		`"profile" TEXT NOT NULL DEFAULT '{}'::jsonb`,
		`"created_on" TIMESTAMPTZ NOT NULL DEFAULT CURRENT_DATE`,
		`"expires_at" TIMESTAMPTZ NOT NULL DEFAULT now() + interval '7 days'`,
		`CREATE INDEX "dx_account_data" ON "dx_account" USING gin ("data" jsonb_path_ops);`,
		`CREATE INDEX "dx_account_expires" ON "dx_account" USING brin ("expires_at");`,
		`CREATE UNIQUE INDEX "dx_account_live_email" ON "dx_account" ("email") WHERE (deleted_at IS NULL);`,
		`ALTER TABLE "dx_account" ADD CONSTRAINT "dx_account_position" UNIQUE ("position") DEFERRABLE;`,
		`ALTER TABLE "dx_account" ADD CONSTRAINT "dx_account_slug" UNIQUE ("slug") DEFERRABLE INITIALLY DEFERRED;`,
	} {
		if !strings.Contains(up, fragment) {
			t.Fatalf("missing %s in\n%s", fragment, up)
		}
	}
	if !strings.Contains(down, `ALTER TABLE "dx_account" DROP CONSTRAINT "dx_account_slug";`) || !strings.Contains(down, `DROP INDEX "dx_account_data";`) {
		t.Fatalf("unexpected down SQL\n%s", down)
	}
	// State round trip is lossless and stable.
	data, _ := json.Marshal(state)
	var decoded State
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(decoded)
	if string(again) != string(data) {
		t.Fatal("state round trip changed")
	}
	if ops, err := Diff(decoded, state); err != nil || len(ops) != 0 {
		t.Fatalf("round-tripped state differs: %v %v", ops, err)
	}
}

func TestPlainIndexEncodingUnchanged(t *testing.T) {
	// New fields are omitempty: pre-existing recorded indexes encode identically.
	data, _ := json.Marshal(Index{Name: "a_b", Unique: true, Columns: []string{"b"}})
	if string(data) != `{"name":"a_b","unique":true,"columns":["b"]}` {
		t.Fatal(string(data))
	}
	type btree struct {
		ID   int64
		Name string `gorm:"index:btree_name,type:BTREE"`
	}
	state, err := Snapshot([]any{&btree{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ops, _ := Diff(State{}, state)
	up, _, _ := postgresSQL(ops)
	if !strings.Contains(up, `CREATE INDEX "btree_name" ON "btrees" ("name");`) || state.Tables[0].Indexes[0].Method != "" {
		t.Fatal(up)
	}
}

func TestCanonicalExpression(t *testing.T) {
	accepted := map[string]string{
		"now()":             "now()",
		"NOW( )":            "now()",
		"current_timestamp": "CURRENT_TIMESTAMP",
		"Gen_Random_UUID()": "gen_random_uuid()",
		"CURRENT_DATE - interval '1 year 2 months'": "CURRENT_DATE - interval '1 year 2 months'",
		"'[]'::JSONB":  "'[]'::jsonb",
		"'{}'::text[]": "'{}'::text[]",
		"'00000000-0000-0000-0000-000000000000'::uuid": "'00000000-0000-0000-0000-000000000000'::uuid",
	}
	for raw, want := range accepted {
		got, err := canonicalExpression(raw)
		if err != nil || got != want {
			t.Fatalf("%q: %q %v", raw, got, err)
		}
		if _, err := literalSQL(Literal{Kind: "expression", Value: got}); err != nil {
			t.Fatalf("%q canonical form rejected: %v", got, err)
		}
	}
	for _, raw := range []string{"random()", "nextval('x')", "now(); DROP TABLE x", "gen_random_uuid() || 'x'", "now() + interval '1 fortnight'", "now() + interval '1 day'; --", "'x'::regclass", "'a''b'::text", "pg_sleep(1)", "gen_random_uuid() + interval '1 day'"} {
		if got, err := canonicalExpression(raw); err == nil {
			t.Fatalf("accepted %q as %q", raw, got)
		}
	}
	// Recorded state must hold the canonical form only.
	if _, err := literalSQL(Literal{Kind: "expression", Value: "current_date"}); err == nil {
		t.Fatal("non-canonical recorded expression accepted")
	}
}

func TestAdvancedIndexValidation(t *testing.T) {
	base := func(idx Index) State {
		return State{Tables: []Table{{Name: "t", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}, {Name: "a", Type: "text"}, {Name: "b", Type: "text"}}, Indexes: []Index{idx}}}}
	}
	valid := []Index{
		{Name: "i", Columns: []string{"a"}, Where: "a IS NOT NULL AND lower(b) <> 'x'"},
		{Name: "i", Columns: []string{"a"}, Where: "b::text IS DISTINCT FROM 'deleted'"},
		{Name: "i", Columns: []string{"a", "b"}, Method: "gist"},
		{Name: "i", Columns: []string{"a", "b"}, Method: "gin", OpClasses: []string{"", "gin_trgm_ops"}},
		{Name: "i", Columns: []string{"a"}, Method: "hash"},
	}
	for _, idx := range valid {
		if err := base(idx).validate(); err != nil {
			t.Fatalf("%+v: %v", idx, err)
		}
	}
	invalid := []Index{
		{Name: "i", Columns: []string{"a"}, Method: "btree"},
		{Name: "i", Columns: []string{"a"}, Method: "ivfflat"},
		{Name: "i", Columns: []string{"a"}, Unique: true, Method: "gin"},
		{Name: "i", Columns: []string{"a"}, Where: "a IS NULL; DROP TABLE t"},
		{Name: "i", Columns: []string{"a"}, Where: "a IS NULL -- x"},
		{Name: "i", Columns: []string{"a"}, Where: "a IS NULL /* x */"},
		{Name: "i", Columns: []string{"a"}, Where: "a = $$x$$"},
		{Name: "i", Columns: []string{"a"}, Where: "(a IS NULL"},
		{Name: "i", Columns: []string{"a"}, Where: "a = 'x"},
		{Name: "i", Columns: []string{"a"}, Where: "a IN (SELECT 1)"},
		{Name: "i", Columns: []string{"a"}, Where: "missing IS NULL"},
		{Name: "i", Columns: []string{"a"}, Where: " a IS NULL"},
		{Name: "i", Columns: []string{"a"}, Where: "a IS NULL\nOR b IS NULL"},
		{Name: "i", Columns: []string{"a"}, Where: `"a" IS NULL`},
		{Name: "i", Columns: []string{"a"}, Deferrable: true},
		{Name: "i", Columns: []string{"a"}, Unique: true, Constraint: true, InitiallyDeferred: true},
		{Name: "i", Columns: []string{"a"}, Unique: true, Constraint: true, Deferrable: true, Where: "a IS NULL"},
		{Name: "i", Columns: []string{"a"}, OpClasses: []string{""}},
		{Name: "i", Columns: []string{"a"}, OpClasses: []string{"x", "y"}},
		{Name: "i", Columns: []string{"a"}, OpClasses: []string{"Bad-Class"}},
	}
	for _, idx := range invalid {
		if err := base(idx).validate(); err == nil {
			t.Fatalf("accepted %+v", idx)
		}
	}
	// Partial and deferrable uniqueness cannot back a foreign key.
	for _, idx := range []Index{{Name: "u", Unique: true, Columns: []string{"a"}, Where: "a IS NOT NULL"}, {Name: "u", Unique: true, Constraint: true, Deferrable: true, Columns: []string{"a"}}} {
		state := base(idx)
		state.Tables = append(state.Tables, Table{Name: "r", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}, {Name: "a", Type: "text"}}, ForeignKeys: []ForeignKey{{Name: "r_a", Column: "a", Table: "t", Reference: "a"}}})
		if err := state.validate(); err == nil {
			t.Fatalf("foreign key to %+v accepted", idx)
		}
	}
	// Unsupported GORM index tags are still rejected.
	type expressionIndex struct {
		ID   int64
		Name string `gorm:"index:idx_lower,expression:lower(name)"`
	}
	type badOption struct {
		ID   int64
		Name string `gorm:"index:idx_opt,option:CONCURRENTLY"`
	}
	type deferredIndex struct {
		ID   int64
		Name string `gorm:"index:idx_def,option:DEFERRABLE"`
	}
	type uniqueGin struct {
		ID   int64
		Name string `gorm:"uniqueIndex:idx_ug,type:gin"`
	}
	if _, err := Snapshot([]any{&expressionIndex{}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, model := range []any{&badOption{}, &deferredIndex{}, &uniqueGin{}} {
		if _, err := Snapshot([]any{model}, nil); err == nil {
			t.Fatalf("accepted %T", model)
		}
	}
}

func TestPartialIndexPredicateColumnChanges(t *testing.T) {
	state := State{Tables: []Table{{Name: "t", Columns: []Column{{Name: "id", Type: "int64", Primary: true, NotNull: true}, {Name: "a", Type: "text"}, {Name: "deleted_at", Type: "time"}}, Indexes: []Index{{Name: "t_live_a", Unique: true, Columns: []string{"a"}, Where: "deleted_at IS NULL"}}}}}
	for _, change := range []Change{
		{Kind: "drop_column", Table: "t", Name: "deleted_at", Reason: "unused"},
		{Kind: "rename_column", Table: "t", Name: "deleted_at", To: "removed_at"},
	} {
		if _, _, _, _, err := declared(state, []Change{change}); err == nil {
			t.Fatalf("%s of a predicate column accepted", change.Kind)
		}
	}
	_, up, down, _, err := declared(state, []Change{{Kind: "drop_index", Table: "t", Name: "t_live_a"}})
	if err != nil || up != `DROP INDEX "t_live_a";` || down != `CREATE UNIQUE INDEX "t_live_a" ON "t" ("a") WHERE (deleted_at IS NULL);` {
		t.Fatalf("%q %q %v", up, down, err)
	}
}

func TestPostgresAdvancedIndexesAndDefaults(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	cleanup := func() {
		pool.Exec("DROP TABLE IF EXISTS dx_account, cicadel_dxsixteen_versions CASCADE")
		pool.Exec("DELETE FROM cicadel_migration_checksums WHERE app='dxsixteen'")
	}
	cleanup()
	defer cleanup()
	d := dxDefinition(t)
	first, err := Generate(d, Options{Name: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(options ApplyOptions) Runner {
		t.Helper()
		c, err := Load(d)
		if err != nil {
			t.Fatal(err)
		}
		r := Runner{pool, c}
		if err := r.Apply(ctx, options); err != nil {
			t.Fatal(err)
		}
		if err := r.Verify(ctx); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := run(ApplyOptions{})
	if again, err := Generate(d, Options{Check: true}); err != nil || again.Changed {
		t.Fatalf("model not stable after recording: %v %v", again, err)
	}

	// Catalog shape.
	var methods string
	if err := pool.QueryRow(`SELECT string_agg(ic.relname||':'||am.amname, ',' ORDER BY ic.relname) FROM pg_index i JOIN pg_class ic ON ic.oid=i.indexrelid JOIN pg_am am ON am.oid=ic.relam WHERE i.indrelid='dx_account'::regclass`).Scan(&methods); err != nil {
		t.Fatal(err)
	}
	if methods != "dx_account_data:gin,dx_account_deleted:btree,dx_account_expires:brin,dx_account_live_email:btree,dx_account_pkey:btree,dx_account_position:btree,dx_account_slug:btree" {
		t.Fatal(methods)
	}
	var gin, partial string
	pool.QueryRow(`SELECT pg_get_indexdef('dx_account_data'::regclass)`).Scan(&gin)
	pool.QueryRow(`SELECT pg_get_indexdef('dx_account_live_email'::regclass)`).Scan(&partial)
	if !strings.Contains(gin, "USING gin (data jsonb_path_ops)") || !strings.Contains(partial, "WHERE (deleted_at IS NULL)") {
		t.Fatalf("%s / %s", gin, partial)
	}
	var deferrable, deferred bool
	pool.QueryRow(`SELECT condeferrable, condeferred FROM pg_constraint WHERE conname='dx_account_slug'`).Scan(&deferrable, &deferred)
	if !deferrable || !deferred {
		t.Fatal("slug constraint not deferrable initially deferred")
	}
	pool.QueryRow(`SELECT condeferrable, condeferred FROM pg_constraint WHERE conname='dx_account_position'`).Scan(&deferrable, &deferred)
	if !deferrable || deferred {
		t.Fatal("position constraint not deferrable initially immediate")
	}

	// Expression defaults fill values.
	if _, err := pool.Exec(`INSERT INTO dx_account (email, slug, position, data) VALUES ('a@x', 'a', 1, '{}'), ('b@x', 'b', 2, '{"k":1}')`); err != nil {
		t.Fatal(err)
	}
	var tokens int
	var profile string
	var createdToday, expiresLater bool
	if err := pool.QueryRow(`SELECT count(DISTINCT token), min(profile), bool_and(created_on = CURRENT_DATE), bool_and(expires_at > now() + interval '6 days') FROM dx_account`).Scan(&tokens, &profile, &createdToday, &expiresLater); err != nil {
		t.Fatal(err)
	}
	if tokens != 2 || profile != "{}" || !createdToday || !expiresLater {
		t.Fatalf("defaults: %d %q %v %v", tokens, profile, createdToday, expiresLater)
	}

	// Partial uniqueness applies only to live rows.
	if _, err := pool.Exec(`INSERT INTO dx_account (email, slug, position, data) VALUES ('a@x', 'c', 3, '{}')`); err == nil {
		t.Fatal("duplicate live email accepted")
	}
	if _, err := pool.Exec(`UPDATE dx_account SET deleted_at = now() WHERE email = 'a@x'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO dx_account (email, slug, position, data) VALUES ('a@x', 'c', 3, '{}'), ('a@x', 'd', 4, '{}')`); err == nil {
		t.Fatal("two live duplicates accepted")
	}
	if _, err := pool.Exec(`INSERT INTO dx_account (email, slug, position, data) VALUES ('a@x', 'c', 3, '{}')`); err != nil {
		t.Fatalf("duplicate outside predicate rejected: %v", err)
	}
	var matches int
	pool.QueryRow(`SELECT count(*) FROM dx_account WHERE data @> '{"k":1}'`).Scan(&matches)
	if matches != 1 {
		t.Fatal("jsonb containment")
	}

	// Initially deferred: a transient duplicate inside a transaction is allowed.
	tx, err := pool.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE dx_account SET slug = 'b' WHERE slug = 'a'`, `UPDATE dx_account SET slug = 'a' WHERE slug = 'b' AND position = 2`} {
		if _, err := tx.Exec(q); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("deferred swap: %v", err)
	}
	// A duplicate remaining at commit is still rejected.
	tx, _ = pool.Begin()
	if _, err := tx.Exec(`UPDATE dx_account SET slug = 'a' WHERE slug = 'c'`); err != nil {
		t.Fatal("deferred constraint checked immediately")
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("duplicate committed")
	}
	// Deferrable initially immediate: deferral must be requested.
	tx, _ = pool.Begin()
	if _, err := tx.Exec(`UPDATE dx_account SET position = 2 WHERE position = 1`); err == nil {
		t.Fatal("initially immediate constraint deferred without SET CONSTRAINTS")
	}
	tx.Rollback()
	tx, _ = pool.Begin()
	for _, q := range []string{`SET CONSTRAINTS dx_account_position DEFERRED`, `UPDATE dx_account SET position = 2 WHERE position = 1`, `UPDATE dx_account SET position = 1 WHERE position = 2 AND slug = 'a'`} {
		if _, err := tx.Exec(q); err != nil {
			tx.Rollback()
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("explicitly deferred swap: %v", err)
	}

	// Catalog verification detects an index rebuilt without its predicate.
	if _, err := pool.Exec(`DROP INDEX dx_account_deleted; CREATE INDEX dx_account_deleted ON dx_account (deleted_at)`); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err == nil || !strings.Contains(err.Error(), "drift") {
		t.Fatalf("missing predicate not detected: %v", err)
	}
	if _, err := pool.Exec(`DROP INDEX dx_account_deleted; CREATE INDEX dx_account_deleted ON dx_account (deleted_at) WHERE deleted_at IS NOT NULL; ALTER TABLE dx_account DROP CONSTRAINT dx_account_slug; ALTER TABLE dx_account ADD CONSTRAINT dx_account_slug UNIQUE (slug)`); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err == nil {
		t.Fatal("non-deferrable constraint not detected")
	}
	if _, err := pool.Exec(`ALTER TABLE dx_account DROP CONSTRAINT dx_account_slug; ALTER TABLE dx_account ADD CONSTRAINT dx_account_slug UNIQUE (slug) DEFERRABLE INITIALLY DEFERRED`); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(ctx); err != nil {
		t.Fatal(err)
	}

	// Explicit removal round-trips the deferrable constraint and GIN index.
	next := cloneState(first.schema(t))
	var kept []Index
	for _, idx := range next.Tables[0].Indexes {
		if idx.Name != "dx_account_slug" && idx.Name != "dx_account_data" {
			kept = append(kept, idx)
		}
	}
	next.Tables[0].Indexes = kept
	if _, err := Record(d, next, Options{Name: "drop_advanced", Changes: []Change{{Kind: "drop_index", Table: "dx_account", Name: "dx_account_slug"}, {Kind: "drop_index", Table: "dx_account", Name: "dx_account_data"}}}); err != nil {
		t.Fatal(err)
	}
	run(ApplyOptions{})
	run(ApplyOptions{Targets: map[string]int64{"dxsixteen": 1}, AllowDataLoss: true})
	pool.QueryRow(`SELECT condeferrable, condeferred FROM pg_constraint WHERE conname='dx_account_slug'`).Scan(&deferrable, &deferred)
	if !deferrable || !deferred {
		t.Fatal("rollback did not restore deferrable constraint")
	}
	if _, err := pool.Exec(`DELETE FROM dx_account`); err != nil {
		t.Fatal(err)
	}
	c, err := Load(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Runner{pool, c}).Apply(ctx, ApplyOptions{Targets: map[string]int64{"dxsixteen": 0}, AllowDataLoss: true}); err != nil {
		t.Fatal(err)
	}
	var exists bool
	pool.QueryRow(`SELECT to_regclass('dx_account') IS NOT NULL`).Scan(&exists)
	if exists {
		t.Fatal("down migration left table")
	}
}

func (r Result) schema(t *testing.T) State {
	t.Helper()
	line := strings.SplitN(r.SQL, "\n", 2)[0]
	var a artifact
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, statePrefix)), &a); err != nil {
		t.Fatal(err)
	}
	return a.Schema
}
