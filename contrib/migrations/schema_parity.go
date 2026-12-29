package migrations

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/cicadalabsmv/cicadel"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// SchemaFindingKind constants classify drift between GORM model structs and
// the live database schema.
const (
	SchemaMissingTable       = "missing_table"
	SchemaMissingColumn      = "missing_column"
	SchemaColumnTypeMismatch = "column_type_mismatch"
	SchemaNullableMismatch   = "nullable_mismatch"
	SchemaPrimaryKeyMismatch = "primary_key_mismatch"
	SchemaDefaultMismatch    = "default_mismatch"
	SchemaInvalidGORMDefault = "invalid_gorm_default"
)

// SchemaFinding reports one schema parity mismatch between a GORM model struct
// and the actual migrated database table/columns.
type SchemaFinding struct {
	Kind     string `json:"kind"`
	Model    string `json:"model,omitempty"`
	Table    string `json:"table"`
	Field    string `json:"field,omitempty"`
	Column   string `json:"column,omitempty"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Message  string `json:"message"`
	FixHint  string `json:"fix_hint,omitempty"`
}

// CheckRegisteredSchemaParity is a typed wrapper around CheckSchemaParity for
// cicadel.Application.Models() registrations.
func CheckRegisteredSchemaParity(ctx context.Context, db *gorm.DB, models []cicadel.RegisteredModel) ([]SchemaFinding, error) {
	items := make([]any, len(models))
	for i := range models {
		items[i] = models[i]
	}
	return CheckSchemaParity(ctx, db, items)
}

// CheckSchemaParity inspects db read-only and compares each model's GORM schema
// against the live database tables, columns, primary keys, nullability, types,
// and defaults. Each entry in models may be a struct value, struct pointer,
// cicadel.Model, or cicadel.RegisteredModel. It supports both PostgreSQL and
// pure-Go SQLite.
func CheckSchemaParity(ctx context.Context, db *gorm.DB, models []any) ([]SchemaFinding, error) {
	if db == nil {
		return nil, fmt.Errorf("migrations.CheckSchemaParity: database is nil")
	}
	dialect := db.Dialector.Name()
	if dialect != "postgres" && dialect != "sqlite" {
		return nil, fmt.Errorf("migrations.CheckSchemaParity: unsupported database provider %q (expected postgres or sqlite)", dialect)
	}
	if len(models) == 0 {
		return nil, nil
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("migrations.CheckSchemaParity: acquire sql.DB: %w", err)
	}

	var pgSchema string
	if dialect == "postgres" {
		if err := sqlDB.QueryRowContext(ctx, "SELECT current_schema()").Scan(&pgSchema); err != nil {
			return nil, fmt.Errorf("migrations.CheckSchemaParity: read current_schema: %w", err)
		}
		if pgSchema == "" {
			pgSchema = "public"
		}
	}

	var findings []SchemaFinding
	tableCache := map[string]liveTableInfo{}

	for _, rawModel := range models {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		modelVal, modelLabel, declaredTable, err := unwrapParityModel(rawModel)
		if err != nil {
			return nil, fmt.Errorf("migrations.CheckSchemaParity: %w", err)
		}

		stmt := &gorm.Statement{DB: db}
		var (
			tableName string
			fields    []*schema.Field
		)
		if err := stmt.Parse(modelVal); err != nil {
			fallbackTable, fallbackFields, hasInvalidDefault := parseFallbackStructSchema(modelVal, declaredTable, db.Config.NamingStrategy)
			if !hasInvalidDefault && !strings.Contains(strings.ToLower(err.Error()), "default value") {
				return nil, fmt.Errorf("migrations.CheckSchemaParity: parse model %s: %w", modelLabel, err)
			}
			tableName = fallbackTable
			fields = fallbackFields
		} else {
			tableName = stmt.Schema.Table
			fields = stmt.Schema.Fields
		}

		if declaredTable != "" && declaredTable != tableName {
			findings = append(findings, SchemaFinding{
				Kind:     SchemaMissingTable,
				Model:    modelLabel,
				Table:    declaredTable,
				Expected: declaredTable,
				Actual:   tableName,
				Message:  fmt.Sprintf("model %s declares table %q but GORM maps it to %q", modelLabel, declaredTable, tableName),
				FixHint:  fmt.Sprintf("Implement TableName() string returning %q on %s or update cicadel.ModelOf to match GORM's table name %q.", declaredTable, modelLabel, tableName),
			})
			tableName = declaredTable
		}

		live, cached := tableCache[tableName]
		if !cached {
			live, err = inspectLiveTable(ctx, sqlDB, dialect, pgSchema, tableName)
			if err != nil {
				return nil, fmt.Errorf("migrations.CheckSchemaParity: inspect table %q: %w", tableName, err)
			}
			tableCache[tableName] = live
		}

		if !live.exists {
			findings = append(findings, SchemaFinding{
				Kind:     SchemaMissingTable,
				Model:    modelLabel,
				Table:    tableName,
				Expected: tableName,
				Actual:   "<missing>",
				Message:  fmt.Sprintf("model %s expects table %q, which does not exist in %s", modelLabel, tableName, dialect),
				FixHint:  "Apply pending migrations with `go run manage.go migrate`, or generate a migration with `go run manage.go makemigrations <app>` (or fix TableName() on the model struct).",
			})
			continue
		}

		for _, f := range fields {
			if f.DBName == "" || f.IgnoreMigration {
				continue
			}
			liveCol, ok := live.columns[f.DBName]
			if !ok {
				findings = append(findings, SchemaFinding{
					Kind:     SchemaMissingColumn,
					Model:    modelLabel,
					Table:    tableName,
					Field:    f.Name,
					Column:   f.DBName,
					Expected: f.DBName,
					Actual:   "<missing>",
					Message:  fmt.Sprintf("model %s field %s maps to column %s.%s, which does not exist in the live table", modelLabel, f.Name, tableName, f.DBName),
					FixHint:  fmt.Sprintf("Check `gorm:\"column:...\"` on %s.%s or generate and apply a migration adding column %q to %q.", modelLabel, f.Name, f.DBName, tableName),
				})
				continue
			}

			// 1. Primary key parity.
			if f.PrimaryKey && !liveCol.primaryKey {
				findings = append(findings, SchemaFinding{
					Kind:     SchemaPrimaryKeyMismatch,
					Model:    modelLabel,
					Table:    tableName,
					Field:    f.Name,
					Column:   f.DBName,
					Expected: "PRIMARY KEY",
					Actual:   "non-primary column",
					Message:  fmt.Sprintf("model %s field %s marks %s.%s as primaryKey, but live column is not a primary key", modelLabel, f.Name, tableName, f.DBName),
					FixHint:  fmt.Sprintf("Align `gorm:\"primaryKey\"` on %s.%s with the migrated primary key of %q.", modelLabel, f.Name, tableName),
				})
			} else if !f.PrimaryKey && liveCol.primaryKey {
				findings = append(findings, SchemaFinding{
					Kind:     SchemaPrimaryKeyMismatch,
					Model:    modelLabel,
					Table:    tableName,
					Field:    f.Name,
					Column:   f.DBName,
					Expected: "non-primary column",
					Actual:   "PRIMARY KEY",
					Message:  fmt.Sprintf("live column %s.%s is a primary key, but model %s field %s is not marked primaryKey", tableName, f.DBName, modelLabel, f.Name),
					FixHint:  fmt.Sprintf("Add `gorm:\"primaryKey\"` to %s.%s or update the table's primary key migration.", modelLabel, f.Name),
				})
			}

			// 2. Nullability parity (explicit NOT NULL or pointer/sql.Null* mismatch).
			if finding := checkNullabilityParity(modelLabel, tableName, f, liveCol); finding != nil {
				findings = append(findings, *finding)
			}

			// 3. Column type family parity.
			if finding := checkColumnTypeParity(dialect, modelLabel, tableName, f, liveCol); finding != nil {
				findings = append(findings, *finding)
			}

			// 4. Default tag validity and parity.
			if finding := checkDefaultParity(modelLabel, tableName, f, liveCol); finding != nil {
				findings = append(findings, *finding)
			}
		}
	}

	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Field < b.Field
	})
	return findings, nil
}

