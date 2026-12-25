package migrations

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
)

// VerifySchema compares managed PostgreSQL tables against canonical catalog
// metadata produced by rendering the historical state in a temporary scratch
// schema. The transaction is always rolled back; no user rows are touched.
// It requires CREATE on the database. Unmanaged tables are deliberately ignored.
func VerifySchema(ctx context.Context, conn *sql.Conn, state State) error {
	if err := state.validate(); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if sqliteConnection(conn) {
		return verifySQLiteSchema(ctx, tx, state)
	}
	return verifySchemaTx(ctx, tx, state)
}
func verifySchemaTx(ctx context.Context, tx *sql.Tx, state State) error {
	var path string
	if err := tx.QueryRowContext(ctx, "SHOW search_path").Scan(&path); err != nil {
		return err
	}
	var actualSchema string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&actualSchema); err != nil {
		return err
	}
	actual, err := schemaSignature(ctx, tx, actualSchema, state)
	if err != nil {
		return err
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	scratch := "cicadel_verify_" + hex.EncodeToString(random[:])
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA "+quote(scratch)); err != nil {
		return fmt.Errorf("schema verification requires CREATE privilege: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+quote(scratch)+", pg_catalog"); err != nil {
		return err
	}
	var external State
	for _, reference := range state.References {
		for _, table := range reference.Tables {
			table.ForeignKeys = nil
			external.Tables = append(external.Tables, table)
		}
	}
	if len(external.Tables) > 0 {
		ops, err := Diff(State{}, external)
		if err != nil {
			return err
		}
		sql, _, err := postgresSQL(ops)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, sql); err != nil {
			return err
		}
	}
	ops, err := Diff(State{}, state)
	if err != nil {
		return err
	}
	up, _, err := postgresSQL(ops)
	if err != nil {
		return err
	}
	if strings.TrimSpace(up) != "" {
		if _, err := tx.ExecContext(ctx, up); err != nil {
			return err
		}
	}
	expected, err := schemaSignature(ctx, tx, scratch, state)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(actual, expected) {
		return fmt.Errorf("schema drift: managed tables differ from recorded historical state (columns, defaults, keys, indexes, constraints or triggers)")
	}
	if _, err := tx.ExecContext(ctx, "DROP SCHEMA "+quote(scratch)+" CASCADE"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SELECT set_config('search_path',$1,true)", path); err != nil {
		return err
	}
	return nil
}

// Catalog expressions are normalized by PostgreSQL itself in both schemas.
// Compare structured fields, not CREATE TABLE text or physical column order.
func schemaSignature(ctx context.Context, tx *sql.Tx, namespace string, state State) (map[string]string, error) {
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+quote(namespace)+", pg_catalog"); err != nil {
		return nil, err
	}
	result := make(map[string]string, len(state.Tables))
	if len(state.Tables) == 0 {
		return result, nil
	}
	var names strings.Builder
	names.WriteByte('{')
	for i, table := range state.Tables {
		if i > 0 {
			names.WriteByte(',')
		}
		names.WriteString(table.Name)
	}
	names.WriteByte('}')
	rows, err := tx.QueryContext(ctx, `SELECT c.relname, jsonb_build_object(
   'kind',c.relkind,'persistence',c.relpersistence,
   'columns',(SELECT jsonb_agg(jsonb_build_array(a.attname,format_type(a.atttypid,a.atttypmod),a.attnotnull,a.attidentity,a.attgenerated,a.attcollation,pg_get_expr(d.adbin,d.adrelid),
    (SELECT jsonb_build_array(sqc.relname,s.seqstart,s.seqincrement,s.seqmin,s.seqmax,s.seqcache,s.seqcycle) FROM pg_depend dep JOIN pg_sequence s ON s.seqrelid=dep.objid JOIN pg_class sqc ON sqc.oid=s.seqrelid WHERE dep.refobjid=c.oid AND dep.refobjsubid=a.attnum AND dep.classid='pg_class'::regclass)) ORDER BY a.attname) FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
   'indexes',(SELECT jsonb_agg(jsonb_build_array(ic.relname,i.indisunique,i.indisprimary,i.indisvalid,i.indnullsnotdistinct,i.indoption::text,i.indclass::text,i.indcollation::text,am.amname,pg_get_expr(i.indpred,i.indrelid), (SELECT jsonb_agg(pg_get_indexdef(i.indexrelid,n,true) ORDER BY n) FROM generate_series(1,i.indnatts) n)) ORDER BY ic.relname) FROM pg_index i JOIN pg_class ic ON ic.oid=i.indexrelid JOIN pg_am am ON am.oid=ic.relam WHERE i.indrelid=c.oid),
   'constraints',(SELECT jsonb_agg(jsonb_build_array(co.conname,co.contype,co.condeferrable,co.condeferred,co.convalidated,pg_get_constraintdef(co.oid,true)) ORDER BY co.conname) FROM pg_constraint co WHERE co.conrelid=c.oid AND co.contype<>'n'),
   'triggers',(SELECT count(*) FROM pg_trigger WHERE tgrelid=c.oid AND NOT tgisinternal),
   'rls',c.relrowsecurity,'force_rls',c.relforcerowsecurity
  )::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname = ANY($2::text[])`, namespace, names.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var signature sql.NullString
		if err := rows.Scan(&name, &signature); err != nil {
			return nil, err
		}
		result[name] = signature.String
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, table := range state.Tables {
		if _, ok := result[table.Name]; !ok {
			return nil, fmt.Errorf("schema drift: missing table %s.%s", namespace, table.Name)
		}
	}
	return result, nil
}

