package migrations

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Detect Cicadel connections without sending probing SQL to PostgreSQL.
func sqliteConnection(q queryer) bool {
	if _, ok := q.(sqliteTx); ok {
		return true
	}
	conn, ok := q.(*sql.Conn)
	if !ok {
		return false
	}
	var yes bool
	_ = conn.Raw(func(c any) error { _, yes = c.(interface{ SQLiteConnection() }); return nil })
	return yes
}

type sqliteTx struct{ *sql.Tx }

// These historical Goose files are schema-only. Pin both the original SQL
// and its reviewed snapshots via ReadHistory's fingerprint. Other imported
// SQL may have data effects and must never be skipped.
var accountsSchemaHistory = map[int64]string{
	1:  "c79f6bf1bc12484e7564e4a7d45abb583cccfa932a8b730e9d28b6ef7623d480",
	2:  "c2d889f4f3faa880bc010d0f80313613ed64710139a52404d3eb2d7dda67578e",
	3:  "621ee0987784ff74f57b543db9c4baea771f71826c497025ab8697dd74d5f01a",
	4:  "22e17227ef67b112d956c358f49f01fe9fcaa7b28e232aa36af57ee41ca8dcd2",
	5:  "3723d2b4e8de3b9b03e68958f533d2137037dc4558bd1bda303c872a593d7bc6",
	6:  "c57f43c020eabadb488d2270d6ab028202e8400b6699e59ee8748f2681468042",
	7:  "185146618c5c31ed9a7fedf6d203494bc145f328639b3d42b2e2ac8b2fbc7953",
	8:  "44415cc8c5558f6434291cb2f1b8840f111ceec41f7fbbe28eb7af693a914e8b",
	9:  "e3d13b0316a4ce41fdaf87b9bbd1faa9b2f58d51987d676216d4dedf7277d65f",
	10: "c1b094f3021b3279037ccbb82eaea0655b6d4686a4d59493c40051581cbb2563",
}

func (r Runner) applySQLite(ctx context.Context, conn *sql.Conn, opts ApplyOptions) error {
	if opts.LockTimeout != 0 || opts.StatementTimeout != 0 {
		return fmt.Errorf("sqlite: DDL timeout options require PostgreSQL")
	}
	// Cicadel's SQLite connector uses BEGIN IMMEDIATE, serializing the read
	// of history, DDL, verification and bookkeeping across competing runners.
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := sqliteTx{tx}
	var enabled int
	if err = tx.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&enabled); err != nil || enabled != 1 {
		return fmt.Errorf("sqlite: foreign key enforcement required")
	}
	if err = checkDirty(ctx, q); err != nil {
		return err
	}
	applied, err := r.applied(ctx, q)
	if err != nil {
		return err
	}
	steps, err := r.plan(applied, opts)
	if err != nil {
		return err
	}
	before, err := r.Catalog.state(applied)
	if err != nil {
		return err
	}
	if err = r.verifySQLite(ctx, q, before); err != nil {
		return err
	}
	for _, step := range steps {
		m := step.Migration
		if step.Down && !opts.AllowDataLoss {
			return fmt.Errorf("rollback requires AllowDataLoss")
		}
		portable := m.SchemaOnly
		if m.explicitOperations {
			portable = true
			for _, op := range m.Operations {
				switch op.Kind {
				case "create_table", "create_join_table", "add_column", "create_index", "add_unique", "add_foreign_key", "add_check":
				default:
					portable = false
				}
			}
		}
		if m.Ref.App == "accounts" && accountsSchemaHistory[m.Ref.Version] == m.SHA256 {
			portable = true
		}
		if !portable || m.NonTransactional || step.Replacement != nil {
			return fmt.Errorf("sqlite: %s requires PostgreSQL (nonportable SQL, replacement or concurrent operation)", m.Ref)
		}
		if step.Down {
			delete(applied, m.Ref)
		} else {
			applied[m.Ref] = m.SHA256
		}
	}
	// Compile a single transaction from the two validated catalog states.
	// This also avoids rebuilding empty legacy tables between schema-only steps.
	after, err := r.Catalog.state(applied)
	if err != nil {
		return err
	}
	if len(steps) > 0 {
		down := steps[0].Down
		for _, step := range steps {
			if step.Down != down {
				return fmt.Errorf("sqlite: apply and roll back in separate commands")
			}
		}
		from, to := before, after
		if down {
			from, to = after, before
		}
		ddl, err := (SQLiteRenderer{}).Render(from, to, RenderOptions{})
		if err != nil {
			return err
		}
		statement := ddl.Up
		if down {
			statement = ddl.Down
		}
		if statement != "" {
			if _, err = tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("sqlite: apply recorded schema: %w", err)
			}
		}
		for _, step := range steps {
			table := quote("cicadel_" + step.Migration.Ref.App + "_versions")
			if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+ledger+` (
    app TEXT NOT NULL, version INTEGER NOT NULL, sha256 TEXT NOT NULL,
    applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY(app,version)
) STRICT;
CREATE TABLE IF NOT EXISTS `+table+` (
    id INTEGER PRIMARY KEY, version_id INTEGER NOT NULL,
    is_applied INTEGER NOT NULL CHECK(is_applied IN (0,1)),
    tstamp TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
) STRICT`); err != nil {
				return err
			}
			if err = recordStep(ctx, tx, step); err != nil {
				return err
			}
		}
		if err = r.verifySQLite(ctx, q, after); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r Runner) verifySQLite(ctx context.Context, q queryer, state State) error {
	for _, m := range r.Catalog.Ordered() {
		for _, t := range m.Schema.Tables {
			if !slices.ContainsFunc(state.Tables, func(s Table) bool { return s.Name == t.Name }) {
				found, err := exists(ctx, q, t.Name)
				if err != nil {
					return err
				}
				if found {
					return fmt.Errorf("schema drift: unexpected managed table %s", t.Name)
				}
			}
		}
	}
	return verifySQLiteSchema(ctx, q, state)
}

func verifySQLiteSchema(ctx context.Context, q queryer, state State) error {
	for _, t := range state.Tables {
		// ALTER TABLE appends columns. Use the live order only, never the live
		// definitions, when regenerating the canonical CREATE statement.
		rows, err := q.QueryContext(ctx, "SELECT name FROM pragma_table_info(?) ORDER BY cid", t.Name)
		if err != nil {
			return err
		}
		order := map[string]int{}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			order[n] = len(order)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		t = cloneTable(t)
		slices.SortStableFunc(t.Columns, func(a, b Column) int { return order[a.Name] - order[b.Name] })
		ddl, err := sqliteTable(t)
		if err != nil {
			return err
		}
		want := map[string]string{t.Name: ddl}
		for _, i := range t.Indexes {
			stmt, err := sqliteIndex(t.Name, i)
			if err != nil {
				return err
			}
			want[i.Name] = stmt
		}
		rows, err = q.QueryContext(ctx, "SELECT name,sql FROM sqlite_schema WHERE tbl_name=? AND sql IS NOT NULL", t.Name)
		if err != nil {
			return err
		}
		got := map[string]string{}
		for rows.Next() {
			var n, s string
			if err := rows.Scan(&n, &s); err != nil {
				rows.Close()
				return err
			}
			got[n] = strings.TrimSpace(s)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("schema drift: SQLite table %s differs from recorded history", t.Name)
		}
	}
	return nil
}