func unwrapParityModel(raw any) (val any, label string, declaredTable string, err error) {
	if raw == nil {
		return nil, "", "", fmt.Errorf("nil model")
	}
	switch m := raw.(type) {
	case cicadel.RegisteredModel:
		if m.Type == nil {
			return nil, "", "", fmt.Errorf("registered model %s.%s has nil type", m.App, m.Name)
		}
		lbl := m.Name
		if m.App != "" {
			lbl = m.App + "." + m.Name
		}
		return reflect.New(m.Type).Interface(), lbl, m.Table, nil
	case *cicadel.RegisteredModel:
		if m == nil || m.Type == nil {
			return nil, "", "", fmt.Errorf("nil registered model")
		}
		lbl := m.Name
		if m.App != "" {
			lbl = m.App + "." + m.Name
		}
		return reflect.New(m.Type).Interface(), lbl, m.Table, nil
	case cicadel.Model:
		if m.Type == nil {
			return nil, "", "", fmt.Errorf("model %s has nil type", m.Name)
		}
		return reflect.New(m.Type).Interface(), m.Name, m.Table, nil
	case *cicadel.Model:
		if m == nil || m.Type == nil {
			return nil, "", "", fmt.Errorf("nil model")
		}
		return reflect.New(m.Type).Interface(), m.Name, m.Table, nil
	}

	typ := reflect.TypeOf(raw)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return nil, "", "", fmt.Errorf("model must be a struct, struct pointer, cicadel.Model, or cicadel.RegisteredModel (got %T)", raw)
	}
	return raw, typ.Name(), "", nil
}

type liveColumnInfo struct {
	name         string
	dataType     string
	udtName      string
	notNull      bool
	primaryKey   bool
	hasDefault   bool
	defaultRaw   string
	isIdentity   bool
	cicadelCheck string
}

type liveTableInfo struct {
	exists  bool
	columns map[string]liveColumnInfo
}

func inspectLiveTable(ctx context.Context, sqlDB *sql.DB, dialect, pgSchema, tableName string) (liveTableInfo, error) {
	switch dialect {
	case "sqlite":
		return inspectSQLiteLiveTable(ctx, sqlDB, tableName)
	case "postgres":
		return inspectPostgresLiveTable(ctx, sqlDB, pgSchema, tableName)
	default:
		return liveTableInfo{}, fmt.Errorf("unsupported dialect %q", dialect)
	}
}