// Adopt records checksums for an existing, contiguous Goose-applied prefix after
// comparing the actual managed schema to its historical snapshot. It does not
// mark unapplied SQL as applied or invent a baseline for handwritten histories.
func (r Runner) Adopt(ctx context.Context) error {
	return r.withLock(ctx, func(conn *sql.Conn) error {
		if sqliteConnection(conn) {
			return fmt.Errorf("Adopt requires PostgreSQL")
		}
		if err := checkDirty(ctx, conn); err != nil {
			return err
		}
		applied := map[Ref]string{}
		apps := map[string][]Migration{}
		for _, m := range r.Catalog.Ordered() {
			apps[m.Ref.App] = append(apps[m.Ref.App], m)
		}
		for app, ms := range apps {
			table := "cicadel_" + app + "_versions"
			present, err := exists(ctx, conn, table)
			if err != nil {
				return err
			}
			if !present {
				return fmt.Errorf("cannot adopt %s: Goose history is missing", app)
			}
			rows, err := conn.QueryContext(ctx, "SELECT version_id FROM (SELECT DISTINCT ON (version_id) version_id,is_applied FROM "+quote(table)+" ORDER BY version_id,id DESC) versions WHERE is_applied AND version_id>0 ORDER BY version_id")
			if err != nil {
				return err
			}
			var versions []int64
			for rows.Next() {
				var v int64
				if err := rows.Scan(&v); err != nil {
					rows.Close()
					return err
				}
				versions = append(versions, v)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			if len(versions) > len(ms) {
				return fmt.Errorf("missing applied history for %s", app)
			}
			available := map[int64]Migration{}
			for _, m := range ms {
				available[m.Ref.Version] = m
			}
			for _, v := range versions {
				m, ok := available[v]
				if !ok {
					return fmt.Errorf("missing applied migration %s:%d", app, v)
				}
				applied[m.Ref] = m.SHA256
			}

		}
		if _, err := r.Catalog.Plan(applied, nil); err != nil {
			return err
		}
		if err := r.verifyApplied(ctx, conn, applied); err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+ledger+" (app TEXT NOT NULL,version BIGINT NOT NULL,sha256 TEXT NOT NULL,applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,PRIMARY KEY(app,version))"); err != nil {
			return err
		}
		// Never overwrite an existing checksum: adoption is not history repair.
		rows, err := tx.QueryContext(ctx, "SELECT app,version,sha256 FROM "+ledger)
		if err != nil {
			return err
		}
		for rows.Next() {
			var ref Ref
			var hash string
			if err := rows.Scan(&ref.App, &ref.Version, &hash); err != nil {
				rows.Close()
				return err
			}
			if applied[ref] != hash {
				rows.Close()
				return fmt.Errorf("existing checksum cannot be rewritten: %s", ref)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for ref, hash := range applied {
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+ledger+"(app,version,sha256) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", ref.App, ref.Version, hash); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}

func (r Runner) Verify(ctx context.Context) error {
	return r.withLock(ctx, func(conn *sql.Conn) error {
		if err := checkDirty(ctx, conn); err != nil {
			return err
		}
		applied, err := r.applied(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := r.Catalog.Plan(applied, nil); err != nil {
			return err
		}
		return r.verifyApplied(ctx, conn, applied)
	})
}

func (r Runner) verifyApplied(ctx context.Context, conn *sql.Conn, applied map[Ref]string) error {
	owned := map[string]bool{}
	for _, migration := range r.Catalog.migrations {
		for _, t := range migration.Schema.Tables {
			owned[t.Name] = true
		}
	}
	state, err := r.Catalog.state(applied)
	if err != nil {
		return err
	}

	for _, t := range state.Tables {
		delete(owned, t.Name)
	}
	for name := range owned {
		present, err := exists(ctx, conn, quote(name))
		if err != nil {
			return err
		}
		if present {
			return fmt.Errorf("schema drift: managed table %s exists outside the applied state", name)
		}
	}
	return VerifySchema(ctx, conn, state)
}
