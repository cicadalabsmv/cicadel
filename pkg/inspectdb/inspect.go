// Package inspectdb introspects PostgreSQL schemas and registered Cicadel
// models to generate reviewable GORM model declarations and schema diagnostics.
package inspectdb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// Severity distinguishes informational notes from features requiring manual review.
type Severity string

const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
)

// Diagnostic reports an unmapped, ambiguous, or noteworthy schema detail.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	Table    string   `json:"table,omitempty"`
	Column   string   `json:"column,omitempty"`
	Message  string   `json:"message"`
}

// Config configures PostgreSQL catalog introspection.
type Config struct {
	// Schema is the PostgreSQL schema to inspect. Defaults to "public".
	Schema string
	// Tables restricts introspection to the named tables or views. When empty,
	// every user table (and view if IncludeViews is true) in Schema is inspected.
	Tables []string
	// IncludeViews includes regular views and materialized views as read-only
	// inspection targets.
	IncludeViews bool
	// IncludeInternal includes Cicadel/River/Goose bookkeeping tables when Tables
	// is empty. Explicitly named Tables are always inspected.
	IncludeInternal bool
}

// Schema is the introspected PostgreSQL catalog snapshot.
type Schema struct {
	Name          string       `json:"name"`
	ServerVersion string       `json:"server_version,omitempty"`
	Tables        []Table      `json:"tables"`
	Enums         []EnumType   `json:"enums,omitempty"`
	Diagnostics   []Diagnostic `json:"diagnostics,omitempty"`
}

// EnumType describes a PostgreSQL CREATE TYPE ... AS ENUM in the schema.
type EnumType struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// Table describes one introspected PostgreSQL table or view.
type Table struct {
	Schema           string            `json:"schema"`
	Name             string            `json:"name"`
	Kind             string            `json:"kind"` // table, partitioned_table, view, materialized_view
	Comment          string            `json:"comment,omitempty"`
	Columns          []Column          `json:"columns"`
	PrimaryKey       []string          `json:"primary_key,omitempty"`
	ForeignKeys      []ForeignKey      `json:"foreign_keys,omitempty"`
	Indexes          []Index           `json:"indexes,omitempty"`
	CheckConstraints []CheckConstraint `json:"check_constraints,omitempty"`
}

// Column describes one PostgreSQL column.
type Column struct {
	Name         string `json:"name"`
	Position     int    `json:"position"`
	SQLType      string `json:"sql_type"`
	TypeName     string `json:"type_name"`
	TypeCategory string `json:"type_category"`
	TypeKind     string `json:"type_kind"` // b=base, e=enum, d=domain, c=composite, r=range
	NotNull      bool   `json:"not_null"`
	Default      string `json:"default,omitempty"`
	Identity     string `json:"identity,omitempty"`  // "", "a" (ALWAYS), "d" (BY DEFAULT)
	Generated    string `json:"generated,omitempty"` // "", "s" (STORED), "v" (VIRTUAL)
	Serial       bool   `json:"serial,omitempty"`
	PrimaryKey   bool   `json:"primary_key,omitempty"`
	Comment      string `json:"comment,omitempty"`
}

// ForeignKey describes one PostgreSQL foreign-key constraint.
type ForeignKey struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"ref_schema"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
	OnDelete   string   `json:"on_delete,omitempty"`
	OnUpdate   string   `json:"on_update,omitempty"`
	Deferrable bool     `json:"deferrable,omitempty"`
	Deferred   bool     `json:"deferred,omitempty"`
}

// Index describes one valid PostgreSQL index or unique constraint.
type Index struct {
	Name           string   `json:"name"`
	Method         string   `json:"method"`
	Unique         bool     `json:"unique,omitempty"`
	Primary        bool     `json:"primary,omitempty"`
	Constraint     bool     `json:"constraint,omitempty"`
	Deferrable     bool     `json:"deferrable,omitempty"`
	Deferred       bool     `json:"deferred,omitempty"`
	Columns        []string `json:"columns,omitempty"`
	IncludeColumns []string `json:"include_columns,omitempty"`
	HasExpressions bool     `json:"has_expressions,omitempty"`
	Where          string   `json:"where,omitempty"`
	Definition     string   `json:"definition,omitempty"`
}