func inspectSQLiteLiveTable(ctx context.Context, sqlDB *sql.DB, tableName string) (liveTableInfo, error) {
	var createSQL sql.NullString
	err := sqlDB.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", tableName).Scan(&createSQL)
	if errors.Is(err, sql.ErrNoRows) {
		return liveTableInfo{exists: false}, nil
	}
	if err != nil {
		return liveTableInfo{}, err
	}

	checksByCol := extractSQLiteCicadelTypeChecks(createSQL.String)

	rows, err := sqlDB.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY cid`, tableName)
	if err != nil {
		return liveTableInfo{}, err
	}
	defer rows.Close()

	cols := map[string]liveColumnInfo{}
	for rows.Next() {
		var (
			name       string
			colType    string
			notNullInt int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&name, &colType, &notNullInt, &dflt, &pk); err != nil {
			return liveTableInfo{}, err
		}
		isIntPK := pk > 0 && strings.EqualFold(strings.TrimSpace(colType), "INTEGER")
		cols[name] = liveColumnInfo{
			name:         name,
			dataType:     strings.TrimSpace(colType),
			notNull:      notNullInt != 0 || isIntPK,
			primaryKey:   pk > 0,
			hasDefault:   dflt.Valid,
			defaultRaw:   dflt.String,
			isIdentity:   isIntPK,
			cicadelCheck: checksByCol[name],
		}
	}
	if err := rows.Err(); err != nil {
		return liveTableInfo{}, err
	}
	return liveTableInfo{exists: true, columns: cols}, nil
}

func extractSQLiteCicadelTypeChecks(createSQL string) map[string]string {
	out := map[string]string{}
	const marker = `"cicadel:type:`
	pos := 0
	for {
		idx := strings.Index(createSQL[pos:], marker)
		if idx < 0 {
			break
		}
		nameStart := pos + idx + len(marker)
		nameEndRel := strings.IndexByte(createSQL[nameStart:], '"')
		if nameEndRel < 0 {
			break
		}
		colName := createSQL[nameStart : nameStart+nameEndRel]
		restStart := nameStart + nameEndRel + 1
		checkRel := strings.Index(strings.ToUpper(createSQL[restStart:]), "CHECK")
		if checkRel < 0 {
			pos = restStart
			continue
		}
		parenRel := strings.IndexByte(createSQL[restStart+checkRel:], '(')
		if parenRel < 0 {
			pos = restStart
			continue
		}
		openIdx := restStart + checkRel + parenRel
		depth := 0
		inQuote := false
		closeIdx := -1
		for i := openIdx; i < len(createSQL); i++ {
			ch := createSQL[i]
			if ch == '\'' {
				if inQuote && i+1 < len(createSQL) && createSQL[i+1] == '\'' {
					i++
					continue
				}
				inQuote = !inQuote
				continue
			}
			if inQuote {
				continue
			}
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 {
					closeIdx = i
					break
				}
			}
		}
		if closeIdx > openIdx {
			out[colName] = createSQL[openIdx+1 : closeIdx]
			pos = closeIdx + 1
		} else {
			pos = openIdx + 1
		}
	}
	return out
}

func inferModelTableName(modelVal any, namer schema.Namer) string {
	if tabler, ok := modelVal.(schema.Tabler); ok {
		return tabler.TableName()
	}
	typ := reflect.TypeOf(modelVal)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if namer == nil {
		namer = schema.NamingStrategy{}
	}
	return namer.TableName(typ.Name())
}

func parseFallbackStructSchema(modelVal any, declaredTable string, namer schema.Namer) (tableName string, fields []*schema.Field, hasInvalidDefault bool) {
	if namer == nil {
		namer = schema.NamingStrategy{}
	}
	tableName = declaredTable
	if tableName == "" {
		tableName = inferModelTableName(modelVal, namer)
	}
	typ := reflect.TypeOf(modelVal)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return tableName, nil, false
	}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			ft := sf.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if sf.Anonymous && ft.Kind() == reflect.Struct {
				walk(ft)
				continue
			}
			tagStr := sf.Tag.Get("gorm")
			if tagStr == "-" {
				continue
			}
			tagSettings := schema.ParseTagSetting(tagStr, ";")
			if _, ignoreMig := tagSettings["-:MIGRATION"]; ignoreMig {
				continue
			}
			if _, ignoreAll := tagSettings["-:ALL"]; ignoreAll {
				continue
			}
			// Skip struct/slice relationships that aren't scalar columns.
			dt := reflectFieldDataType(sf.Type)
			if dt == "" && tagSettings["TYPE"] == "" && !isCustomValuerOrScanner(sf.Type) {
				continue
			}
			colName := tagSettings["COLUMN"]
			if colName == "" {
				colName = namer.ColumnName(tableName, sf.Name)
			}
			_, notNull := tagSettings["NOT NULL"]
			_, primaryKey := tagSettings["PRIMARYKEY"]
			if !primaryKey && strings.EqualFold(sf.Name, "ID") {
				primaryKey = true
			}
			_, autoInc := tagSettings["AUTOINCREMENT"]
			rawDefault, hasDefault := tagSettings["DEFAULT"]
			f := &schema.Field{
				Name:            sf.Name,
				DBName:          colName,
				FieldType:       sf.Type,
				NotNull:         notNull,
				PrimaryKey:      primaryKey,
				AutoIncrement:   autoInc,
				HasDefaultValue: hasDefault,
				DefaultValue:    rawDefault,
				TagSettings:     tagSettings,
				DataType:        dt,
			}
			if hasDefault {
				if _, err := parseExpectedGORMDefault(rawDefault, f, expectedLogicalType(f)); err != nil {
					hasInvalidDefault = true
				}
			}
			fields = append(fields, f)
		}
	}
	walk(typ)
	return tableName, fields, hasInvalidDefault
}

