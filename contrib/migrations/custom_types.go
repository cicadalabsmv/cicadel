package migrations

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm/schema"
)

// CustomType explicitly maps an authored Go custom field/serializer to a built-in
// PostgreSQL storage type. Version records the application's field contract; old
// migration files retain it without loading that Go implementation.
type CustomType struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	SQL     string `json:"sql"`
}

var numericType = regexp.MustCompile(`^numeric\(([1-9][0-9]*),([0-9]+)\)$`)

func (t CustomType) validate() error {
	if err := validIdentifier(t.Name); err != nil {
		return err
	}
	if t.Version < 1 {
		return fmt.Errorf("custom field metadata needs a positive version")
	}
	switch t.SQL {
	case "uuid", "json", "jsonb", "date", "time", "timestamp", "timestamptz", "interval", "inet", "cidr", "macaddr", "numeric", "text", "bytea", "boolean", "smallint", "integer", "bigint", "double precision",
		"bigint[]", "integer[]", "text[]", "uuid[]":
		return nil
	}
	if match := numericType.FindStringSubmatch(t.SQL); match != nil {
		precision, _ := strconv.Atoi(match[1])
		scale, _ := strconv.Atoi(match[2])
		if precision <= 1000 && scale <= precision {
			return nil
		}
	}
	return fmt.Errorf("unsupported custom PostgreSQL storage type %q; use an explicit supported built-in type", t.SQL)
}

type SnapshotOptions struct {
	NamingStrategy schema.Namer
	References     []ReferenceState
	CustomTypes    map[string]CustomType
	IndexIncludes  map[string][]string
	Exclusions     map[string][]ExclusionConstraint
}

func SnapshotWithOptions(models []any, options SnapshotOptions) (State, error) {
	state, err := snapshot(models, options.NamingStrategy, options.References, options.CustomTypes, nil)
	if err != nil {
		return state, err
	}
	if err := applyIndexAndExclusionDeclarations(&state, options.IndexIncludes, options.Exclusions); err != nil {
		return State{}, err
	}
	return state, nil
}
func customColumn(f *schema.Field, registry map[string]CustomType) (Column, bool, error) {
	key := f.TagSettings["TYPE"]
	if key == "" {
		key = string(f.DataType)
	}
	typ, ok := registry[key]
	if !ok {
		if typ, ok = implicitType(key, f); !ok {
			return Column{}, false, nil
		}
	}
	if typ.Name == "" {
		typ.Name = key
	}
	if err := typ.validate(); err != nil {
		return Column{}, true, err
	}
	if f.AutoIncrement {
		return Column{}, true, fmt.Errorf("custom primary fields must disable auto-increment")
	}
	var def *Literal
	if f.HasDefaultValue {
		var err error
		if def, err = customDefault(typ, f.DefaultValue); err != nil {
			return Column{}, true, fmt.Errorf("field %s: %w", f.Name, err)
		}
	}
	if strings.TrimSpace(f.Comment) != "" {
		return Column{}, true, fmt.Errorf("custom field comments are unsupported")
	}
	return Column{Name: f.DBName, Type: "custom", Custom: &typ, Primary: f.PrimaryKey, NotNull: f.NotNull || f.PrimaryKey, Default: def}, true, nil
}

// implicitTypes are the PostgreSQL storage types a model may name directly, in a
// GORM type tag or through a field type's GormDataType, without registering a
// CustomType. None has a built-in column equivalent, so the mapping never
// changes how an existing plain field is recorded. Registry entries win.
var implicitTypes = map[string]bool{
	"uuid": true, "json": true, "jsonb": true, "numeric": true, "date": true, "time": true,
	"timestamp": true, "interval": true, "inet": true, "cidr": true, "macaddr": true,
	"bigint[]": true, "integer[]": true, "text[]": true, "uuid[]": true,
}

var sqlSpacing = regexp.MustCompile(`\s*([(),]|\[\])\s*`)