// CheckConstraint describes one table CHECK constraint.
type CheckConstraint struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

var schemaNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,62}$`)

// Inspect reads PostgreSQL catalog metadata from db without mutating any schema.
// It rejects non-PostgreSQL connections and unknown schemas or tables.
func Inspect(ctx context.Context, db *gorm.DB, cfg Config) (*Schema, error) {
	if db == nil {
		return nil, errors.New("inspectdb: database connection is required")
	}
	if db.Dialector.Name() != "postgres" {
		return nil, fmt.Errorf("inspectdb: unsupported database provider %q; Cicadel supports PostgreSQL only", db.Dialector.Name())
	}
	schemaName := strings.TrimSpace(cfg.Schema)
	if schemaName == "" {
		schemaName = "public"
	}
	if !schemaNamePattern.MatchString(schemaName) {
		return nil, fmt.Errorf("inspectdb: invalid PostgreSQL schema name %q", schemaName)
	}

	var schemaExists bool
	if err := db.WithContext(ctx).Raw(
		`SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = ?)`,
		schemaName,
	).Scan(&schemaExists).Error; err != nil {
		return nil, fmt.Errorf("inspectdb: check schema %q: %w", schemaName, err)
	}
	if !schemaExists {
		return nil, fmt.Errorf("inspectdb: PostgreSQL schema %q does not exist", schemaName)
	}

	var serverVersion string
	if err := db.WithContext(ctx).Raw(`SHOW server_version`).Scan(&serverVersion).Error; err != nil {
		return nil, fmt.Errorf("inspectdb: read server version: %w", err)
	}

	out := &Schema{
		Name:          schemaName,
		ServerVersion: serverVersion,
	}

	enums, err := loadEnums(ctx, db, schemaName)
	if err != nil {
		return nil, err
	}
	out.Enums = enums

	requested := map[string]bool{}
	for _, name := range cfg.Tables {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return nil, errors.New("inspectdb: table filter contains an empty name")
		}
		requested[trimmed] = true
	}

	relations, err := loadRelations(ctx, db, schemaName)
	if err != nil {
		return nil, err
	}

	found := map[string]bool{}
	var matched []relationRow
	var allOIDs []uint32
	var tableOIDs []uint32
	for _, rel := range relations {
		explicit := requested[rel.name]
		if len(requested) > 0 {
			if !explicit {
				continue
			}
			found[rel.name] = true
		} else {
			if !cfg.IncludeViews && (rel.kind == "view" || rel.kind == "materialized_view") {
				continue
			}
			if !cfg.IncludeInternal && isInternalTable(rel.name) {
				continue
			}
		}
		matched = append(matched, rel)
		allOIDs = append(allOIDs, rel.oid)
		if rel.kind == "table" || rel.kind == "partitioned_table" {
			tableOIDs = append(tableOIDs, rel.oid)
		}
	}

	if len(matched) > 0 {
		colsByOID, attnumByOID, err := loadColumnsBatch(ctx, db, allOIDs)
		if err != nil {
			return nil, fmt.Errorf("inspectdb: columns: %w", err)
		}
		var pksByOID map[uint32][]string
		var fksByOID map[uint32][]ForeignKey
		var checksByOID map[uint32][]CheckConstraint
		if len(tableOIDs) > 0 {
			pksByOID, fksByOID, checksByOID, err = loadConstraintsBatch(ctx, db, tableOIDs, attnumByOID)
			if err != nil {
				return nil, fmt.Errorf("inspectdb: constraints: %w", err)
			}
		}
		indexesByOID, err := loadIndexesBatch(ctx, db, allOIDs, attnumByOID)
		if err != nil {
			return nil, fmt.Errorf("inspectdb: indexes: %w", err)
		}

		out.Tables = make([]Table, 0, len(matched))
		for _, rel := range matched {
			tbl := Table{
				Schema:  rel.schema,
				Name:    rel.name,
				Kind:    rel.kind,
				Comment: rel.comment,
				Columns: colsByOID[rel.oid],
				Indexes: indexesByOID[rel.oid],
			}
			if rel.kind == "table" || rel.kind == "partitioned_table" {
				pks := pksByOID[rel.oid]
				tbl.PrimaryKey = pks
				if len(pks) > 0 {
					pkSet := make(map[string]bool, len(pks))
					for _, pk := range pks {
						pkSet[pk] = true
					}
					for i := range tbl.Columns {
						if pkSet[tbl.Columns[i].Name] {
							tbl.Columns[i].PrimaryKey = true
						}
					}
				}
				tbl.ForeignKeys = fksByOID[rel.oid]
				tbl.CheckConstraints = checksByOID[rel.oid]
			}
			out.Tables = append(out.Tables, tbl)
		}
	}

	if len(requested) > 0 {
		var missing []string
		for name := range requested {
			if !found[name] {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			slices.Sort(missing)
			return nil, fmt.Errorf("inspectdb: table(s) not found in schema %q: %s", schemaName, strings.Join(missing, ", "))
		}
	}

	return out, nil
}

type relationRow struct {
	oid     uint32
	schema  string
	name    string
	kind    string
	comment string
}

func loadRelations(ctx context.Context, db *gorm.DB, schemaName string) ([]relationRow, error) {
	rows, err := db.WithContext(ctx).Raw(`
		SELECT c.oid, n.nspname, c.relname, c.relkind::text, COALESCE(pg_catalog.obj_description(c.oid, 'pg_class'), '')
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ?
		  AND c.relkind IN ('r', 'p', 'v', 'm')
		  AND NOT c.relispartition
		ORDER BY c.relname
	`, schemaName).Rows()
	if err != nil {
		return nil, fmt.Errorf("inspectdb: list tables in %q: %w", schemaName, err)
	}
	defer rows.Close()

	var out []relationRow
	for rows.Next() {
		var r relationRow
		var relkind string
		if err := rows.Scan(&r.oid, &r.schema, &r.name, &relkind, &r.comment); err != nil {
			return nil, err
		}
		switch relkind {
		case "r":
			r.kind = "table"
		case "p":
			r.kind = "partitioned_table"
		case "v":
			r.kind = "view"
		case "m":
			r.kind = "materialized_view"
		default:
			r.kind = relkind
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func loadEnums(ctx context.Context, db *gorm.DB, schemaName string) ([]EnumType, error) {
	rows, err := db.WithContext(ctx).Raw(`
		SELECT t.typname, e.enumlabel
		FROM pg_catalog.pg_type t
		JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
		JOIN pg_catalog.pg_enum e ON e.enumtypid = t.oid
		WHERE n.nspname = ?
		  AND t.typtype = 'e'
		ORDER BY t.typname, e.enumsortorder
	`, schemaName).Rows()
	if err != nil {
		return nil, fmt.Errorf("inspectdb: list enums in %q: %w", schemaName, err)
	}
	defer rows.Close()

	byName := map[string]*EnumType{}
	var order []string
	for rows.Next() {
		var name, label string
		if err := rows.Scan(&name, &label); err != nil {
			return nil, err
		}
		e, ok := byName[name]
		if !ok {
			e = &EnumType{Name: name}
			byName[name] = e
			order = append(order, name)
		}
		e.Values = append(e.Values, label)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]EnumType, 0, len(order))
	for _, name := range order {
		out = append(out, *byName[name])
	}
	return out, nil
}

func loadColumnsBatch(ctx context.Context, db *gorm.DB, relOIDs []uint32) (map[uint32][]Column, map[uint32]map[int16]string, error) {
	rows, err := db.WithContext(ctx).Raw(`
		SELECT
			a.attrelid,
			a.attnum,
			a.attname,
			pg_catalog.format_type(a.atttypid, a.atttypmod) AS sql_type,
			t.typname,
			t.typcategory::text,
			t.typtype::text,
			a.attnotnull,
			COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), '') AS col_default,
			a.attidentity::text,
			a.attgenerated::text,
			COALESCE(pg_catalog.col_description(a.attrelid, a.attnum), ''),
			EXISTS (
				SELECT 1
				FROM pg_catalog.pg_depend d
				JOIN pg_catalog.pg_class seq ON seq.oid = d.objid AND seq.relkind = 'S'
				WHERE d.refobjid = a.attrelid
				  AND d.refobjsubid = a.attnum
				  AND d.deptype = 'a'
			) AS is_serial
		FROM pg_catalog.pg_attribute a
		JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
		LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		WHERE a.attrelid IN ?
		  AND a.attnum > 0
		  AND NOT a.attisdropped
		ORDER BY a.attrelid, a.attnum
	`, relOIDs).Rows()
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	colsByOID := make(map[uint32][]Column, len(relOIDs))
	attnumByOID := make(map[uint32]map[int16]string, len(relOIDs))
	for rows.Next() {
		var relOID uint32
		var attnum int16
		var c Column
		if err := rows.Scan(
			&relOID, &attnum, &c.Name, &c.SQLType, &c.TypeName, &c.TypeCategory,
			&c.TypeKind, &c.NotNull, &c.Default, &c.Identity, &c.Generated,
			&c.Comment, &c.Serial,
		); err != nil {
			return nil, nil, err
		}
		c.Position = int(attnum)
		c.Identity = strings.TrimSpace(c.Identity)
		c.Generated = strings.TrimSpace(c.Generated)
		// Only mark Serial when default actually invokes nextval on the owned sequence.
		if c.Serial && !strings.HasPrefix(strings.ToLower(c.Default), "nextval(") {
			c.Serial = false
		}
		m := attnumByOID[relOID]
		if m == nil {
			m = map[int16]string{}
			attnumByOID[relOID] = m
		}
		m[attnum] = c.Name
		colsByOID[relOID] = append(colsByOID[relOID], c)
	}
	return colsByOID, attnumByOID, rows.Err()
}

func loadConstraintsBatch(ctx context.Context, db *gorm.DB, relOIDs []uint32, attnumByOID map[uint32]map[int16]string) (map[uint32][]string, map[uint32][]ForeignKey, map[uint32][]CheckConstraint, error) {
	rows, err := db.WithContext(ctx).Raw(`
		SELECT
			c.conrelid,
			c.conname,
			c.contype::text,
			COALESCE(array_to_string(c.conkey::int2[], ','), '') AS conkeys,
			COALESCE(fn.nspname, '') AS ref_schema,
			COALESCE(fc.relname, '') AS ref_table,
			COALESCE((
				SELECT string_agg(fa.attname, ',' ORDER BY u.ord)
				FROM unnest(c.confkey) WITH ORDINALITY AS u(attnum, ord)
				JOIN pg_catalog.pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = u.attnum
			), '') AS ref_cols,
			c.confdeltype::text,
			c.confupdtype::text,
			c.condeferrable,
			c.condeferred,
			pg_catalog.pg_get_constraintdef(c.oid) AS condef
		FROM pg_catalog.pg_constraint c
		LEFT JOIN pg_catalog.pg_class fc ON fc.oid = c.confrelid
		LEFT JOIN pg_catalog.pg_namespace fn ON fn.oid = fc.relnamespace
		WHERE c.conrelid IN ?
		  AND c.contype IN ('p', 'f', 'c')
		ORDER BY c.conrelid, c.contype, c.conname
	`, relOIDs).Rows()
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()

	pksByOID := make(map[uint32][]string, len(relOIDs))
	fksByOID := make(map[uint32][]ForeignKey, len(relOIDs))
	checksByOID := make(map[uint32][]CheckConstraint, len(relOIDs))
	for rows.Next() {
		var relOID uint32
		var name, contype, conkeys, refSchema, refTable, refCols, delType, updType, condef string
		var deferrable, deferred bool
		if err := rows.Scan(&relOID, &name, &contype, &conkeys, &refSchema, &refTable, &refCols, &delType, &updType, &deferrable, &deferred, &condef); err != nil {
			return nil, nil, nil, err
		}
		colByAttnum := attnumByOID[relOID]
		switch contype {
		case "p":
			for _, num := range parseAttnums(conkeys) {
				if col, ok := colByAttnum[num]; ok {
					pksByOID[relOID] = append(pksByOID[relOID], col)
				}
			}
		case "f":
			var localCols []string
			for _, num := range parseAttnums(conkeys) {
				if col, ok := colByAttnum[num]; ok {
					localCols = append(localCols, col)
				}
			}
			var rCols []string
			if refCols != "" {
				rCols = strings.Split(refCols, ",")
			}
			fksByOID[relOID] = append(fksByOID[relOID], ForeignKey{
				Name:       name,
				Columns:    localCols,
				RefSchema:  refSchema,
				RefTable:   refTable,
				RefColumns: rCols,
				OnDelete:   fkAction(delType),
				OnUpdate:   fkAction(updType),
				Deferrable: deferrable,
				Deferred:   deferred,
			})
		case "c":
			expr := strings.TrimSpace(condef)
			if strings.HasPrefix(expr, "CHECK (") && strings.HasSuffix(expr, ")") {
				expr = strings.TrimSpace(expr[len("CHECK (") : len(expr)-1])
			}
			checksByOID[relOID] = append(checksByOID[relOID], CheckConstraint{Name: name, Expression: expr})
		}
	}
	return pksByOID, fksByOID, checksByOID, rows.Err()
}

func loadIndexesBatch(ctx context.Context, db *gorm.DB, relOIDs []uint32, attnumByOID map[uint32]map[int16]string) (map[uint32][]Index, error) {
	rows, err := db.WithContext(ctx).Raw(`
		SELECT
			i.indrelid,
			ic.relname,
			am.amname,
			i.indisunique,
			i.indisprimary,
			COALESCE(con.contype = 'u', false),
			COALESCE(con.condeferrable, false),
			COALESCE(con.condeferred, false),
			COALESCE(array_to_string(i.indkey::int2[], ','), ''),
			i.indnkeyatts,
			COALESCE(pg_catalog.pg_get_expr(i.indpred, i.indrelid), ''),
			pg_catalog.pg_get_indexdef(i.indexrelid)
		FROM pg_catalog.pg_index i
		JOIN pg_catalog.pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_catalog.pg_am am ON am.oid = ic.relam
		LEFT JOIN pg_catalog.pg_constraint con ON con.conindid = i.indexrelid AND con.contype = 'u'
		WHERE i.indrelid IN ?
		  AND i.indisvalid
		ORDER BY i.indrelid, ic.relname
	`, relOIDs).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uint32][]Index, len(relOIDs))
	for rows.Next() {
		var relOID uint32
		var idx Index
		var keyList string
		var nKeyAtts int
		if err := rows.Scan(
			&relOID, &idx.Name, &idx.Method, &idx.Unique, &idx.Primary,
			&idx.Constraint, &idx.Deferrable, &idx.Deferred,
			&keyList, &nKeyAtts, &idx.Where, &idx.Definition,
		); err != nil {
			return nil, err
		}
		colByAttnum := attnumByOID[relOID]
		attnums := parseAttnums(keyList)
		if nKeyAtts <= 0 || nKeyAtts > len(attnums) {
			nKeyAtts = len(attnums)
		}
		for i, num := range attnums {
			if i < nKeyAtts {
				if num == 0 {
					idx.HasExpressions = true
					continue
				}
				if col, ok := colByAttnum[num]; ok {
					idx.Columns = append(idx.Columns, col)
				}
			} else if col, ok := colByAttnum[num]; ok {
				idx.IncludeColumns = append(idx.IncludeColumns, col)
			}
		}
		out[relOID] = append(out[relOID], idx)
	}
	return out, rows.Err()
}

func parseAttnums(raw string) []int16 {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int16, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseInt(strings.TrimSpace(p), 10, 16)
		if err != nil {
			continue
		}
		out = append(out, int16(n))
	}
	return out
}

func fkAction(code string) string {
	switch strings.TrimSpace(code) {
	case "a":
		return "NO ACTION"
	case "r":
		return "RESTRICT"
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	default:
		return ""
	}
}

func isInternalTable(name string) bool {
	if strings.HasPrefix(name, "river_") || strings.HasPrefix(name, "goose_") {
		return true
	}
	if strings.HasPrefix(name, "cicadel_") && (strings.HasSuffix(name, "_migrations") || strings.HasSuffix(name, "_versions") || strings.HasSuffix(name, "_history")) {
		return true
	}
	return name == "cicadel_migrations" || name == "cicadel_migration_history"
}