func reflectFieldDataType(t reflect.Type) schema.DataType {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return schema.Time
	}
	switch t.Kind() {
	case reflect.Bool:
		return schema.Bool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return schema.Int
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return schema.Uint
	case reflect.Float32, reflect.Float64:
		return schema.Float
	case reflect.String:
		return schema.String
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return schema.Bytes
		}
	}
	return ""
}

func inspectPostgresLiveTable(ctx context.Context, sqlDB *sql.DB, pgSchema, tableName string) (liveTableInfo, error) {
	rows, err := sqlDB.QueryContext(ctx, `
		SELECT column_name, data_type, udt_name, is_nullable, column_default, is_identity
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2
		ORDER BY ordinal_position`, pgSchema, tableName)
	if err != nil {
		return liveTableInfo{}, err
	}
	defer rows.Close()

	cols := map[string]liveColumnInfo{}
	for rows.Next() {
		var (
			name       string
			dataType   string
			udtName    string
			isNullable string
			dflt       sql.NullString
			isIdentity string
		)
		if err := rows.Scan(&name, &dataType, &udtName, &isNullable, &dflt, &isIdentity); err != nil {
			return liveTableInfo{}, err
		}
		cols[name] = liveColumnInfo{
			name:       name,
			dataType:   dataType,
			udtName:    udtName,
			notNull:    strings.EqualFold(isNullable, "NO"),
			hasDefault: dflt.Valid,
			defaultRaw: dflt.String,
			isIdentity: strings.EqualFold(isIdentity, "YES"),
		}
	}
	if err := rows.Err(); err != nil {
		return liveTableInfo{}, err
	}
	if len(cols) == 0 {
		var exists bool
		if err := sqlDB.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2)`,
			pgSchema, tableName,
		).Scan(&exists); err != nil {
			return liveTableInfo{}, err
		}
		if !exists {
			return liveTableInfo{exists: false}, nil
		}
	}

	pkRows, err := sqlDB.QueryContext(ctx, `
		SELECT kcu.column_name
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
		  ON tc.constraint_name = kcu.constraint_name
		 AND tc.table_schema = kcu.table_schema
		WHERE tc.constraint_type = 'PRIMARY KEY'
		  AND tc.table_schema = $1
		  AND tc.table_name = $2`, pgSchema, tableName)
	if err != nil {
		return liveTableInfo{}, err
	}
	defer pkRows.Close()

	for pkRows.Next() {
		var colName string
		if err := pkRows.Scan(&colName); err != nil {
			return liveTableInfo{}, err
		}
		if col, ok := cols[colName]; ok {
			col.primaryKey = true
			cols[colName] = col
		}
	}
	if err := pkRows.Err(); err != nil {
		return liveTableInfo{}, err
	}
	return liveTableInfo{exists: true, columns: cols}, nil
}

func checkNullabilityParity(modelLabel, tableName string, f *schema.Field, liveCol liveColumnInfo) *SchemaFinding {
	expectNotNull := f.NotNull || f.PrimaryKey
	if expectNotNull && !liveCol.notNull {
		return &SchemaFinding{
			Kind:     SchemaNullableMismatch,
			Model:    modelLabel,
			Table:    tableName,
			Field:    f.Name,
			Column:   f.DBName,
			Expected: "NOT NULL",
			Actual:   "NULL",
			Message:  fmt.Sprintf("model %s field %s declares %s.%s NOT NULL, but live column allows NULL", modelLabel, f.Name, tableName, f.DBName),
			FixHint:  fmt.Sprintf("Apply a migration setting %s.%s NOT NULL or remove `not null` from %s.%s.", tableName, f.DBName, modelLabel, f.Name),
		}
	}
	if !expectNotNull && isExplicitlyNullableGoField(f.FieldType) && liveCol.notNull {
		return &SchemaFinding{
			Kind:     SchemaNullableMismatch,
			Model:    modelLabel,
			Table:    tableName,
			Field:    f.Name,
			Column:   f.DBName,
			Expected: "NULL",
			Actual:   "NOT NULL",
			Message:  fmt.Sprintf("model %s field %s is nullable (%s), but live column %s.%s is NOT NULL", modelLabel, f.Name, f.FieldType.String(), tableName, f.DBName),
			FixHint:  fmt.Sprintf("Use a non-pointer Go type with `gorm:\"not null\"` on %s.%s or alter %s.%s to allow NULL.", modelLabel, f.Name, tableName, f.DBName),
		}
	}
	return nil
}

func isExplicitlyNullableGoField(t reflect.Type) bool {
	if t == nil {
		return false
	}
	if t.Kind() == reflect.Pointer {
		return true
	}
	if t.PkgPath() == "database/sql" && strings.HasPrefix(t.Name(), "Null") {
		return true
	}
	if t == reflect.TypeFor[gorm.DeletedAt]() {
		return true
	}
	return false
}

