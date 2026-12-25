package pgsearch

import (
	"encoding/json"
	"fmt"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// jsonbOpExpr renders PostgreSQL JSONB key-existence operators using
// OPERATOR(pg_catalog.<op>) so PostgreSQL's jsonb_ops GIN index is used while
// avoiding GORM's '?' placeholder scanner on the literal operator token.
type jsonbOpExpr struct {
	col  string
	op   string // "?", "?|", or "?&"
	arg  any
	cast string // "" or "::text[]"
}

func (e jsonbOpExpr) Build(builder clause.Builder) {
	builder.WriteString(e.col)
	builder.WriteString(" OPERATOR(pg_catalog.")
	builder.WriteString(e.op)
	builder.WriteString(") ")
	builder.AddVar(builder, e.arg)
	if e.cast != "" {
		builder.WriteString(e.cast)
	}
}

// JSONContains returns a GORM scope filtering rows where the PostgreSQL jsonb
// column contains value (`column @> ?::jsonb`).
func JSONContains(column string, value any) (func(*gorm.DB) *gorm.DB, error) {
	return jsonBinaryScope(column, "@>", value)
}

// JSONContainedBy returns a GORM scope filtering rows where the PostgreSQL
// jsonb column is contained by value (`column <@ ?::jsonb`).
func JSONContainedBy(column string, value any) (func(*gorm.DB) *gorm.DB, error) {
	return jsonBinaryScope(column, "<@", value)
}

func jsonBinaryScope(column, op string, value any) (func(*gorm.DB) *gorm.DB, error) {
	qCol, err := quoteColumnRef(column)
	if err != nil {
		return nil, fmt.Errorf("pgsearch: invalid jsonb column: %w", err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("pgsearch: encode jsonb filter: %w", err)
	}
	sql := qCol + " " + op + " ?::jsonb"
	arg := string(encoded)
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Where(sql, arg)
	}, nil
}

// JSONHasKey returns a GORM scope filtering rows where the jsonb column has
// top-level key (`column OPERATOR(pg_catalog.?) ?`), enabling PostgreSQL
// jsonb_ops GIN index scans without conflicting with GORM's '?' placeholder.
func JSONHasKey(column, key string) (func(*gorm.DB) *gorm.DB, error) {
	qCol, err := quoteColumnRef(column)
	if err != nil {
		return nil, fmt.Errorf("pgsearch: invalid jsonb column: %w", err)
	}
	expr := jsonbOpExpr{col: qCol, op: "?", arg: key}
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Where(expr)
	}, nil
}

// JSONHasAnyKey returns a GORM scope filtering rows where the jsonb column has
// at least one of keys (`column OPERATOR(pg_catalog.?|) ?::text[]`).
func JSONHasAnyKey(column string, keys []string) (func(*gorm.DB) *gorm.DB, error) {
	return jsonKeysScope(column, "?|", keys)
}

// JSONHasAllKeys returns a GORM scope filtering rows where the jsonb column
// contains every key in keys (`column OPERATOR(pg_catalog.?&) ?::text[]`).
func JSONHasAllKeys(column string, keys []string) (func(*gorm.DB) *gorm.DB, error) {
	return jsonKeysScope(column, "?&", keys)
}

func jsonKeysScope(column, op string, keys []string) (func(*gorm.DB) *gorm.DB, error) {
	qCol, err := quoteColumnRef(column)
	if err != nil {
		return nil, fmt.Errorf("pgsearch: invalid jsonb column: %w", err)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("pgsearch: at least one key is required")
	}
	copied := append(fields.TextArray(nil), keys...)
	expr := jsonbOpExpr{col: qCol, op: op, arg: copied, cast: "::text[]"}
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Where(expr)
	}, nil
}

// JSONPathEquals returns a GORM scope filtering rows where the text value at
// path in the jsonb column equals expected (`column #>> ?::text[] = ?`).
func JSONPathEquals(column string, path []string, expected string) (func(*gorm.DB) *gorm.DB, error) {
	qCol, err := quoteColumnRef(column)
	if err != nil {
		return nil, fmt.Errorf("pgsearch: invalid jsonb column: %w", err)
	}
	if len(path) == 0 {
		return nil, fmt.Errorf("pgsearch: jsonb path must not be empty")
	}
	copied := append(fields.TextArray(nil), path...)
	sql := qCol + " #>> ?::text[] = ?"
	return func(tx *gorm.DB) *gorm.DB {
		if tx.Dialector.Name() == "sqlite" {
			tx.AddError(fmt.Errorf("pgsearch requires PostgreSQL"))
			return tx
		}
		return tx.Where(sql, copied, expected)
	}, nil
}