// implicitType maps a supported built-in storage type to version 1 field
// metadata named after the SQL, such as numeric_10_2 or bigint_array. A plain
// type's name equals its SQL, so a project that registered {Version: 1, SQL:
// "uuid"} under "uuid" records identical state after dropping the entry. A
// numeric field with GORM precision and scale tags becomes numeric(p,s).
func implicitType(key string, f *schema.Field) (CustomType, bool) {
	if f.TagSettings["TYPE"] == "" {
		switch schema.DataType(key) {
		case schema.Bool, schema.Int, schema.Uint, schema.Float, schema.String, schema.Time, schema.Bytes:
			// GORM's own kinds, such as time.Time, keep their built-in mapping.
			return CustomType{}, false
		}
	}
	sql := strings.ToLower(strings.Join(strings.Fields(key), " "))
	sql = sqlSpacing.ReplaceAllString(sql, "$1")
	if rest, ok := strings.CutPrefix(sql, "decimal"); ok {
		sql = "numeric" + rest
	}
	if sql == "numeric" && f.Precision > 0 {
		sql = fmt.Sprintf("numeric(%d,%d)", f.Precision, f.Scale)
	}
	if !implicitTypes[sql] && !numericType.MatchString(sql) {
		return CustomType{}, false
	}
	name := strings.NewReplacer("[]", "_array", "(", "_", ",", "_", ")", "").Replace(sql)
	return CustomType{Name: name, Version: 1, SQL: sql}, true
}

var (
	numericLiteral = regexp.MustCompile(`^[+-]?([0-9]+)(?:\.([0-9]+))?$`)
	uuidLiteral    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// customDefault records a literal database default for a custom column, such
// as default:0 on a numeric(10,2) money field. The literal is validated by the
// storage type: numerics must fit the precision and scale, integers their
// width, booleans must be true or false, uuid and json values must parse.
// Quotes around the GORM tag value are optional. Expressions and NULL are
// rejected, as for built-in fields.
func customDefault(typ CustomType, raw string) (*Literal, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "null") || strings.ContainsAny(raw, "()") {
		return nil, fmt.Errorf("custom field defaults must be a literal; expressions and NULL are unsupported")
	}
	value := raw
	if len(raw) >= 2 && (raw[0] == '\'' || raw[0] == '"') && raw[len(raw)-1] == raw[0] {
		value = raw[1 : len(raw)-1]
	}
	if strings.ContainsAny(value, "\x00\r\n") {
		return nil, fmt.Errorf("multiline/control-character defaults are unsupported")
	}
	invalid := fmt.Errorf("default %q is not a valid %s value", value, typ.SQL)
	switch sql := typ.SQL; {
	case sql == "numeric" || numericType.MatchString(sql):
		m := numericLiteral.FindStringSubmatch(value)
		if m == nil {
			return nil, invalid
		}
		if p := numericType.FindStringSubmatch(sql); p != nil {
			precision, _ := strconv.Atoi(p[1])
			scale, _ := strconv.Atoi(p[2])
			whole := strings.TrimLeft(m[1], "0")
			if len(m[2]) > scale || len(whole) > precision-scale {
				return nil, fmt.Errorf("default %q does not fit %s", value, sql)
			}
		}
		return &Literal{Kind: "numeric", Value: value}, nil
	case sql == "smallint" || sql == "integer" || sql == "bigint":
		bits := map[string]int{"smallint": 16, "integer": 32, "bigint": 64}[sql]
		n, err := strconv.ParseInt(value, 10, bits)
		if err != nil {
			return nil, invalid
		}
		return &Literal{Kind: "integer", Value: strconv.FormatInt(n, 10)}, nil
	case sql == "double precision":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, invalid
		}
		return &Literal{Kind: "float", Value: strconv.FormatFloat(f, 'g', -1, 64)}, nil
	case sql == "boolean":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, invalid
		}
		return &Literal{Kind: "bool", Value: strconv.FormatBool(b)}, nil
	case sql == "uuid":
		if !uuidLiteral.MatchString(value) {
			return nil, invalid
		}
	case sql == "json" || sql == "jsonb":
		if !json.Valid([]byte(value)) {
			return nil, invalid
		}
	case sql == "bytea":
		return nil, fmt.Errorf("bytea defaults are unsupported")
	case strings.HasSuffix(sql, "[]"):
		// PostgreSQL parses and checks the array literal, such as '{}'.
		if !strings.HasPrefix(value, "{") || !strings.HasSuffix(value, "}") {
			return nil, invalid
		}
	}
	// text, uuid, json and the date/time/network types take a string literal;
	// PostgreSQL coerces and checks it when the column is created.
	return &Literal{Kind: "string", Value: value}, nil
}