var (
	valuerType  = reflect.TypeFor[driver.Valuer]()
	scannerType = reflect.TypeFor[sql.Scanner]()
)

func isCustomValuerOrScanner(t reflect.Type) bool {
	if t == nil {
		return false
	}
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if base.PkgPath() == "time" && base.Name() == "Time" {
		return false
	}
	if base.PkgPath() == "database/sql" && strings.HasPrefix(base.Name(), "Null") {
		return false
	}
	if base == reflect.TypeFor[gorm.DeletedAt]() {
		return false
	}
	return t.Implements(valuerType) || reflect.PointerTo(base).Implements(valuerType) ||
		t.Implements(scannerType) || reflect.PointerTo(base).Implements(scannerType)
}

func expectedLogicalType(f *schema.Field) string {
	if explicit := strings.ToLower(strings.TrimSpace(f.TagSettings["TYPE"])); explicit != "" {
		base := explicit
		if idx := strings.IndexByte(base, '('); idx >= 0 {
			base = strings.TrimSpace(base[:idx])
		}
		switch base {
		case "bool", "boolean":
			return "bool"
		case "smallint", "int", "int2", "int4", "int8", "integer", "bigint", "serial", "bigserial":
			return "int"
		case "real", "float", "float4", "float8", "double", "double precision":
			return "float"
		case "numeric", "decimal":
			return "numeric"
		case "text", "varchar", "character varying", "char", "character", "citext", "inet":
			return "string"
		case "uuid":
			return "uuid"
		case "json", "jsonb":
			return "json"
		case "bytea", "blob":
			return "bytes"
		case "timestamp", "timestamptz", "timestamp with time zone", "timestamp without time zone", "datetime", "date":
			return "time"
		default:
			if strings.HasSuffix(base, "[]") {
				return "array"
			}
			return ""
		}
	}
	if isCustomValuerOrScanner(f.FieldType) {
		return ""
	}
	switch f.DataType {
	case schema.Bool:
		return "bool"
	case schema.Int, schema.Uint:
		return "int"
	case schema.Float:
		return "float"
	case schema.String:
		return "string"
	case schema.Time:
		return "time"
	case schema.Bytes:
		return "bytes"
	default:
		return ""
	}
}

func checkColumnTypeParity(dialect, modelLabel, tableName string, f *schema.Field, liveCol liveColumnInfo) *SchemaFinding {
	want := expectedLogicalType(f)
	if want == "" {
		return nil
	}
	var compatible bool
	actualDesc := liveCol.dataType
	if dialect == "sqlite" {
		compatible, actualDesc = sqliteTypeCompatible(want, liveCol)
	} else {
		compatible = postgresTypeCompatible(want, liveCol)
		if actualDesc == "USER-DEFINED" && liveCol.udtName != "" {
			actualDesc = liveCol.udtName
		}
	}
	if compatible {
		return nil
	}
	return &SchemaFinding{
		Kind:     SchemaColumnTypeMismatch,
		Model:    modelLabel,
		Table:    tableName,
		Field:    f.Name,
		Column:   f.DBName,
		Expected: want,
		Actual:   actualDesc,
		Message:  fmt.Sprintf("model %s field %s expects %s column for %s.%s, but live %s column has type %q", modelLabel, f.Name, want, tableName, f.DBName, dialect, actualDesc),
		FixHint:  fmt.Sprintf("Align the Go type / `gorm:\"type:...\"` tag on %s.%s with the migrated column type of %s.%s.", modelLabel, f.Name, tableName, f.DBName),
	}
}

func sqliteTypeCompatible(want string, liveCol liveColumnInfo) (bool, string) {
	// Cicadel's SQLiteRenderer emits ANY/BLOB columns guarded by a
	// cicadel:type:<col> CHECK constraint; inspect that check first.
	if liveCol.cicadelCheck != "" {
		actual := inferSQLiteCicadelCheckFamily(liveCol.cicadelCheck)
		if actual != "" {
			switch want {
			case "bool":
				return actual == "bool" || actual == "int", actual
			case "int":
				return actual == "int", actual
			case "float", "numeric":
				return actual == "float" || actual == "int" || actual == "numeric", actual
			case "string":
				return actual == "string" || actual == "json" || actual == "uuid", actual
			case "json":
				return actual == "json" || actual == "string", actual
			case "uuid":
				return actual == "uuid" || actual == "string", actual
			case "array":
				return actual == "array" || actual == "string", actual
			case "time":
				return actual == "time", actual
			case "bytes":
				return actual == "bytes", actual
			}
		}
	}

	raw := strings.ToUpper(strings.TrimSpace(liveCol.dataType))
	if idx := strings.IndexByte(raw, '('); idx >= 0 {
		raw = strings.TrimSpace(raw[:idx])
	}
	if raw == "" || raw == "ANY" {
		return true, raw
	}
	switch raw {
	case "BOOL", "BOOLEAN":
		return want == "bool" || want == "int", liveCol.dataType
	case "INT", "INTEGER", "BIGINT", "SMALLINT", "TINYINT", "MEDIUMINT", "INT2", "INT4", "INT8":
		return want == "int" || want == "bool" || want == "float" || want == "numeric", liveCol.dataType
	case "REAL", "DOUBLE", "DOUBLE PRECISION", "FLOAT", "NUMERIC", "DECIMAL":
		return want == "float" || want == "numeric" || want == "int", liveCol.dataType
	case "TEXT", "VARCHAR", "CHARACTER VARYING", "CHAR", "CHARACTER", "NVARCHAR", "CLOB", "UUID", "JSON", "JSONB":
		return want == "string" || want == "json" || want == "uuid" || want == "time" || want == "numeric" || want == "array", liveCol.dataType
	case "BLOB", "BYTEA", "BINARY", "VARBINARY":
		return want == "bytes" || want == "json", liveCol.dataType
	case "TIMESTAMP", "DATETIME", "DATE":
		return want == "time" || want == "string", liveCol.dataType
	default:
		return true, liveCol.dataType
	}
}

