package migrations

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm/schema"
)

// maxVarcharSize is PostgreSQL's largest varchar length.
const maxVarcharSize = 10485760

// acceptedTypeSpellings lists every explicit `gorm:"type:..."` spelling
// makemigrations accepts without a registered CustomType. Errors quote it so
// a rejected tag names its alternatives.
const acceptedTypeSpellings = "text, varchar, varchar(n), character varying, character varying(n), " +
	"boolean, smallint, integer, bigint, double precision, timestamptz, bytea, " +
	"uuid, json, jsonb, numeric, numeric(p,s), date, time, timestamp, interval, inet, cidr, macaddr, " +
	"bigint[], integer[], text[] and uuid[]"

var sizedVarchar = regexp.MustCompile(`^(?:varchar|character varying)\(([0-9]+)\)$`)

// builtinAliases maps an explicit PostgreSQL type spelling to the built-in
// column type an untagged Go field of the listed GORM kinds already records.
// A tagged field therefore records exactly the state of the untagged field,
// and adding or removing the tag never produces a migration by itself.
var builtinAliases = map[string]struct {
	column string
	kinds  []schema.DataType
	goType string
}{
	"text":                     {"text", []schema.DataType{schema.String}, "string"},
	"varchar":                  {"text", []schema.DataType{schema.String}, "string"},
	"character varying":        {"text", []schema.DataType{schema.String}, "string"},
	"boolean":                  {"bool", []schema.DataType{schema.Bool}, "bool"},
	"bool":                     {"bool", []schema.DataType{schema.Bool}, "bool"},
	"smallint":                 {"int16", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"int2":                     {"int16", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"integer":                  {"int32", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"int":                      {"int32", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"int4":                     {"int32", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"bigint":                   {"int64", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"int8":                     {"int64", []schema.DataType{schema.Int, schema.Uint}, "integer"},
	"double precision":         {"float64", []schema.DataType{schema.Float}, "float"},
	"float8":                   {"float64", []schema.DataType{schema.Float}, "float"},
	"timestamptz":              {"time", []schema.DataType{schema.Time}, "time.Time"},
	"timestamp with time zone": {"time", []schema.DataType{schema.Time}, "time.Time"},
	"bytea":                    {"bytes", []schema.DataType{schema.Bytes}, "[]byte"},
}

// normalizeSQLType lowercases a type spelling, collapses its whitespace and
// removes spaces around parentheses, commas and array brackets.
func normalizeSQLType(raw string) string {
	sql := strings.ToLower(strings.Join(strings.Fields(raw), " "))
	return sqlSpacing.ReplaceAllString(sql, "$1")
}

// builtinAlias resolves an explicit type tag that spells a built-in mapping,
// such as gorm:"type:text" or gorm:"type:varchar(255)" on a string field. It
// reports ok=false for an untagged field and for a spelling that is not a
// built-in alias. A registered CustomType with the same key wins before this
// is consulted.
func builtinAlias(f *schema.Field) (column string, size int, ok bool, err error) {
	raw := f.TagSettings["TYPE"]
	if strings.TrimSpace(raw) == "" {
		return "", 0, false, nil
	}
	sql := normalizeSQLType(raw)
	kind := f.GORMDataType
	if match := sizedVarchar.FindStringSubmatch(sql); match != nil {
		if kind != schema.String {
			return "", 0, false, fmt.Errorf("explicit type %q needs a Go string field; register a CustomType for other Go types", raw)
		}
		n, convErr := strconv.Atoi(match[1])
		if convErr != nil || n < 1 || n > maxVarcharSize {
			return "", 0, false, fmt.Errorf("explicit type %q needs a length between 1 and %d", raw, maxVarcharSize)
		}
		if f.Size != 0 && f.Size != n {
			return "", 0, false, fmt.Errorf("explicit type %q conflicts with size:%d; keep one length", raw, f.Size)
		}
		return "varchar", n, true, nil
	}
	alias, known := builtinAliases[sql]
	if !known {
		return "", 0, false, nil
	}
	matches := false
	for _, candidate := range alias.kinds {
		matches = matches || candidate == kind
	}
	if !matches {
		return "", 0, false, fmt.Errorf("explicit type %q needs a Go %s field; register a CustomType for other Go types", raw, alias.goType)
	}
	if alias.column == "text" && sql != "text" && f.Size > 0 {
		// An unsized varchar with a size tag is varchar(size), as for an
		// untagged sized string.
		return "varchar", f.Size, true, nil
	}
	return alias.column, 0, true, nil
}

// unsupportedColumn explains why a field has no recorded column mapping and
// names the accepted alternatives.
func unsupportedColumn(f *schema.Field) error {
	switch {
	case f.Serializer != nil:
		return fmt.Errorf("serializer fields need an explicit storage type: add a type tag such as type:jsonb or register a CustomType")
	case strings.TrimSpace(f.Comment) != "":
		return fmt.Errorf("column comments are unsupported; remove the comment tag")
	case f.TagSettings["TYPE"] != "":
		return fmt.Errorf("unsupported explicit SQL type %q; accepted spellings are %s (case-insensitive), or register a CustomType", f.TagSettings["TYPE"], acceptedTypeSpellings)
	}
	return fmt.Errorf("precision and scale tags need an explicit numeric type: use type:numeric(p,s) or register a CustomType")
}
