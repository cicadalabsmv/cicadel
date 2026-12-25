package migrations

import (
	"context"
	"strings"
	"testing"
)

const operationSchemaSnapshot = `SELECT jsonb_build_object(
 'relations',(SELECT coalesce(jsonb_agg(jsonb_build_array(c.relname,c.relkind,obj_description(c.oid)) ORDER BY c.relname),'[]'::jsonb) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relkind IN ('r','i','S')),
 'columns',(SELECT coalesce(jsonb_agg(jsonb_build_array(c.relname,a.attname,format_type(a.atttypid,a.atttypmod),a.attnotnull,a.attidentity,col_description(c.oid,a.attnum),pg_get_expr(d.adbin,d.adrelid)) ORDER BY c.relname,a.attnum),'[]'::jsonb) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_attribute a ON a.attrelid=c.oid LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum WHERE n.nspname=current_schema() AND c.relkind='r' AND a.attnum>0 AND NOT a.attisdropped),
 'constraints',(SELECT coalesce(jsonb_agg(jsonb_build_array(c.relname,k.conname,pg_get_constraintdef(k.oid)) ORDER BY c.relname,k.conname),'[]'::jsonb) FROM pg_constraint k JOIN pg_class c ON c.oid=k.conrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema())
)::text`

func TestEveryPublicOperationPostgreSQLReversal(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	pk := Column{Name: "id", Type: "int64", Primary: true, NotNull: true}
	value := Column{Name: "value", Type: "text"}
	number := Column{Name: "number", Type: "int64"}
	idx := Index{Name: "mig06_complete_value_idx", Columns: []string{"value"}}
	unique := Index{Name: "mig06_complete_value_key", Columns: []string{"value"}, Unique: true, Constraint: true}
	fk := ForeignKey{Name: "mig06_complete_parent_fkey", Column: "number", Table: "mig06_parent", Reference: "id"}
	check := CheckConstraint{Name: "mig06_complete_positive", Expression: "number >= 0"}
	exclude := ExclusionConstraint{Name: "mig06_complete_exclude", Method: "btree", Expressions: []string{"number"}, Operators: []string{"="}}
	keyState := State{Tables: []Table{{Name: "mig06_complete", Columns: []Column{pk, value, number}}}}
	identity := pk
	identity.Identity = true
	notNullValue := value
	notNullValue.NotNull = true
	convertedValue := Column{Name: "value", Type: "int64"}
	base := `CREATE TABLE mig06_complete(id BIGINT PRIMARY KEY,value TEXT,number BIGINT);`
	parent := `CREATE TABLE mig06_parent(id BIGINT PRIMARY KEY);`
	cases := []struct {
		name, setup  string
		op           Operation
		irreversible bool
	}{
		{"create_table", "", Operation{Kind: "create_table", Table: "mig06_complete", Definition: &Table{Columns: []Column{pk, value}}}, false},
		{"create_join_table", parent, Operation{Kind: "create_join_table", Table: "mig06_complete", Definition: &Table{Columns: []Column{pk, number}, Indexes: []Index{{Name: "mig06_complete_number_idx", Columns: []string{"number"}}}, ForeignKeys: []ForeignKey{fk}}}, false},
		{"add_column", base, Operation{Kind: "add_column", Table: "mig06_complete", Column: &Column{Name: "extra", Type: "text"}}, false},
		{"add_backfilled_column", base, Operation{Kind: "add_backfilled_column", Table: "mig06_complete", Column: &Column{Name: "extra", Type: "text", NotNull: true}, Backfill: "'x'"}, true},
		{"backfill_column", base, Operation{Kind: "backfill_column", Table: "mig06_complete", Name: "value", Backfill: "'x'"}, true},
		{"create_index", base, Operation{Kind: "create_index", Table: "mig06_complete", Index: &idx}, false},
		{"drop_index", base + `CREATE INDEX mig06_complete_value_idx ON mig06_complete(value);`, Operation{Kind: "drop_index", Table: "mig06_complete", Index: &idx}, false},
		{"add_unique", base, Operation{Kind: "add_unique", Table: "mig06_complete", Index: &unique}, false},
		{"drop_unique", base + `ALTER TABLE mig06_complete ADD CONSTRAINT mig06_complete_value_key UNIQUE(value);`, Operation{Kind: "drop_unique", Table: "mig06_complete", Index: &unique}, false},
		{"add_foreign_key", base + parent, Operation{Kind: "add_foreign_key", Table: "mig06_complete", ForeignKey: &fk}, false},
		{"drop_foreign_key", base + parent + `ALTER TABLE mig06_complete ADD CONSTRAINT mig06_complete_parent_fkey FOREIGN KEY(number) REFERENCES mig06_parent(id);`, Operation{Kind: "drop_foreign_key", Table: "mig06_complete", ForeignKey: &fk}, false},
		{"add_check", base, Operation{Kind: "add_check", Table: "mig06_complete", Check: &check}, false},
		{"drop_check", base + `ALTER TABLE mig06_complete ADD CONSTRAINT mig06_complete_positive CHECK(number >= 0);`, Operation{Kind: "drop_check", Table: "mig06_complete", Check: &check}, false},
		{"add_exclusion", base, Operation{Kind: "add_exclusion", Table: "mig06_complete", Exclusion: &exclude}, false},
		{"drop_exclusion", base + `ALTER TABLE mig06_complete ADD CONSTRAINT mig06_complete_exclude EXCLUDE USING btree(number WITH =);`, Operation{Kind: "drop_exclusion", Table: "mig06_complete", Exclusion: &exclude}, false},
		{"change_primary_key", base, Operation{Kind: "change_primary_key", Table: "mig06_complete", SourceState: &keyState, PrimaryKey: []string{"number"}, Backfill: "1"}, false},
		{"add_identity", base, Operation{Kind: "add_identity", Table: "mig06_complete", Name: "id", Before: &pk, Column: &identity}, false},
		{"drop_identity", `CREATE TABLE mig06_complete(id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,value TEXT,number BIGINT);`, Operation{Kind: "drop_identity", Table: "mig06_complete", Name: "id", Before: &identity, Column: &pk}, false},
		{"rename_table", base, Operation{Kind: "rename_table", Table: "mig06_complete", To: "mig06_renamed"}, false},
		{"rename_table_declared", base, Operation{Kind: "rename_table_declared", Table: "mig06_complete", To: "mig06_renamed"}, false},
		{"rename_column", base, Operation{Kind: "rename_column", Table: "mig06_complete", Name: "value", To: "renamed"}, false},
		{"rename_column_declared", base, Operation{Kind: "rename_column_declared", Table: "mig06_complete", Name: "value", To: "renamed"}, false},
		{"drop_table", base, Operation{Kind: "drop_table", Table: "mig06_complete", Reason: "test loss"}, true},
		{"drop_column", base, Operation{Kind: "drop_column", Table: "mig06_complete", Column: &value, Reason: "test loss"}, true},
		{"alter_column", base, Operation{Kind: "alter_column", Table: "mig06_complete", Before: &value, Column: &notNullValue}, false},
		{"alter_column_without_reverse", base, Operation{Kind: "alter_column", Table: "mig06_complete", Before: &value, Column: &convertedValue, Using: `"value"::bigint`}, true},
		{"comment_table", base, Operation{Kind: "comment_table", Table: "mig06_complete", Comment: "note"}, false},
		{"comment_column", base, Operation{Kind: "comment_column", Table: "mig06_complete", Name: "value", Comment: "note"}, false},
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seen[tc.op.Kind] = true
			tx, err := pool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, `CREATE SCHEMA mig06_operation_test; SET LOCAL search_path TO mig06_operation_test;`); err != nil {
				t.Fatal(err)
			}
			if tc.setup != "" {
				if _, err = tx.ExecContext(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			var before, after string
			if err = tx.QueryRowContext(ctx, operationSchemaSnapshot).Scan(&before); err != nil {
				t.Fatal(err)
			}
			sql, err := (PostgreSQLRenderer{}).RenderOperations(2, []Operation{tc.op})
			if err != nil {
				t.Fatal(err)
			}
			if sql.Irreversible != tc.irreversible {
				t.Fatalf("irreversible=%v, want %v", sql.Irreversible, tc.irreversible)
			}
			if tc.irreversible {
				if sql.Down != irreversibleSQL {
					t.Fatalf("missing marker: %s", sql.Down)
				}
				if _, err = tx.ExecContext(ctx, sql.Up); err != nil {
					t.Fatalf("irreversible up: %s: %v", sql.Up, err)
				}
				return
			}
			if strings.TrimSpace(sql.Down) == "" {
				t.Fatal("missing reverse SQL")
			}
			if _, err = tx.ExecContext(ctx, sql.Up); err != nil {
				t.Fatalf("up: %s: %v", sql.Up, err)
			}
			if _, err = tx.ExecContext(ctx, sql.Down); err != nil {
				t.Fatalf("down: %s: %v", sql.Down, err)
			}
			if err = tx.QueryRowContext(ctx, operationSchemaSnapshot).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if before != after {
				t.Fatalf("schema after reversal differs\nbefore: %s\nafter: %s", before, after)
			}
		})
	}
	for _, kind := range (PostgreSQLRenderer{}).Capabilities().Operations {
		if !seen[kind] {
			t.Errorf("public operation %s has no reversal case", kind)
		}
	}
}