func inferSQLiteCicadelCheckFamily(checkExpr string) string {
	low := strings.ToLower(checkExpr)
	switch {
	case strings.Contains(low, "in (0,1)") || strings.Contains(low, "in (0, 1)"):
		return "bool"
	case strings.Contains(low, "datetime("):
		return "time"
	case strings.Contains(low, "json_valid("):
		return "json"
	case strings.Contains(low, "'uuid'"):
		return "uuid"
	case strings.Contains(low, "'text[]'") || strings.Contains(low, "'bigint[]'"):
		return "array"
	case strings.Contains(low, "in ('integer','real')"):
		return "float"
	case strings.Contains(low, "typeof(") && strings.Contains(low, "= 'integer'"):
		return "int"
	case strings.Contains(low, "typeof(") && strings.Contains(low, "= 'blob'"):
		return "bytes"
	case strings.Contains(low, "typeof(") && strings.Contains(low, "= 'text'"):
		return "string"
	default:
		return ""
	}
}

func postgresTypeCompatible(want string, liveCol liveColumnInfo) bool {
	dt := strings.ToLower(strings.TrimSpace(liveCol.dataType))
	udt := strings.ToLower(strings.TrimSpace(liveCol.udtName))
	switch want {
	case "bool":
		return dt == "boolean" || udt == "bool"
	case "int":
		return dt == "smallint" || dt == "integer" || dt == "bigint" || udt == "int2" || udt == "int4" || udt == "int8"
	case "float":
		return dt == "real" || dt == "double precision" || dt == "numeric" || dt == "decimal" || udt == "float4" || udt == "float8" || udt == "numeric"
	case "numeric":
		return dt == "numeric" || dt == "decimal" || dt == "real" || dt == "double precision" || udt == "numeric"
	case "string":
		return dt == "text" || dt == "character varying" || dt == "character" || dt == "uuid" || dt == "inet" || dt == "cidr" || dt == "json" || dt == "jsonb" || dt == "user-defined" || udt == "text" || udt == "varchar" || udt == "bpchar" || udt == "citext" || udt == "uuid" || udt == "inet"
	case "uuid":
		return dt == "uuid" || udt == "uuid" || dt == "text" || dt == "character varying"
	case "json":
		return dt == "jsonb" || dt == "json" || udt == "jsonb" || udt == "json"
	case "time":
		return strings.HasPrefix(dt, "timestamp") || dt == "date" || udt == "timestamptz" || udt == "timestamp" || udt == "date"
	case "bytes":
		return dt == "bytea" || dt == "jsonb" || dt == "json" || udt == "bytea" || udt == "jsonb" || udt == "json"
	case "array":
		return dt == "array" || strings.HasPrefix(udt, "_")
	default:
		return true
	}
}

type normalizedDefault struct {
	kind  string // "null", "bool", "int", "float", "string", "expr"
	value string
}

var pgCastSuffix = regexp.MustCompile(`::[a-zA-Z_][a-zA-Z0-9_ \[\]]*$`)

func checkDefaultParity(modelLabel, tableName string, f *schema.Field, liveCol liveColumnInfo) *SchemaFinding {
	// Never flag auto-increment / serial / identity primary keys.
	if f.AutoIncrement || (f.PrimaryKey && (liveCol.isIdentity || isSequenceDefault(liveCol.defaultRaw))) {
		return nil
	}

	rawTag, hasTag := f.TagSettings["DEFAULT"]
	if !hasTag && !f.HasDefaultValue {
		return nil
	}

	fieldType := expectedLogicalType(f)
	expected, err := parseExpectedGORMDefault(rawTag, f, fieldType)
	if err != nil {
		return &SchemaFinding{
			Kind:     SchemaInvalidGORMDefault,
			Model:    modelLabel,
			Table:    tableName,
			Field:    f.Name,
			Column:   f.DBName,
			Expected: rawTag,
			Actual:   liveCol.defaultRaw,
			Message:  fmt.Sprintf("model %s field %s has invalid GORM default tag %q: %v", modelLabel, f.Name, rawTag, err),
			FixHint:  fmt.Sprintf("Fix `gorm:\"default:...\"` on %s.%s to match the Go field type and SQL default syntax.", modelLabel, f.Name),
		}
	}
	if expected.kind == "null" {
		return nil
	}

	if !liveCol.hasDefault {
		return &SchemaFinding{
			Kind:     SchemaDefaultMismatch,
			Model:    modelLabel,
			Table:    tableName,
			Field:    f.Name,
			Column:   f.DBName,
			Expected: rawTag,
			Actual:   "<none>",
			Message:  fmt.Sprintf("model %s field %s declares default %q on %s.%s, but live column has no DEFAULT", modelLabel, f.Name, rawTag, tableName, f.DBName),
			FixHint:  fmt.Sprintf("Generate and apply a migration setting DEFAULT on %s.%s, or remove `default:` from %s.%s.", tableName, f.DBName, modelLabel, f.Name),
		}
	}

	actual, actualIsNull := normalizeDBDefault(liveCol.defaultRaw, expected.kind)
	if actualIsNull {
		return &SchemaFinding{
			Kind:     SchemaDefaultMismatch,
			Model:    modelLabel,
			Table:    tableName,
			Field:    f.Name,
			Column:   f.DBName,
			Expected: rawTag,
			Actual:   liveCol.defaultRaw,
			Message:  fmt.Sprintf("model %s field %s declares default %q on %s.%s, but live column defaults to NULL", modelLabel, f.Name, rawTag, tableName, f.DBName),
			FixHint:  fmt.Sprintf("Align the DEFAULT clause of %s.%s with %s.%s.", tableName, f.DBName, modelLabel, f.Name),
		}
	}

	if !defaultsEquivalent(expected, actual) {
		return &SchemaFinding{
			Kind:     SchemaDefaultMismatch,
			Model:    modelLabel,
			Table:    tableName,
			Field:    f.Name,
			Column:   f.DBName,
			Expected: rawTag,
			Actual:   liveCol.defaultRaw,
			Message:  fmt.Sprintf("model %s field %s declares default %q on %s.%s, but live column has default %q", modelLabel, f.Name, rawTag, tableName, f.DBName, liveCol.defaultRaw),
			FixHint:  fmt.Sprintf("Align `gorm:\"default:...\"` on %s.%s with the migrated DEFAULT on %s.%s.", modelLabel, f.Name, tableName, f.DBName),
		}
	}
	return nil
}

func parseExpectedGORMDefault(rawTag string, f *schema.Field, fieldType string) (normalizedDefault, error) {
	trimmed := strings.TrimSpace(rawTag)
	if trimmed == "" {
		return normalizedDefault{}, fmt.Errorf("default value is empty")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n;") {
		return normalizedDefault{}, fmt.Errorf("contains forbidden control character or semicolon")
	}

	// Check balanced single quotes before unwrapping.
	if hasUnbalancedSingleQuotes(trimmed) {
		return normalizedDefault{}, fmt.Errorf("unbalanced single quotes")
	}

	if strings.EqualFold(trimmed, "null") {
		if f.NotNull || f.PrimaryKey {
			return normalizedDefault{}, fmt.Errorf("NULL default on NOT NULL column")
		}
		return normalizedDefault{kind: "null"}, nil
	}

	// Typed literal such as '{}'::jsonb or '0'::numeric.
	if m := typedLiteral.FindStringSubmatch(trimmed); m != nil {
		if _, err := canonicalExpression(trimmed); err != nil {
			return normalizedDefault{}, err
		}
		return normalizedDefault{kind: "string", value: m[1]}, nil
	}

	// Known SQL expressions (now(), CURRENT_TIMESTAMP, CURRENT_DATE, gen_random_uuid(), interval offsets).
	if exprNorm, ok := normalizeSQLExpression(trimmed); ok {
		return normalizedDefault{kind: "expr", value: exprNorm}, nil
	}

	unquoted, wasQuoted, err := stripOuterSingleQuotes(trimmed)
	if err != nil {
		return normalizedDefault{}, err
	}

	switch fieldType {
	case "bool":
		switch strings.ToLower(unquoted) {
		case "true", "1", "t":
			return normalizedDefault{kind: "bool", value: "true"}, nil
		case "false", "0", "f":
			return normalizedDefault{kind: "bool", value: "false"}, nil
		default:
			return normalizedDefault{}, fmt.Errorf("expected boolean literal (true/false/1/0)")
		}
	case "int":
		n, err := strconv.ParseInt(stripOuterParens(unquoted), 10, 64)
		if err != nil {
			return normalizedDefault{}, fmt.Errorf("expected integer literal")
		}
		return normalizedDefault{kind: "int", value: strconv.FormatInt(n, 10)}, nil
	case "float", "numeric":
		v, err := strconv.ParseFloat(stripOuterParens(unquoted), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return normalizedDefault{}, fmt.Errorf("expected numeric literal")
		}
		return normalizedDefault{kind: "float", value: strconv.FormatFloat(v, 'g', -1, 64)}, nil
	case "time":
		// Accept ISO-like date/time literal or SQL expression handled above.
		if isLikelyTimeLiteral(unquoted) {
			return normalizedDefault{kind: "string", value: unquoted}, nil
		}
		return normalizedDefault{}, fmt.Errorf("expected timestamp expression (now(), CURRENT_TIMESTAMP, CURRENT_DATE) or ISO timestamp literal")
	case "string", "json", "uuid", "array", "":
		// Reject suspicious unquoted SQL function calls that aren't in the allowed list.
		if !wasQuoted && strings.Contains(unquoted, "(") && strings.Contains(unquoted, ")") {
			if _, err := canonicalExpression(unquoted); err != nil {
				return normalizedDefault{}, err
			}
		}
		return normalizedDefault{kind: "string", value: unquoted}, nil
	case "bytes":
		return normalizedDefault{kind: "string", value: unquoted}, nil
	default:
		return normalizedDefault{kind: "string", value: unquoted}, nil
	}
}