func TestConcurrentIndexOperationPostgreSQLReversal(t *testing.T) {
	pool := runnerDB(t)
	ctx := context.Background()
	const table = "mig06_concurrent_ops"
	pool.ExecContext(ctx, `DROP TABLE IF EXISTS mig06_concurrent_ops CASCADE`)
	defer pool.ExecContext(ctx, `DROP TABLE IF EXISTS mig06_concurrent_ops CASCADE`)
	if _, err := pool.ExecContext(ctx, `CREATE TABLE mig06_concurrent_ops(id BIGINT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	idx := Index{Name: "mig06_concurrent_ops_value_idx", Columns: []string{"value"}}
	for _, kind := range (PostgreSQLRenderer{}).Capabilities().NonTransactionalOperations {
		if kind == "drop_index_concurrently" {
			if _, err := pool.ExecContext(ctx, `CREATE INDEX mig06_concurrent_ops_value_idx ON mig06_concurrent_ops(value)`); err != nil {
				t.Fatal(err)
			}
		}
		result, err := (PostgreSQLRenderer{}).RenderOperations(2, []Operation{{Kind: kind, Table: table, Index: &idx}})
		if err != nil || !result.NonTransactional || result.Irreversible || result.Down == "" {
			t.Fatalf("%s: %+v %v", kind, result, err)
		}
		var before, after bool
		query := `SELECT to_regclass('mig06_concurrent_ops_value_idx') IS NOT NULL`
		if err := pool.QueryRowContext(ctx, query).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, result.Up); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.ExecContext(ctx, result.Down); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRowContext(ctx, query).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if before != after {
			t.Fatalf("%s did not restore index", kind)
		}
		if kind == "drop_index_concurrently" {
			if _, err := pool.ExecContext(ctx, `DROP INDEX mig06_concurrent_ops_value_idx`); err != nil {
				t.Fatal(err)
			}
		}
	}
}