func normalizeDBDefault(raw string, expectedKind string) (normalizedDefault, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return normalizedDefault{}, true
	}

	// Unwrap outer parentheses and trailing PostgreSQL ::type casts iteratively,
	// e.g. ('foo'::character varying) -> 'foo', (-1) -> -1, ('{}'::jsonb) -> '{}'.
	for {
		prev := s
		s = stripOuterParens(s)
		if stripped := stripTrailingPGCast(s); stripped != s {
			s = strings.TrimSpace(stripped)
		}
		if s == prev {
			break
		}
	}

	if strings.EqualFold(s, "null") {
		return normalizedDefault{}, true
	}

	if exprNorm, ok := normalizeSQLExpression(s); ok {
		return normalizedDefault{kind: "expr", value: exprNorm}, false
	}

	unquoted, _, _ := stripOuterSingleQuotes(s)

	switch expectedKind {
	case "bool":
		switch strings.ToLower(unquoted) {
		case "true", "1", "t":
			return normalizedDefault{kind: "bool", value: "true"}, false
		case "false", "0", "f":
			return normalizedDefault{kind: "bool", value: "false"}, false
		}
	case "int":
		if n, err := strconv.ParseInt(stripOuterParens(unquoted), 10, 64); err == nil {
			return normalizedDefault{kind: "int", value: strconv.FormatInt(n, 10)}, false
		}
	case "float":
		if v, err := strconv.ParseFloat(stripOuterParens(unquoted), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return normalizedDefault{kind: "float", value: strconv.FormatFloat(v, 'g', -1, 64)}, false
		}
	}
	return normalizedDefault{kind: "string", value: unquoted}, false
}

func defaultsEquivalent(a, b normalizedDefault) bool {
	if a.kind == b.kind && a.value == b.value {
		return true
	}
	// Allow int/float numeric equality (e.g. 0 vs 0.0).
	if (a.kind == "int" || a.kind == "float") && (b.kind == "int" || b.kind == "float") {
		fa, errA := strconv.ParseFloat(a.value, 64)
		fb, errB := strconv.ParseFloat(b.value, 64)
		if errA == nil && errB == nil && fa == fb {
			return true
		}
	}
	return false
}

func normalizeSQLExpression(raw string) (string, bool) {
	s := strings.TrimSpace(stripOuterParens(raw))
	if canon, err := canonicalExpression(s); err == nil {
		switch strings.ToLower(canon) {
		case "now()", "current_timestamp", "localtimestamp", "transaction_timestamp()", "statement_timestamp()", "clock_timestamp()":
			return "current_timestamp", true
		case "current_date":
			return "current_date", true
		case "gen_random_uuid()":
			return "gen_random_uuid()", true
		default:
			return strings.ToLower(canon), true
		}
	}
	low := strings.ToLower(spaceRun.ReplaceAllString(s, " "))
	switch low {
	case "uuid_generate_v4()":
		return "gen_random_uuid()", true
	case "datetime('now')", "timezone('utc'::text, now())", "timezone('utc', now())":
		return "current_timestamp", true
	}
	return "", false
}

func isSequenceDefault(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "nextval(")
}

func stripOuterParens(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		inQuote := false
		wrapsWhole := true
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if ch == '\'' {
				if inQuote && i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				inQuote = !inQuote
				continue
			}
			if inQuote {
				continue
			}
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 && i < len(s)-1 {
					wrapsWhole = false
					break
				}
			}
		}
		if !wrapsWhole || depth != 0 {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func stripTrailingPGCast(s string) string {
	// Avoid stripping :: inside a quoted string literal.
	idx := strings.LastIndex(s, "::")
	if idx < 0 {
		return s
	}
	// Ensure the :: appears outside single quotes.
	inQuote := false
	for i := 0; i < idx; i++ {
		if s[i] == '\'' {
			if inQuote && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			inQuote = !inQuote
		}
	}
	if inQuote {
		return s
	}
	suffix := s[idx:]
	if pgCastSuffix.MatchString(suffix) {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func hasUnbalancedSingleQuotes(s string) bool {
	inQuote := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			if inQuote && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			inQuote = !inQuote
		}
	}
	return inQuote
}

func stripOuterSingleQuotes(s string) (val string, quoted bool, err error) {
	if !strings.HasPrefix(s, "'") && !strings.HasSuffix(s, "'") {
		return s, false, nil
	}
	if len(s) < 2 || !strings.HasPrefix(s, "'") || !strings.HasSuffix(s, "'") {
		return "", false, fmt.Errorf("unbalanced single quotes")
	}
	inner := s[1 : len(s)-1]
	// Any unescaped single quote inside is invalid.
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\'' {
			if i+1 < len(inner) && inner[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return "", false, fmt.Errorf("unescaped single quote inside string default")
		}
		b.WriteByte(inner[i])
	}
	return b.String(), true, nil
}

var isoDateLike = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}(?:[T ][0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-][0-9]{2}:?[0-9]{2})?)?$`)

func isLikelyTimeLiteral(s string) bool {
	return isoDateLike.MatchString(strings.TrimSpace(s))
}
